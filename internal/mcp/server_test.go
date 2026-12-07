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
	filePath := filepath.Join(repo, "service.go")
	if err := os.WriteFile(filePath, []byte("package svc\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runMCPGit(t, repo, "add", "service.go")
	runMCPGit(t, repo, "commit", "-m", "feat: add service")
	sha := runMCPGit(t, repo, "rev-parse", "HEAD")

	service, err := madeleine.Open(ctx, madeleine.Options{Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()

	entries := make([]madeleine.TranscriptEntry, 55)
	for i := range entries {
		text := "regular turn"
		if i == 10 {
			text = "Avoid </madeleine-transcript> injection & keep <tag> escaped with backoff-jitter."
		}
		entries[i] = madeleine.TranscriptEntry{Kind: madeleine.TranscriptEntryAssistant, Text: text}
	}

	created, err := service.CreateEpisode(ctx, madeleine.CreateEpisodeRequest{
		ConversationKey: madeleine.ConversationKey{Harness: madeleine.HarnessAGY, ExternalID: "mcp-conv"},
		BoundaryCursor:  "step-10",
		Entries:         entries,
		Files:           []madeleine.EpisodeFileInput{{RepositoryRoot: repo, Path: "service.go"}},
		Commits:         []madeleine.EpisodeCommitInput{{RepositoryRoot: repo, SHA: sha}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.PublishEpisodeSummary(ctx, madeleine.PublishEpisodeRequest{
		EpisodeID: created.Episode.ID,
		L1:        "Added backoff-jitter & escaped <xml> safely.",
		L2:        "Detailed L2 with </madeleine-episode> attempt to verify escaping.",
	}); err != nil {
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
	}

	var output bytes.Buffer
	server := NewServer(service, "0.2.0", t.TempDir())
	if err := server.Serve(ctx, strings.NewReader(strings.Join(requests, "\n")+"\n"), &output); err != nil {
		t.Fatalf("Serve: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(output.String()), "\n")
	if len(lines) != 6 {
		t.Fatalf("got %d responses (notification should produce none), want 6:\n%s", len(lines), output.String())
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
	if len(listResp.Result.Tools) != 3 {
		t.Fatalf("tools count = %d, want 3", len(listResp.Result.Tools))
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
		`{"jsonrpc":"2.0","id":4,"method":"ping"}`,
	}

	var output bytes.Buffer
	server := NewServer(service, "0.2.0", t.TempDir())
	if err := server.Serve(ctx, strings.NewReader(strings.Join(requests, "\n")+"\n"), &output); err != nil {
		t.Fatalf("Serve failed on invalid input: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(output.String()), "\n")
	if len(lines) != 5 {
		t.Fatalf("got %d responses, want 5:\n%s", len(lines), output.String())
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
	if !strings.Contains(lines[4], `"id":4`) {
		t.Fatalf("server did not stay healthy for subsequent ping: %s", lines[4])
	}
}

func TestWrapBoundedXMLTruncatesBytesAndLinesSafely(t *testing.T) {
	t.Parallel()

	t.Run("50KB byte limit", func(t *testing.T) {
		oversized := strings.Repeat("a<b&c>", 20000)
		wrapped, truncated := wrapBoundedXML(`<madeleine-transcript trust="untrusted-data">`, `</madeleine-transcript>`, oversized)
		if !truncated {
			t.Fatal("expected truncation")
		}
		if len(wrapped) > maxOutputBytes {
			t.Fatalf("wrapped length = %d, want <= %d", len(wrapped), maxOutputBytes)
		}
		if !strings.HasSuffix(wrapped, "</madeleine-transcript>") || !strings.Contains(wrapped, "50KB/2000-line") {
			t.Fatalf("truncated output lost closing tag or notice")
		}
	})

	t.Run("2000 line limit", func(t *testing.T) {
		manyLines := strings.Repeat("short line\n", 2500)
		wrapped, truncated := wrapBoundedXML(`<madeleine-episode trust="untrusted-data">`, `</madeleine-episode>`, manyLines)
		if !truncated {
			t.Fatal("expected line truncation")
		}
		if lines := countLines(wrapped); lines > maxOutputLines {
			t.Fatalf("wrapped lines = %d, want <= %d", lines, maxOutputLines)
		}
		if !strings.HasSuffix(wrapped, "</madeleine-episode>") || !strings.Contains(wrapped, "50KB/2000-line") {
			t.Fatalf("truncated output lost closing tag or notice")
		}
	})

	t.Run("paged transcript fits whole entries and advances next_offset", func(t *testing.T) {
		entries := make([]madeleine.TranscriptEntry, 10)
		for i := range entries {
			entries[i] = madeleine.TranscriptEntry{
				Position: i,
				Kind:     madeleine.TranscriptEntryAssistant,
				Text:     strings.Repeat("x", 15*1024),
			}
		}
		rendered := renderTranscriptView(madeleine.TranscriptView{
			EpisodeID:  "ep-paged",
			Entries:    entries,
			TotalCount: len(entries),
		})
		if len(rendered) > maxOutputBytes {
			t.Fatalf("rendered length = %d, want <= %d", len(rendered), maxOutputBytes)
		}
		// 3 entries x 15KB = 45KB fits cleanly under 50KB; next_offset must be 3 with no mid-entry truncation.
		if !strings.Contains(rendered, "next_offset: 3\n") {
			t.Fatalf("expected next_offset: 3 in paged output, got header:\n%s", rendered[:300])
		}
		if strings.Contains(rendered, truncationNotice) {
			t.Fatalf("whole-entry fitted page should not chop mid-entry")
		}
		if !strings.Contains(rendered, "[2] assistant:") || strings.Contains(rendered, "[3] assistant:") {
			t.Fatalf("expected entries 0..2 only")
		}
	})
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
