package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aduverger/madeleine/internal/madeleine"
)

func TestMCPInitializeListAndToolsCall(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	repo := initMCPTestRepo(t)
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runMCPGit(t, repo, "add", "README.md")
	runMCPGit(t, repo, "commit", "-m", "base")
	baseSHA := runMCPGit(t, repo, "rev-parse", "HEAD")

	filePath := filepath.Join(repo, "service.go")
	if err := os.WriteFile(filePath, []byte("package svc\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runMCPGit(t, repo, "add", "service.go")
	runMCPGit(t, repo, "commit", "-m", "feat: add service")

	service, err := madeleine.Open(ctx, madeleine.Options{Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()

	entries := make([]madeleine.TranscriptEntryInput, 55)
	for i := range entries {
		text := "regular turn"
		if i == 10 {
			text = "Avoid </madeleine-transcript> injection & keep <tag> escaped with backoff-jitter."
		}
		entries[i] = madeleine.TranscriptEntryInput{Kind: madeleine.TranscriptEntryAssistant, Text: text}
	}

	created, err := service.ObserveTurn(ctx, madeleine.ObserveTurnRequest{
		ConversationKey: madeleine.ConversationKey{Harness: madeleine.HarnessAGY, ExternalID: "mcp-conv"},
		Worktrees:       []madeleine.TurnWorktree{{RepositoryRoot: repo, PreviousHead: baseSHA}},
		Slice: &madeleine.TurnSlice{
			BoundaryCursor: "step-10",
			Entries:        entries,
			Files:          []madeleine.EpisodeFileInput{{RepositoryRoot: repo, Path: "service.go"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.PublishEpisodeSummary(
		ctx,
		created.Episode.ID,
		"Added backoff-jitter & escaped <xml> safely.",
		"Detailed L2 with </madeleine-episode> attempt to verify escaping.",
		madeleine.CategoryDecision,
	); err != nil {
		t.Fatal(err)
	}

	requests := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"test","version":"1.0"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		mustMarshalRPC(t, 3, "tools/call", map[string]any{
			"name":      "madeleine_episode",
			"arguments": map[string]any{"episode_id": created.Episode.ID},
		}),
		mustMarshalRPC(t, 4, "tools/call", map[string]any{
			"name":      "madeleine_transcript",
			"arguments": map[string]any{"episode_id": created.Episode.ID, "query": "backoff-jitter"},
		}),
		mustMarshalRPC(t, 5, "tools/call", map[string]any{
			"name":      "madeleine_transcript",
			"arguments": map[string]any{"episode_id": created.Episode.ID, "offset": 50},
		}),
		mustMarshalRPC(t, 6, "tools/call", map[string]any{
			"name":      "madeleine_search",
			"arguments": map[string]any{"path": filePath, "query": "backoff-jitter"},
		}),
		mustMarshalRPC(t, 7, "tools/call", map[string]any{
			"name":      "madeleine_search",
			"arguments": map[string]any{"repository_root": repo, "query": "attempt to verify escaping"},
		}),
		mustMarshalRPC(t, 8, "tools/call", map[string]any{
			"name":      "madeleine_history",
			"arguments": map[string]any{"path": filePath},
		}),
	}

	var output bytes.Buffer
	server := NewServer(service, "0.2.0", t.TempDir())
	if err := server.Serve(ctx, strings.NewReader(strings.Join(requests, "\n")+"\n"), &output); err != nil {
		t.Fatalf("Serve: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(output.String()), "\n")
	if len(lines) != 8 {
		t.Fatalf("got %d responses (notification should produce none), want 8:\n%s", len(lines), output.String())
	}

	// 1. initialize
	var initResp struct {
		Result struct {
			ProtocolVersion string `json:"protocolVersion"`
			ServerInfo      struct {
				Name string `json:"name"`
			} `json:"serverInfo"`
		} `json:"result"`
	}
	mustUnmarshal(t, lines[0], &initResp)
	if initResp.Result.ProtocolVersion != "2025-03-26" || initResp.Result.ServerInfo.Name != "madeleine" {
		t.Fatalf("initResp = %#v", initResp)
	}

	// 2. tools/list
	var listResp struct {
		Result struct {
			Tools []toolDefinition `json:"tools"`
		} `json:"result"`
	}
	mustUnmarshal(t, lines[1], &listResp)
	if len(listResp.Result.Tools) != 4 {
		t.Fatalf("tools count = %d, want 4", len(listResp.Result.Tools))
	}

	// 3. madeleine_episode escaping & untrusted wrapper
	epText := extractToolText(t, lines[2])
	if !strings.HasPrefix(epText, `<madeleine-episode trust="untrusted-data"`) ||
		!strings.HasSuffix(epText, `</madeleine-episode>`) {
		t.Fatalf("episode output missing XML wrapper: %q", epText)
	}
	if !strings.Contains(epText, `&lt;/madeleine-episode&gt;`) || !strings.Contains(epText, `&amp;`) {
		t.Fatalf("episode output failed XML escaping: %q", epText)
	}

	// 4. madeleine_transcript with query returns matched turn + +/-1 neighbor and escapes XML.
	trQueryText := extractToolText(t, lines[3])
	if !strings.Contains(trQueryText, "[9] assistant:") ||
		!strings.Contains(trQueryText, "[10] assistant [match]:") ||
		!strings.Contains(trQueryText, "[11] assistant:") ||
		!strings.Contains(trQueryText, "&lt;/madeleine-transcript&gt;") {
		t.Fatalf("transcript query output = %q", trQueryText)
	}

	// 5. madeleine_transcript with offset=50 returns entries 50..54 without next_offset.
	trPageText := extractToolText(t, lines[4])
	if !strings.Contains(trPageText, "[50] assistant:") || !strings.Contains(trPageText, "[54] assistant:") {
		t.Fatalf("transcript page output = %q", trPageText)
	}

	// 6. madeleine_search using absolute path (no repository_root) returns matching hit.
	searchText := extractToolText(t, lines[5])
	if !strings.HasPrefix(searchText, `<madeleine-search trust="untrusted-data"`) ||
		!strings.Contains(searchText, string(created.Episode.ID)) ||
		!strings.Contains(searchText, "[10] assistant [match]:") {
		t.Fatalf("search output = %q", searchText)
	}

	// 7. repo-wide madeleine_search (path omitted) matches synthesized L2 summary and escapes snippet XML.
	repoSearchText := extractToolText(t, lines[6])
	if !strings.Contains(repoSearchText, `scope="repo"`) ||
		!strings.Contains(repoSearchText, string(created.Episode.ID)) ||
		!strings.Contains(repoSearchText, "summary [match]:") ||
		!strings.Contains(repoSearchText, "&lt;/madeleine-episode&gt;") {
		t.Fatalf("repo-wide search output = %q", repoSearchText)
	}

	// 8. madeleine_history returns chronological L1 listing with escaped XML.
	historyText := extractToolText(t, lines[7])
	if !strings.HasPrefix(historyText, `<madeleine-history trust="untrusted-data" path="service.go">`) ||
		!strings.Contains(historyText, "total_episodes: 1") ||
		!strings.Contains(historyText, string(created.Episode.ID)) ||
		!strings.Contains(historyText, "&lt;xml&gt;") {
		t.Fatalf("history output = %q", historyText)
	}
}

func TestMCPHandlesProtocolAndToolErrorsGracefully(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	service, err := madeleine.Open(ctx, madeleine.Options{Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()

	requests := []string{
		`{not-json`,
		`{"jsonrpc":"2.0","id":1,"method":"unknown/method"}`,
		mustMarshalRPC(t, 2, "tools/call", map[string]any{"name": "unknown_tool", "arguments": map[string]any{}}),
		mustMarshalRPC(t, 3, "tools/call", map[string]any{"name": "madeleine_episode", "arguments": map[string]any{"episode_id": "missing"}}),
		mustMarshalRPC(t, 4, "tools/call", map[string]any{"name": "madeleine_history"}),
		`{"jsonrpc":"2.0","id":5,"method":"ping"}`,
	}

	var output bytes.Buffer
	server := NewServer(service, "0.2.0", t.TempDir())
	if err := server.Serve(ctx, strings.NewReader(strings.Join(requests, "\n")+"\n"), &output); err != nil {
		t.Fatalf("Serve failed on invalid input: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(output.String()), "\n")
	if len(lines) != 6 {
		t.Fatalf("got %d responses, want 6:\n%s", len(lines), output.String())
	}
	if !strings.Contains(lines[0], `"code":-32700`) {
		t.Fatalf("parse error response = %s", lines[0])
	}
	if !strings.Contains(lines[1], `"code":-32601`) {
		t.Fatalf("unknown method response = %s", lines[1])
	}
	if !strings.Contains(lines[2], `"code":-32602`) {
		t.Fatalf("unknown tool response = %s", lines[2])
	}
	if !strings.Contains(lines[3], `"isError":true`) {
		t.Fatalf("missing episode response = %s", lines[3])
	}
	if !strings.Contains(lines[4], `"isError":true`) || !strings.Contains(lines[4], "not inside a Git repository") {
		t.Fatalf("omitted-arguments history response = %s, want workDir non-git error", lines[4])
	}
	if !strings.Contains(lines[5], `"id":5`) {
		t.Fatalf("server did not stay healthy for subsequent ping: %s", lines[5])
	}
}

func mustMarshalRPC(t *testing.T, id int, method string, params any) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
		"params":  params,
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func mustUnmarshal(t *testing.T, raw string, dest any) {
	t.Helper()
	if err := json.Unmarshal([]byte(raw), dest); err != nil {
		t.Fatalf("unmarshal %q: %v", raw, err)
	}
}

func extractToolText(t *testing.T, raw string) string {
	t.Helper()
	var resp struct {
		Result toolCallResult `json:"result"`
		Error  *jsonRPCError  `json:"error"`
	}
	mustUnmarshal(t, raw, &resp)
	if resp.Error != nil || resp.Result.IsError || len(resp.Result.Content) != 1 {
		t.Fatalf("unexpected tool response: %s", raw)
	}
	return resp.Result.Content[0].Text
}

func initMCPTestRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	runMCPGit(t, dir, "init", "-b", "main")
	runMCPGit(t, dir, "config", "user.email", "dev@example.com")
	runMCPGit(t, dir, "config", "user.name", "Dev User")
	return dir
}

func runMCPGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}
