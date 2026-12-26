package agy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/aduverger/madeleine/internal/format"
	"github.com/aduverger/madeleine/internal/madeleine"
)

const (
	defaultSummaryModel   = "gemini-helium-low"
	defaultSummaryTimeout = 30 * time.Second
	cleanupTimeout        = 5 * time.Second
	maxSummaryStdoutBytes = 2 * 1024 * 1024
	summaryJSONSchema     = `{"type":"object","properties":{"l1":{"type":"string"},"l2":{"type":"string"},"category":{"type":"string","enum":["incident","decision","change","routine"]}},"required":["l1","l2","category"],"additionalProperties":false}`
)

type SummarizeOptions struct {
	Home        string
	Model       string
	Binary      string
	Timeout     time.Duration
	SkipCleanup bool
	Limit       int
}

type SummarizeResult struct {
	SkippedBusy bool
	Attempted   int
	Published   int
	Failed      int
}

type summaryPayload struct {
	L1       string
	L2       string
	Category madeleine.EpisodeCategory
}

type agyPrintEnvelope struct {
	ConversationID   string          `json:"conversation_id"`
	Status           string          `json:"status"`
	Response         string          `json:"response"`
	Error            string          `json:"error"`
	StructuredOutput json.RawMessage `json:"structured_output"`
}

func RunSummarize(ctx context.Context, opts SummarizeOptions) (SummarizeResult, error) {
	resolvedHome, err := madeleine.ResolveHome(opts.Home)
	if err != nil {
		return SummarizeResult{}, fmt.Errorf("resolve Madeleine home: %w", err)
	}
	if err := os.MkdirAll(resolvedHome, 0o700); err != nil {
		return SummarizeResult{}, fmt.Errorf("create Madeleine home: %w", err)
	}

	lockPath := filepath.Join(resolvedHome, "summarize.lock")
	lockFile, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return SummarizeResult{}, fmt.Errorf("open summarize lock: %w", err)
	}
	defer lockFile.Close()

	if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return SummarizeResult{SkippedBusy: true}, nil
		}
		return SummarizeResult{}, fmt.Errorf("acquire summarize lock: %w", err)
	}
	defer func() {
		_ = syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN)
	}()

	service, err := madeleine.Open(ctx, madeleine.Options{Home: opts.Home})
	if err != nil {
		return SummarizeResult{}, fmt.Errorf("open Madeleine service: %w", err)
	}
	defer service.Close()

	batchLimit := opts.Limit
	if batchLimit <= 0 {
		batchLimit = 100
	}

	model := resolveSummaryModel(opts.Model)
	binary := strings.TrimSpace(opts.Binary)
	if binary == "" {
		binary = "agy"
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = defaultSummaryTimeout
	}

	var result SummarizeResult
	attempted := make(map[madeleine.EpisodeID]bool)
	for ctx.Err() == nil {
		pending, err := service.ListPendingEpisodes(ctx, batchLimit)
		if err != nil {
			return result, fmt.Errorf("list pending Episodes: %w", err)
		}

		progressed := false
		for _, item := range pending {
			if ctx.Err() != nil {
				break
			}
			if opts.Limit > 0 && result.Attempted >= opts.Limit {
				return result, nil
			}
			if attempted[item.Episode.ID] {
				continue
			}
			attempted[item.Episode.ID] = true
			progressed = true
			result.Attempted++

			prompt := format.BuildSummaryPrompt(item)
			summary, convID, callErr := invokeAGYSummarizer(ctx, binary, model, prompt, timeout)
			if convID != "" && !opts.SkipCleanup {
				cleanupPrintConversation(binary, convID)
			}
			if callErr != nil {
				result.Failed++
				continue
			}

			if _, pubErr := service.PublishEpisodeSummary(
				ctx, item.Episode.ID, summary.L1, summary.L2, summary.Category,
			); pubErr != nil {
				result.Failed++
				continue
			}
			result.Published++
		}

		if !progressed {
			break
		}
	}

	return result, nil
}

func resolveSummaryModel(explicit string) string {
	if trimmed := strings.TrimSpace(explicit); trimmed != "" {
		return trimmed
	}
	if envModel := strings.TrimSpace(os.Getenv("MADELEINE_SUMMARY_MODEL")); envModel != "" {
		return envModel
	}
	return defaultSummaryModel
}

func invokeAGYSummarizer(
	ctx context.Context,
	binary, model, prompt string,
	timeout time.Duration,
) (summaryPayload, string, error) {
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	args := []string{
		"--model", model,
		"--effort", "low",
		"--output-format", "json",
		"--json-schema", summaryJSONSchema,
		"--disable-slash-commands",
		"-p", prompt,
	}

	//nolint:gosec // binary defaults to "agy" and args are passed via argument array without a shell.
	cmd := exec.CommandContext(callCtx, binary, args...)
	cmd.Env = envWithOverride(os.Environ(), "MADELEINE_SUMMARIZING", "1")
	cmd.WaitDelay = 2 * time.Second

	var stdout bytes.Buffer
	var stderr bytes.Buffer
	cmd.Stdout = &cappedWriter{buf: &stdout, limit: maxSummaryStdoutBytes}
	cmd.Stderr = &cappedWriter{buf: &stderr, limit: 64 * 1024}

	if err := cmd.Run(); err != nil {
		return summaryPayload{}, "", fmt.Errorf("run %s summarizer: %w", binary, err)
	}

	return parseAGYSummaryOutput(stdout.Bytes())
}

func parseAGYSummaryOutput(raw []byte) (summaryPayload, string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return summaryPayload{}, "", errors.New("empty summarizer output")
	}

	var envelope agyPrintEnvelope
	if err := json.Unmarshal(trimmed, &envelope); err != nil {
		lastLine := lastJSONLine(trimmed)
		if lastLine == nil || json.Unmarshal(lastLine, &envelope) != nil {
			return summaryPayload{}, "", fmt.Errorf("decode summarizer envelope: %w", err)
		}
	}

	if envelope.Status != "" && !strings.EqualFold(envelope.Status, "SUCCESS") {
		return summaryPayload{}, envelope.ConversationID, fmt.Errorf("summarizer status %q: %s", envelope.Status, envelope.Error)
	}

	var candidate []byte
	if trimmedStructured := bytes.TrimSpace(envelope.StructuredOutput); len(trimmedStructured) > 0 && string(trimmedStructured) != "null" {
		candidate = trimmedStructured
	} else {
		candidate = []byte(envelope.Response)
	}

	l1, l2, category, err := format.ParseSummary(candidate)
	if err != nil {
		return summaryPayload{}, envelope.ConversationID, err
	}
	return summaryPayload{L1: l1, L2: l2, Category: category}, envelope.ConversationID, nil
}

func cleanupPrintConversation(binary, conversationID string) {
	ctx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
	defer cancel()

	//nolint:gosec // argument-array invocation to clean up the ephemeral print-mode conversation.
	cmd := exec.CommandContext(ctx, binary, "conversations", "clean", "--yes", conversationID)
	cmd.Env = envWithOverride(os.Environ(), "MADELEINE_SUMMARIZING", "1")
	cmd.WaitDelay = time.Second
	_ = cmd.Run()
}

func defaultDetachedSpawner(home string) func(args ...string) {
	return func(args ...string) {
		exe, err := os.Executable()
		if err != nil || strings.TrimSpace(exe) == "" {
			return
		}
		//nolint:gosec,noctx // detached background child outlives the synchronous hook process.
		cmd := exec.Command(exe, args...)
		env := os.Environ()
		if home != "" {
			env = envWithOverride(env, "MADELEINE_HOME", home)
		}
		cmd.Env = env
		cmd.Stdin = nil
		cmd.Stdout = nil
		cmd.Stderr = nil
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := cmd.Start(); err != nil {
			return
		}
		_ = cmd.Process.Release()
	}
}

func envWithOverride(base []string, key, value string) []string {
	prefix := key + "="
	out := make([]string, 0, len(base)+1)
	for _, entry := range base {
		if strings.HasPrefix(entry, prefix) {
			continue
		}
		out = append(out, entry)
	}
	return append(out, prefix+value)
}

func lastJSONLine(raw []byte) []byte {
	lines := bytes.Split(raw, []byte{'\n'})
	for _, rawLine := range slices.Backward(lines) {
		line := bytes.TrimSpace(rawLine)
		if len(line) > 0 && line[0] == '{' {
			return line
		}
	}
	return nil
}

type cappedWriter struct {
	buf   *bytes.Buffer
	limit int
}

func (w *cappedWriter) Write(p []byte) (int, error) {
	remaining := w.limit - w.buf.Len()
	if remaining > 0 {
		if len(p) > remaining {
			w.buf.Write(p[:remaining])
		} else {
			w.buf.Write(p)
		}
	}
	return len(p), nil
}
