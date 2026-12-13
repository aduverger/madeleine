package agy

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/aduverger/madeleine/internal/madeleine"
)

type rawStep struct {
	StepIndex int           `json:"step_index"`
	Type      string        `json:"type"`
	CreatedAt string        `json:"created_at"`
	Content   string        `json:"content"`
	ToolCalls []rawToolCall `json:"tool_calls"`
}

type rawToolCall struct {
	Name string                     `json:"name"`
	Args map[string]json.RawMessage `json:"args"`
}

type transcriptSlice struct {
	LastStepIndex int
	StartedAt     time.Time
	EndedAt       time.Time
	Entries       []madeleine.TranscriptEntryInput
	MutatedPaths  []string
}

var (
	checkpointMarker      = []byte(`"CHECKPOINT"`)
	userInputMarker       = []byte(`"USER_INPUT"`)
	plannerResponseMarker = []byte(`"PLANNER_RESPONSE"`)
)

type rawStepHeader struct {
	StepIndex int    `json:"step_index"`
	Type      string `json:"type"`
}

func extractSlice(transcriptPath string, afterStepIndex, upToStepIndex int) (transcriptSlice, error) {
	if strings.TrimSpace(transcriptPath) == "" {
		return transcriptSlice{LastStepIndex: afterStepIndex}, nil
	}

	steps, err := readTranscriptStepsInRange(transcriptPath, afterStepIndex, upToStepIndex)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return transcriptSlice{LastStepIndex: afterStepIndex}, nil
		}
		return transcriptSlice{}, err
	}

	return extractSliceFromSteps(steps, afterStepIndex, upToStepIndex), nil
}

func extractSliceFromSteps(steps []rawStep, afterStepIndex, upToStepIndex int) transcriptSlice {
	slice := transcriptSlice{LastStepIndex: afterStepIndex}
	seenPaths := make(map[string]bool)

	for _, step := range steps {
		if step.StepIndex <= afterStepIndex {
			continue
		}
		if upToStepIndex >= 0 && step.StepIndex > upToStepIndex {
			continue
		}
		if step.StepIndex > slice.LastStepIndex {
			slice.LastStepIndex = step.StepIndex
		}

		ts := parseStepTime(step.CreatedAt)
		if !ts.IsZero() {
			if slice.StartedAt.IsZero() || ts.Before(slice.StartedAt) {
				slice.StartedAt = ts
			}
			if slice.EndedAt.IsZero() || ts.After(slice.EndedAt) {
				slice.EndedAt = ts
			}
		}

		switch step.Type {
		case "USER_INPUT":
			text := extractUserRequest(step.Content)
			if text == "" || text == "/compact" {
				continue
			}
			slice.Entries = append(slice.Entries, madeleine.TranscriptEntryInput{
				Kind: madeleine.TranscriptEntryUser,
				Text: text,
			})
		case "PLANNER_RESPONSE":
			text := cleanVisibleText(step.Content)
			if text != "" {
				slice.Entries = append(slice.Entries, madeleine.TranscriptEntryInput{
					Kind: madeleine.TranscriptEntryAssistant,
					Text: text,
				})
			}
			for _, tc := range step.ToolCalls {
				op, ok := mutationOperation(tc.Name)
				if !ok {
					continue
				}
				targetPath := cleanVisibleText(extractPathArg(tc.Args))
				if targetPath == "" {
					continue
				}
				slice.Entries = append(slice.Entries, madeleine.TranscriptEntryInput{
					Kind:      madeleine.TranscriptEntryMutation,
					Operation: op,
					Path:      targetPath,
					Status:    "success",
				})
				if !seenPaths[targetPath] {
					seenPaths[targetPath] = true
					slice.MutatedPaths = append(slice.MutatedPaths, targetPath)
				}
			}
		default:
			// Omit GENERIC tool outputs, SYSTEM_MESSAGE injections, and CHECKPOINT entries.
		}
	}

	return slice
}

func findCheckpointsAfter(transcriptPath string, afterStepIndex int) ([]int, error) {
	if strings.TrimSpace(transcriptPath) == "" {
		return nil, nil
	}

	file, err := os.Open(transcriptPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer file.Close()

	reader := bufio.NewReaderSize(file, 64*1024)
	var checkpoints []int
	for {
		line, readErr := reader.ReadBytes('\n')
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 && bytes.Contains(trimmed, checkpointMarker) {
			var header rawStepHeader
			if json.Unmarshal(trimmed, &header) == nil &&
				header.Type == "CHECKPOINT" &&
				header.StepIndex > afterStepIndex {
				checkpoints = append(checkpoints, header.StepIndex)
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return nil, readErr
		}
	}
	sort.Ints(checkpoints)
	return checkpoints, nil
}

func readTranscriptStepsInRange(path string, afterStepIndex, upToStepIndex int) ([]rawStep, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	reader := bufio.NewReaderSize(file, 64*1024)
	var steps []rawStep
	for {
		line, readErr := reader.ReadBytes('\n')
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 &&
			(bytes.Contains(trimmed, userInputMarker) || bytes.Contains(trimmed, plannerResponseMarker)) {
			var header rawStepHeader
			if json.Unmarshal(trimmed, &header) == nil &&
				(header.Type == "USER_INPUT" || header.Type == "PLANNER_RESPONSE") &&
				header.StepIndex > afterStepIndex &&
				(upToStepIndex < 0 || header.StepIndex <= upToStepIndex) {
				var step rawStep
				if json.Unmarshal(trimmed, &step) == nil {
					steps = append(steps, step)
				}
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return nil, readErr
		}
	}
	return steps, nil
}

func extractUserRequest(raw string) string {
	const (
		openTag  = "<USER_REQUEST>"
		closeTag = "</USER_REQUEST>"
	)
	if _, rest, ok := strings.Cut(raw, openTag); ok {
		if inner, _, closed := strings.Cut(rest, closeTag); closed {
			return cleanVisibleText(inner)
		}
	}
	cleaned := stripTagBlocks(raw, "<ADDITIONAL_METADATA", "</ADDITIONAL_METADATA>")
	cleaned = stripTagBlocks(cleaned, "<USER_SETTINGS_CHANGE", "</USER_SETTINGS_CHANGE>")
	cleaned = stripTagBlocks(cleaned, "<CONTEXT_SUMMARY", "</CONTEXT_SUMMARY>")
	return cleanVisibleText(cleaned)
}

func cleanVisibleText(raw string) string {
	stripped := stripMadeleineContext(raw)
	return strings.TrimSpace(stripped)
}

func stripMadeleineContext(text string) string {
	return stripTagBlocks(text, "<madeleine-context", "</madeleine-context>")
}

func stripTagBlocks(text, openPrefix, closeTag string) string {
	searchFrom := 0
	for searchFrom < len(text) {
		relClose := strings.Index(text[searchFrom:], closeTag)
		if relClose < 0 {
			return text
		}
		closeIdx := searchFrom + relClose
		openIdx := strings.LastIndex(text[:closeIdx], openPrefix)
		if openIdx < 0 {
			searchFrom = closeIdx + len(closeTag)
			continue
		}
		afterPrefix := openIdx + len(openPrefix)
		if afterPrefix < closeIdx {
			next := text[afterPrefix]
			if next != '>' && next != ' ' && next != '\t' && next != '\n' && next != '\r' {
				searchFrom = closeIdx + len(closeTag)
				continue
			}
		}
		text = text[:openIdx] + text[closeIdx+len(closeTag):]
		searchFrom = openIdx
	}
	return text
}

func mutationOperation(toolName string) (string, bool) {
	switch toolName {
	case "edit_file", "replace_file_content", "multi_replace_file_content":
		return "edit", true
	case "write_file", "write_to_file":
		return "write", true
	default:
		return "", false
	}
}

func isReadTool(toolName string) bool {
	return toolName == "read_file" || toolName == "view_file"
}

func extractPathArg(args map[string]json.RawMessage) string {
	return extractToolArgString(args, "Path", "AbsolutePath", "TargetFile", "path")
}

func extractToolArgString(args map[string]json.RawMessage, keys ...string) string {
	if len(args) == 0 {
		return ""
	}
	for _, key := range keys {
		raw, ok := args[key]
		if !ok || len(raw) == 0 {
			continue
		}
		var value string
		if err := json.Unmarshal(raw, &value); err != nil {
			continue
		}
		// Compact transcript.jsonl encodes tool_calls args as JSON-quoted strings
		// (e.g. "\"/path/to/file\""); unquote once when cleanly JSON-string encoded.
		if len(value) >= 2 && value[0] == '"' && value[len(value)-1] == '"' {
			var inner string
			if err := json.Unmarshal([]byte(value), &inner); err == nil {
				value = inner
			}
		}
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

func parseStepTime(raw string) time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}
	}
	if parsed, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return parsed.UTC()
	}
	if parsed, err := time.Parse(time.RFC3339, raw); err == nil {
		return parsed.UTC()
	}
	return time.Time{}
}
