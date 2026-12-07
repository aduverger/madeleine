package agy

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aduverger/madeleine/internal/gitcmd"
	"github.com/aduverger/madeleine/internal/madeleine"
)

func TestHookReadDeduplicatesAndInjectsOnPostInvocation(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	pluginData := t.TempDir()
	repo := initTestGitRepo(t)

	writeTestFile(t, filepath.Join(repo, "a.go"), "package main\n")
	writeTestFile(t, filepath.Join(repo, "b.go"), "package main\n")
	writeTestFile(t, filepath.Join(repo, "c.go"), "package main\n")
	sha := gitCommitAll(t, repo, "add a b c")

	service, err := madeleine.Open(ctx, madeleine.Options{Home: home})
	if err != nil {
		t.Fatalf("open service: %v", err)
	}
	created, err := service.CreateEpisode(ctx, madeleine.CreateEpisodeRequest{
		ConversationKey: madeleine.ConversationKey{Harness: madeleine.HarnessPi, ExternalID: "pi-session-1"},
		BoundaryCursor:  "pi-leaf-1",
		StartedAt:       time.Now().UTC().Add(-time.Minute),
		EndedAt:         time.Now().UTC(),
		Entries: []madeleine.TranscriptEntry{
			{Kind: madeleine.TranscriptEntryUser, Text: "Add retry helpers"},
			{Kind: madeleine.TranscriptEntryAssistant, Text: "Added exponential backoff across a/b/c."},
		},
		Files: []madeleine.EpisodeFileInput{
			{RepositoryRoot: repo, Path: filepath.Join(repo, "a.go")},
			{RepositoryRoot: repo, Path: filepath.Join(repo, "b.go")},
			{RepositoryRoot: repo, Path: filepath.Join(repo, "c.go")},
		},
		Commits: []madeleine.EpisodeCommitInput{
			{RepositoryRoot: repo, SHA: sha, Branch: "main"},
		},
	})
	if err != nil {
		t.Fatalf("create pi episode: %v", err)
	}
	if _, err := service.PublishEpisodeSummary(ctx, madeleine.PublishEpisodeRequest{
		EpisodeID: created.Episode.ID,
		L1:        "Introduced shared retry helpers to prevent cascading timeouts.",
		L2:        "Goal: avoid retry storms.\nDecisions: jittered backoff.",
	}); err != nil {
		t.Fatalf("publish episode: %v", err)
	}
	_ = service.Close()

	var spawned [][]string
	opts := HookOptions{
		Home:       home,
		PluginData: pluginData,
		SpawnDetached: func(args ...string) {
			spawned = append(spawned, append([]string(nil), args...))
		},
	}

	// Read 3 files touched by the SAME Pi Episode (also verifies Pi -> AGY cross-harness recall).
	for _, name := range []string{"a.go", "b.go", "c.go"} {
		resp := invokeHookJSON(t, HookPayload{
			HookEventName:  "PostToolUse",
			ConversationID: "agy-conv-1",
			CWD:            repo,
			ToolCall: &HookToolCall{
				Name: "read_file",
				Args: map[string]json.RawMessage{
					"Path": mustJSON(t, filepath.Join(repo, name)),
				},
			},
		}, opts)
		if strings.Contains(resp, "overwriteResult") {
			t.Fatalf("PostToolUse must never set overwriteResult: %s", resp)
		}
		if strings.TrimSpace(resp) != "{}" {
			t.Fatalf("PostToolUse response = %s, want {}", resp)
		}
	}

	// PostInvocation should emit ONE deduped systemMessage containing the Episode's L1 once.
	postInv := invokeHookJSON(t, HookPayload{
		HookEventName:  "PostInvocation",
		ConversationID: "agy-conv-1",
		CWD:            repo,
	}, opts)
	var parsed hookResponse
	if err := json.Unmarshal([]byte(postInv), &parsed); err != nil {
		t.Fatalf("decode PostInvocation response: %v (%s)", err, postInv)
	}
	if len(parsed.InjectSteps) != 1 || parsed.InjectSteps[0].SystemMessage == nil {
		t.Fatalf("expected 1 injected systemMessage, got %+v", parsed)
	}
	msg := parsed.InjectSteps[0].SystemMessage.SystemMessage
	if !strings.Contains(msg, `<madeleine-context trust="untrusted-data"`) {
		t.Fatalf("missing madeleine-context framing: %s", msg)
	}
	if strings.Count(msg, string(created.Episode.ID)) != 1 {
		t.Fatalf("expected episode ID exactly once, got %d in:\n%s", strings.Count(msg, string(created.Episode.ID)), msg)
	}
	if !strings.Contains(msg, "Introduced shared retry helpers to prevent cascading timeouts.") {
		t.Fatalf("missing L1 summary in injected context:\n%s", msg)
	}

	// Subsequent PostInvocation emits {} because the queue is drained.
	second := invokeHookJSON(t, HookPayload{
		HookEventName:  "PostInvocation",
		ConversationID: "agy-conv-1",
		CWD:            repo,
	}, opts)
	if strings.TrimSpace(second) != "{}" {
		t.Fatalf("second PostInvocation = %s, want {}", second)
	}

	if len(spawned) == 0 {
		t.Fatal("expected background reconcile spawn on first repository discovery")
	}
}

func TestHookSummarizingEnvShortCircuits(t *testing.T) {
	home := t.TempDir()
	pluginData := t.TempDir()
	spawnCalled := false
	t.Setenv("MADELEINE_SUMMARIZING", "1")

	resp := invokeHookJSON(t, HookPayload{
		HookEventName:  "SessionStart",
		ConversationID: "agy-conv-recursive",
		CWD:            home,
	}, HookOptions{
		Home:       home,
		PluginData: pluginData,
		SpawnDetached: func(...string) {
			spawnCalled = true
		},
	})

	if strings.TrimSpace(resp) != "{}" {
		t.Fatalf("response = %s, want {}", resp)
	}
	if spawnCalled {
		t.Fatal("expected no background spawns when MADELEINE_SUMMARIZING=1")
	}
}

func TestHookConcurrentReadsInjectCombinedContextAndHydrateResume(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	pluginData := t.TempDir()
	repo := initTestGitRepo(t)

	file1 := filepath.Join(repo, "alpha.go")
	file2 := filepath.Join(repo, "beta.go")
	writeTestFile(t, file1, "package main\n")
	sha1 := gitCommitAll(t, repo, "add alpha")
	writeTestFile(t, file2, "package main\n")
	sha2 := gitCommitAll(t, repo, "add beta")

	service, err := madeleine.Open(ctx, madeleine.Options{Home: home})
	if err != nil {
		t.Fatalf("open service: %v", err)
	}
	ep1, err := service.CreateEpisode(ctx, madeleine.CreateEpisodeRequest{
		ConversationKey: madeleine.ConversationKey{Harness: madeleine.HarnessAGY, ExternalID: "prior-conv"},
		BoundaryCursor:  "step:5",
		StartedAt:       time.Now().UTC().Add(-2 * time.Minute),
		EndedAt:         time.Now().UTC().Add(-time.Minute),
		Entries:         []madeleine.TranscriptEntry{{Kind: madeleine.TranscriptEntryUser, Text: "Add alpha"}},
		Files:           []madeleine.EpisodeFileInput{{RepositoryRoot: repo, Path: file1}},
		Commits:         []madeleine.EpisodeCommitInput{{RepositoryRoot: repo, SHA: sha1}},
	})
	if err != nil {
		t.Fatalf("create ep1: %v", err)
	}
	ep2, err := service.CreateEpisode(ctx, madeleine.CreateEpisodeRequest{
		ConversationKey: madeleine.ConversationKey{Harness: madeleine.HarnessAGY, ExternalID: "prior-conv"},
		BoundaryCursor:  "step:12",
		StartedAt:       time.Now().UTC().Add(-time.Minute),
		EndedAt:         time.Now().UTC(),
		Entries:         []madeleine.TranscriptEntry{{Kind: madeleine.TranscriptEntryUser, Text: "Add beta"}},
		Files:           []madeleine.EpisodeFileInput{{RepositoryRoot: repo, Path: file2}},
		Commits:         []madeleine.EpisodeCommitInput{{RepositoryRoot: repo, SHA: sha2}},
	})
	if err != nil {
		t.Fatalf("create ep2: %v", err)
	}
	if _, err := service.PublishEpisodeSummary(ctx, madeleine.PublishEpisodeRequest{
		EpisodeID: ep1.Episode.ID, L1: "Alpha rationale.", L2: "Alpha brief.",
	}); err != nil {
		t.Fatalf("publish ep1: %v", err)
	}
	if _, err := service.PublishEpisodeSummary(ctx, madeleine.PublishEpisodeRequest{
		EpisodeID: ep2.Episode.ID, L1: "Beta rationale.", L2: "Beta brief.",
	}); err != nil {
		t.Fatalf("publish ep2: %v", err)
	}
	_ = service.Close()

	opts := HookOptions{
		Home:          home,
		PluginData:    pluginData,
		SpawnDetached: func(...string) {},
	}

	// Fire parallel read_file hooks for two different Episodes in the same conversation.
	var wg sync.WaitGroup
	for _, target := range []string{file1, file2} {
		wg.Add(1)
		go func(p string) {
			defer wg.Done()
			invokeHookJSON(t, HookPayload{
				HookEventName:  "PostToolUse",
				ConversationID: "agy-parallel-reader",
				CWD:            repo,
				ToolCall: &HookToolCall{
					Name: "read_file",
					Args: map[string]json.RawMessage{"Path": mustJSON(t, p)},
				},
			}, opts)
		}(target)
	}
	wg.Wait()

	postInv := invokeHookJSON(t, HookPayload{
		HookEventName:  "PostInvocation",
		ConversationID: "agy-parallel-reader",
		CWD:            repo,
	}, opts)
	if !strings.Contains(postInv, "Alpha rationale.") || !strings.Contains(postInv, "Beta rationale.") {
		t.Fatalf("expected both parallel reads in combined PostInvocation injection, got:\n%s", postInv)
	}
	if !strings.Contains(postInv, "path: alpha.go") || !strings.Contains(postInv, "path: beta.go") {
		t.Fatalf("expected multi-path grouping headers, got:\n%s", postInv)
	}

	// Resuming "prior-conv" with fresh PLUGIN_DATA must hydrate LastStepIndex >= max(boundaries, LastCheckpointStep).
	resumeTranscript := filepath.Join(t.TempDir(), "resume_transcript.jsonl")
	writeTestFile(t, resumeTranscript, `{"step_index":20,"type":"CHECKPOINT","created_at":"2026-12-07T10:00:00Z","content":"# Resuming from a compaction"}`+"\n")
	freshPluginData := t.TempDir()
	invokeHookJSON(t, HookPayload{
		HookEventName:  "SessionStart",
		ConversationID: "prior-conv",
		CWD:            repo,
		TranscriptPath: resumeTranscript,
	}, HookOptions{
		Home:          home,
		PluginData:    freshPluginData,
		SpawnDetached: func(...string) {},
	})
	rawState, err := os.ReadFile(filepath.Join(freshPluginData, "prior-conv.json"))
	if err != nil {
		t.Fatalf("read hydrated state: %v", err)
	}
	var hydrated ConversationState
	if err := json.Unmarshal(rawState, &hydrated); err != nil {
		t.Fatalf("decode hydrated state: %v", err)
	}
	if hydrated.LastCheckpointStep != 20 || hydrated.LastStepIndex != 20 {
		t.Fatalf("hydrated state = (LastCheckpointStep=%d, LastStepIndex=%d), want (20, 20)",
			hydrated.LastCheckpointStep, hydrated.LastStepIndex)
	}
}

func TestHookStopCapturesAmendAndErrorTermination(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	pluginData := t.TempDir()
	repo := initTestGitRepo(t)

	writeTestFile(t, filepath.Join(repo, "init.txt"), "init\n")
	gitCommitAll(t, repo, "init")

	transcriptPath := filepath.Join(t.TempDir(), "transcript_full.jsonl")
	opts := HookOptions{
		Home:          home,
		PluginData:    pluginData,
		SpawnDetached: func(...string) {},
	}

	// Turn 1: create an Episode with an old AuthorDate (>1h ago) and terminate with ERROR after committing.
	invokeHookJSON(t, HookPayload{
		HookEventName:  "PreInvocation",
		ConversationID: "agy-amend-err",
		CWD:            repo,
		InvocationNum:  0,
		TranscriptPath: transcriptPath,
	}, opts)

	fileA := filepath.Join(repo, "a.go")
	writeTestFile(t, fileA, "package main\nfunc a() {}\n")
	oldAuthorDate := time.Now().UTC().Add(-2 * time.Hour).Format(time.RFC3339)
	runGit(t, repo, "add", "-A")
	cmd := exec.CommandContext(ctx, "git", "commit", "-m", "add a")
	cmd.Dir = repo
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_DATE="+oldAuthorDate)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git commit: %v\n%s", err, out)
	}
	origSHA, err := gitcmd.HeadSHA(ctx, repo)
	if err != nil {
		t.Fatalf("HeadSHA: %v", err)
	}

	nowStr := time.Now().UTC().Format(time.RFC3339)
	turn1Lines := []string{
		`{"step_index":0,"type":"USER_INPUT","created_at":"` + nowStr + `","content":"<USER_REQUEST>\nAdd a\n</USER_REQUEST>"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"` + nowStr + `","content":"Added a.","tool_calls":[{"name":"write_file","args":{"Path":` + string(mustJSON(t, fileA)) + `}}]}`,
	}
	writeTestFile(t, transcriptPath, strings.Join(turn1Lines, "\n")+"\n")

	invokeHookJSON(t, HookPayload{
		HookEventName:     "Stop",
		ConversationID:    "agy-amend-err",
		CWD:               repo,
		TranscriptPath:    transcriptPath,
		TerminationReason: "ERROR",
	}, opts)

	// Turn 2: edit b.go and run git commit --amend --no-edit (AuthorDate remains 2h old; CommitterDate is now).
	invokeHookJSON(t, HookPayload{
		HookEventName:  "PreInvocation",
		ConversationID: "agy-amend-err",
		CWD:            repo,
		InvocationNum:  0,
		TranscriptPath: transcriptPath,
	}, opts)

	fileB := filepath.Join(repo, "b.go")
	writeTestFile(t, fileB, "package main\nfunc b() {}\n")
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "--amend", "--no-edit")
	amendedSHA, err := gitcmd.HeadSHA(ctx, repo)
	if err != nil || amendedSHA == origSHA {
		t.Fatalf("expected amended SHA != origSHA (%s vs %s, err=%v)", amendedSHA, origSHA, err)
	}

	turn2Lines := append(turn1Lines,
		`{"step_index":2,"type":"USER_INPUT","created_at":"`+nowStr+`","content":"<USER_REQUEST>\nAlso add b and amend\n</USER_REQUEST>"}`,
		`{"step_index":3,"type":"PLANNER_RESPONSE","created_at":"`+nowStr+`","content":"Added b and amended.","tool_calls":[{"name":"write_file","args":{"Path":`+string(mustJSON(t, fileB))+`}}]}`,
	)
	writeTestFile(t, transcriptPath, strings.Join(turn2Lines, "\n")+"\n")

	invokeHookJSON(t, HookPayload{
		HookEventName:     "Stop",
		ConversationID:    "agy-amend-err",
		CWD:               repo,
		TranscriptPath:    transcriptPath,
		TerminationReason: "NO_TOOL_CALL",
	}, opts)

	service, err := madeleine.Open(ctx, madeleine.Options{Home: home})
	if err != nil {
		t.Fatalf("open service: %v", err)
	}
	defer service.Close()

	pending, err := service.ListPendingEpisodes(ctx, madeleine.ListPendingRequest{Limit: 10})
	if err != nil {
		t.Fatalf("list pending: %v", err)
	}
	if len(pending) != 2 {
		t.Fatalf("got %d episodes, want 2 (original captured on ERROR Stop + amended turn)", len(pending))
	}
	if pending[0].Episode.Commits[0].OriginalSHA != origSHA || pending[0].Episode.Commits[0].CurrentSHA != amendedSHA {
		t.Fatalf("first episode commit not updated to amended SHA: %+v", pending[0].Episode.Commits[0])
	}
	if pending[1].Episode.Commits[0].CurrentSHA != amendedSHA {
		t.Fatalf("second episode commit = %+v, want amended SHA %s", pending[1].Episode.Commits[0], amendedSHA)
	}
}

func TestHookStopCreatesEpisodeTracksRebaseAndSharesWithPi(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	pluginData := t.TempDir()

	bare := t.TempDir()
	runGit(t, bare, "init", "--bare", "-b", "main")

	repo := t.TempDir()
	runGit(t, repo, "init", "-b", "main")
	runGit(t, repo, "config", "user.name", "Test User")
	runGit(t, repo, "config", "user.email", "test@example.com")
	runGit(t, repo, "remote", "add", "origin", bare)

	writeTestFile(t, filepath.Join(repo, "base.txt"), "base\n")
	gitCommitAll(t, repo, "initial commit")
	runGit(t, repo, "push", "-u", "origin", "main")
	runGit(t, repo, "remote", "set-head", "origin", "main")

	// Start feature branch.
	runGit(t, repo, "checkout", "-b", "feat/retry")

	transcriptPath := filepath.Join(t.TempDir(), "transcript_full.jsonl")
	var spawned [][]string
	opts := HookOptions{
		Home:       home,
		PluginData: pluginData,
		SpawnDetached: func(args ...string) {
			spawned = append(spawned, append([]string(nil), args...))
		},
	}

	invokeHookJSON(t, HookPayload{
		HookEventName:  "SessionStart",
		ConversationID: "agy-conv-2",
		CWD:            repo,
		WorkspacePaths: []string{repo},
		TranscriptPath: transcriptPath,
	}, opts)

	invokeHookJSON(t, HookPayload{
		HookEventName:  "PreInvocation",
		ConversationID: "agy-conv-2",
		CWD:            repo,
		InvocationNum:  0,
		TranscriptPath: transcriptPath,
	}, opts)

	// Simulate editing app.go and committing on feature branch.
	appPath := filepath.Join(repo, "app.go")
	writeTestFile(t, appPath, "package main\nfunc retry() {}\n")
	invokeHookJSON(t, HookPayload{
		HookEventName:  "PostToolUse",
		ConversationID: "agy-conv-2",
		CWD:            repo,
		TranscriptPath: transcriptPath,
		ToolCall: &HookToolCall{
			Name: "write_file",
			Args: map[string]json.RawMessage{"Path": mustJSON(t, appPath)},
		},
	}, opts)

	origSHA := gitCommitAll(t, repo, "add retry helper")
	invokeHookJSON(t, HookPayload{
		HookEventName:  "PostToolUse",
		ConversationID: "agy-conv-2",
		CWD:            repo,
		TranscriptPath: transcriptPath,
		ToolCall: &HookToolCall{
			Name: "run_command",
			Args: map[string]json.RawMessage{"CommandLine": mustJSON(t, "git commit -m 'add retry helper'")},
		},
	}, opts)

	nowStr := time.Now().UTC().Format(time.RFC3339)
	transcriptLines := []string{
		`{"step_index":0,"type":"USER_INPUT","created_at":"` + nowStr + `","content":"<USER_REQUEST>\nAdd retry helper\n</USER_REQUEST>"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"` + nowStr + `","content":"Added retry helper.","tool_calls":[{"name":"write_file","args":{"Path":` + string(mustJSON(t, appPath)) + `}}]}`,
	}
	writeTestFile(t, transcriptPath, strings.Join(transcriptLines, "\n")+"\n")

	invokeHookJSON(t, HookPayload{
		HookEventName:     "Stop",
		ConversationID:    "agy-conv-2",
		CWD:               repo,
		TranscriptPath:    transcriptPath,
		TerminationReason: "NO_TOOL_CALL",
	}, opts)

	service, err := madeleine.Open(ctx, madeleine.Options{Home: home})
	if err != nil {
		t.Fatalf("open service: %v", err)
	}
	defer service.Close()

	pending, err := service.ListPendingEpisodes(ctx, madeleine.ListPendingRequest{Limit: 10})
	if err != nil {
		t.Fatalf("list pending: %v", err)
	}
	if len(pending) != 1 {
		t.Fatalf("got %d pending episodes, want 1", len(pending))
	}
	epID := pending[0].Episode.ID
	if pending[0].Episode.Harness != madeleine.HarnessAGY {
		t.Fatalf("harness = %q, want agy", pending[0].Episode.Harness)
	}
	if len(pending[0].Episode.Commits) != 1 || pending[0].Episode.Commits[0].OriginalSHA != origSHA {
		t.Fatalf("unexpected commits: %+v", pending[0].Episode.Commits)
	}

	// Verify AGY -> Pi cross-harness recall against the same SQLite DB.
	piKey := madeleine.ConversationKey{Harness: madeleine.HarnessPi, ExternalID: "pi-reader-1"}
	contexts, err := service.ContextForPaths(ctx, madeleine.ContextRequest{
		RepositoryRoot:  repo,
		Paths:           []string{appPath},
		ConversationKey: &piKey,
	})
	if err != nil {
		t.Fatalf("Pi ContextForPaths failed: %v", err)
	}
	if len(contexts) != 1 || len(contexts[0].Episodes) != 1 || contexts[0].Episodes[0].EpisodeID != epID {
		t.Fatalf("Pi did not see AGY episode: %+v", contexts)
	}

	// Advance origin/main from another clone and rebase feat/retry onto origin/main.
	other := t.TempDir()
	runGit(t, other, "clone", bare, ".")
	runGit(t, other, "config", "user.name", "Other")
	runGit(t, other, "config", "user.email", "other@example.com")
	writeTestFile(t, filepath.Join(other, "other.txt"), "upstream\n")
	gitCommitAll(t, other, "upstream change")
	runGit(t, other, "push", "origin", "main")

	runGit(t, repo, "fetch", "origin")

	// Start turn 2, run git rebase origin/main, then Stop.
	invokeHookJSON(t, HookPayload{
		HookEventName:  "PreInvocation",
		ConversationID: "agy-conv-2",
		CWD:            repo,
		InvocationNum:  0,
		TranscriptPath: transcriptPath,
	}, opts)
	runGit(t, repo, "rebase", "origin/main")
	rebasedSHA, err := gitcmd.HeadSHA(ctx, repo)
	if err != nil || rebasedSHA == origSHA {
		t.Fatalf("expected new rebased SHA (orig=%s, rebased=%s, err=%v)", origSHA, rebasedSHA, err)
	}
	invokeHookJSON(t, HookPayload{
		HookEventName:  "PostToolUse",
		ConversationID: "agy-conv-2",
		CWD:            repo,
		TranscriptPath: transcriptPath,
		ToolCall: &HookToolCall{
			Name: "run_command",
			Args: map[string]json.RawMessage{"CommandLine": mustJSON(t, "git rebase origin/main")},
		},
	}, opts)
	invokeHookJSON(t, HookPayload{
		HookEventName:     "Stop",
		ConversationID:    "agy-conv-2",
		CWD:               repo,
		TranscriptPath:    transcriptPath,
		TerminationReason: "NO_TOOL_CALL",
	}, opts)

	// Must NOT create a duplicate Episode, AND commit current_sha must be updated to rebasedSHA.
	pendingAfter, err := service.ListPendingEpisodes(ctx, madeleine.ListPendingRequest{Limit: 10})
	if err != nil {
		t.Fatalf("list pending after rebase: %v", err)
	}
	if len(pendingAfter) != 1 {
		t.Fatalf("got %d pending episodes after rebase, want 1", len(pendingAfter))
	}
	if pendingAfter[0].Episode.Commits[0].CurrentSHA != rebasedSHA {
		t.Fatalf("CurrentSHA = %s, want rebased SHA %s", pendingAfter[0].Episode.Commits[0].CurrentSHA, rebasedSHA)
	}

	// Verify episode is still visible on read after rebase!
	afterRebaseCtx, err := service.ContextForPaths(ctx, madeleine.ContextRequest{
		RepositoryRoot:  repo,
		Paths:           []string{appPath},
		ConversationKey: &piKey,
	})
	if err != nil || len(afterRebaseCtx) != 1 || len(afterRebaseCtx[0].Episodes) != 1 {
		t.Fatalf("expected episode visible after rebase, got %+v (err=%v)", afterRebaseCtx, err)
	}

	foundSummarizeSpawn := false
	for _, args := range spawned {
		if len(args) >= 3 && args[0] == "summarize" && args[1] == "--harness" && args[2] == "agy" {
			foundSummarizeSpawn = true
		}
	}
	if !foundSummarizeSpawn {
		t.Fatalf("expected detached summarize spawn, got %v", spawned)
	}
}

func TestHookCompactionCreatesTier1AndResurfacesAfterCheckpoint(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	pluginData := t.TempDir()
	repo := initTestGitRepo(t)
	writeTestFile(t, filepath.Join(repo, "init.txt"), "init\n")
	gitCommitAll(t, repo, "init")

	workFile := filepath.Join(repo, "feature.go")
	writeTestFile(t, workFile, "package main\n")

	transcriptPath := filepath.Join(t.TempDir(), "transcript_full.jsonl")
	opts := HookOptions{
		Home:          home,
		PluginData:    pluginData,
		SpawnDetached: func(...string) {},
	}

	invokeHookJSON(t, HookPayload{
		HookEventName:  "SessionStart",
		ConversationID: "agy-conv-compact",
		CWD:            repo,
		TranscriptPath: transcriptPath,
	}, opts)

	nowStr := time.Now().UTC().Format(time.RFC3339)
	writeTestFile(t, transcriptPath, strings.Join([]string{
		`{"step_index":0,"type":"USER_INPUT","created_at":"` + nowStr + `","content":"<USER_REQUEST>\nImplement feature\n</USER_REQUEST>"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"` + nowStr + `","content":"Implemented feature without committing yet.","tool_calls":[{"name":"write_file","args":{"Path":` + string(mustJSON(t, workFile)) + `}}]}`,
		`{"step_index":2,"type":"USER_INPUT","created_at":"` + nowStr + `","content":"<USER_REQUEST>\n/compact\n</USER_REQUEST>"}`,
		`{"step_index":3,"type":"CHECKPOINT","created_at":"` + nowStr + `","content":"# Resuming from a compaction"}`,
	}, "\n")+"\n")

	// Next PreInvocation after /compact detects CHECKPOINT, persists Tier 1 Episode, and bumps epoch.
	invokeHookJSON(t, HookPayload{
		HookEventName:  "PreInvocation",
		ConversationID: "agy-conv-compact",
		CWD:            repo,
		InvocationNum:  0,
		TranscriptPath: transcriptPath,
	}, opts)

	// Reading feature.go in the SAME conversation after compaction should inject the Tier 1 [session] Episode.
	invokeHookJSON(t, HookPayload{
		HookEventName:  "PostToolUse",
		ConversationID: "agy-conv-compact",
		CWD:            repo,
		TranscriptPath: transcriptPath,
		ToolCall: &HookToolCall{
			Name: "read_file",
			Args: map[string]json.RawMessage{"Path": mustJSON(t, workFile)},
		},
	}, opts)

	postInv := invokeHookJSON(t, HookPayload{
		HookEventName:  "PostInvocation",
		ConversationID: "agy-conv-compact",
		CWD:            repo,
	}, opts)
	if !strings.Contains(postInv, "[session]") {
		t.Fatalf("expected Tier 1 [session] episode injected after compaction, got: %s", postInv)
	}

	// Now commit feature.go without further edits; Stop should retroactively attach the commit to the Tier 1 Episode.
	commitSHA := gitCommitAll(t, repo, "commit feature after compact")
	invokeHookJSON(t, HookPayload{
		HookEventName:  "PostToolUse",
		ConversationID: "agy-conv-compact",
		CWD:            repo,
		TranscriptPath: transcriptPath,
		ToolCall: &HookToolCall{
			Name: "run_command",
			Args: map[string]json.RawMessage{"CommandLine": mustJSON(t, "git commit")},
		},
	}, opts)
	invokeHookJSON(t, HookPayload{
		HookEventName:     "Stop",
		ConversationID:    "agy-conv-compact",
		CWD:               repo,
		TranscriptPath:    transcriptPath,
		TerminationReason: "NO_TOOL_CALL",
	}, opts)

	service, err := madeleine.Open(ctx, madeleine.Options{Home: home})
	if err != nil {
		t.Fatalf("open service: %v", err)
	}
	defer service.Close()

	pending, err := service.ListPendingEpisodes(ctx, madeleine.ListPendingRequest{Limit: 10})
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending = %+v, err = %v; want 1 episode", pending, err)
	}
	if len(pending[0].Episode.Commits) != 1 || pending[0].Episode.Commits[0].CurrentSHA != commitSHA {
		t.Fatalf("expected Tier 1 episode linked to %s, got commits %+v", commitSHA, pending[0].Episode.Commits)
	}
}

func TestHookMidSessionFirstEventHydratesWithoutBackfill(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	pluginData := t.TempDir()
	repo := initTestGitRepo(t)
	writeTestFile(t, filepath.Join(repo, "init.txt"), "init\n")
	gitCommitAll(t, repo, "init")

	oldFile := filepath.Join(repo, "legacy.go")
	newFile := filepath.Join(repo, "fresh.go")
	writeTestFile(t, oldFile, "package main\n")
	writeTestFile(t, newFile, "package main\n")

	nowStr := time.Now().UTC().Format(time.RFC3339)
	initialLines := []string{
		`{"step_index":0,"type":"USER_INPUT","created_at":"` + nowStr + `","content":"<USER_REQUEST>\nOld task 1\n</USER_REQUEST>"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"` + nowStr + `","content":"Edited legacy.go.","tool_calls":[{"name":"write_file","args":{"Path":` + string(mustJSON(t, oldFile)) + `}}]}`,
		`{"step_index":3,"type":"CHECKPOINT","created_at":"` + nowStr + `","content":"# Historical compaction 1"}`,
		`{"step_index":4,"type":"USER_INPUT","created_at":"` + nowStr + `","content":"<USER_REQUEST>\nOld task 2\n</USER_REQUEST>"}`,
		`{"step_index":5,"type":"PLANNER_RESPONSE","created_at":"` + nowStr + `","content":"Edited legacy.go again.","tool_calls":[{"name":"edit_file","args":{"Path":` + string(mustJSON(t, oldFile)) + `}}]}`,
		`{"step_index":7,"type":"CHECKPOINT","created_at":"` + nowStr + `","content":"# Historical compaction 2"}`,
	}
	transcriptPath := filepath.Join(t.TempDir(), "transcript_full.jsonl")
	writeTestFile(t, transcriptPath, strings.Join(initialLines, "\n")+"\n")

	opts := HookOptions{
		Home:          home,
		PluginData:    pluginData,
		SpawnDetached: func(...string) {},
	}

	// Simulate an already-open conversation whose first event omits TranscriptPath,
	// followed by PreInvocation with TranscriptPath (no SessionStart fired).
	invokeHookJSON(t, HookPayload{
		HookEventName:  "PostInvocation",
		ConversationID: "agy-conv-mid-session",
		CWD:            repo,
	}, opts)
	invokeHookJSON(t, HookPayload{
		HookEventName:  "PreInvocation",
		ConversationID: "agy-conv-mid-session",
		CWD:            repo,
		InvocationNum:  0,
		TranscriptPath: transcriptPath,
	}, opts)

	service, err := madeleine.Open(ctx, madeleine.Options{Home: home})
	if err != nil {
		t.Fatalf("open service: %v", err)
	}
	defer service.Close()

	pending, err := service.ListPendingEpisodes(ctx, madeleine.ListPendingRequest{Limit: 10})
	if err != nil {
		t.Fatalf("list pending: %v", err)
	}
	if len(pending) != 0 {
		t.Fatalf("expected 0 backfilled episodes on mid-session attach, got %d", len(pending))
	}

	// A subsequent compaction after attaching must still capture only the new slice.
	updatedLines := append(initialLines,
		`{"step_index":8,"type":"USER_INPUT","created_at":"`+nowStr+`","content":"<USER_REQUEST>\nNew post-install task\n</USER_REQUEST>"}`,
		`{"step_index":9,"type":"PLANNER_RESPONSE","created_at":"`+nowStr+`","content":"Edited fresh.go.","tool_calls":[{"name":"write_file","args":{"Path":`+string(mustJSON(t, newFile))+`}}]}`,
		`{"step_index":11,"type":"CHECKPOINT","created_at":"`+nowStr+`","content":"# New compaction"}`,
	)
	writeTestFile(t, transcriptPath, strings.Join(updatedLines, "\n")+"\n")

	invokeHookJSON(t, HookPayload{
		HookEventName:  "PreInvocation",
		ConversationID: "agy-conv-mid-session",
		CWD:            repo,
		InvocationNum:  0,
		TranscriptPath: transcriptPath,
	}, opts)

	pending, err = service.ListPendingEpisodes(ctx, madeleine.ListPendingRequest{Limit: 10})
	if err != nil {
		t.Fatalf("list pending after new compaction: %v", err)
	}
	if len(pending) != 1 {
		t.Fatalf("got %d pending episodes after new compaction, want 1", len(pending))
	}
	if len(pending[0].Episode.Files) != 1 || pending[0].Episode.Files[0].Path != "fresh.go" {
		t.Fatalf("expected only fresh.go in new episode, got files %+v", pending[0].Episode.Files)
	}
}

func TestHookFailsOpenOnMalformedInputAndNonGitFiles(t *testing.T) {
	home := t.TempDir()
	pluginData := t.TempDir()
	opts := HookOptions{
		Home:          home,
		PluginData:    pluginData,
		SpawnDetached: func(...string) {},
	}

	var out bytes.Buffer
	RunHook(context.Background(), strings.NewReader("{invalid json"), &out, opts)
	if strings.TrimSpace(out.String()) != "{}" {
		t.Fatalf("malformed input output = %q, want {}", out.String())
	}

	nonGitFile := filepath.Join(t.TempDir(), "notes.txt")
	writeTestFile(t, nonGitFile, "hello")
	resp := invokeHookJSON(t, HookPayload{
		HookEventName:  "PostToolUse",
		ConversationID: "agy-conv-nongit",
		CWD:            filepath.Dir(nonGitFile),
		ToolCall: &HookToolCall{
			Name: "read_file",
			Args: map[string]json.RawMessage{"Path": mustJSON(t, nonGitFile)},
		},
	}, opts)
	if strings.TrimSpace(resp) != "{}" {
		t.Fatalf("non-git read output = %q, want {}", resp)
	}
}

func TestPluginBundleFilesAreValid(t *testing.T) {
	pluginDir := filepath.Join("..", "..", "..", "harnesses", "agy")

	var manifest map[string]any
	decodeJSONFile(t, filepath.Join(pluginDir, "plugin.json"), &manifest)
	if manifest["name"] != "madeleine" {
		t.Fatalf("plugin.json name = %v, want madeleine", manifest["name"])
	}

	var hooks map[string]map[string]any
	decodeJSONFile(t, filepath.Join(pluginDir, "hooks.json"), &hooks)
	madeleineHook, ok := hooks["madeleine"]
	if !ok {
		t.Fatalf("hooks.json missing top-level 'madeleine' entry")
	}
	if _, hasPreToolUse := madeleineHook["PreToolUse"]; hasPreToolUse {
		t.Fatal("hooks.json must not register PreToolUse (empty responses deny tools and allow bypasses user prompts)")
	}
	for _, required := range []string{"SessionStart", "PreInvocation", "PostToolUse", "PostInvocation", "Stop"} {
		if _, exists := madeleineHook[required]; !exists {
			t.Fatalf("hooks.json missing required event %q", required)
		}
	}

	var mcpConfig struct {
		MCPServers map[string]struct {
			Command string   `json:"command"`
			Args    []string `json:"args"`
		} `json:"mcpServers"`
	}
	decodeJSONFile(t, filepath.Join(pluginDir, "mcp_config.json"), &mcpConfig)
	srv, ok := mcpConfig.MCPServers["madeleine"]
	if !ok || srv.Command != "madeleine" || len(srv.Args) != 1 || srv.Args[0] != "mcp" {
		t.Fatalf("unexpected mcp_config.json madeleine entry: %+v", srv)
	}

	rulesBytes, err := os.ReadFile(filepath.Join(pluginDir, "rules", "AGENTS.md"))
	if err != nil {
		t.Fatalf("read rules/AGENTS.md: %v", err)
	}
	for _, needle := range []string{"<madeleine-context", "madeleine_episode", "madeleine_transcript", "madeleine_search"} {
		if !strings.Contains(string(rulesBytes), needle) {
			t.Fatalf("rules/AGENTS.md missing %q", needle)
		}
	}
}

func invokeHookJSON(t *testing.T, payload HookPayload, opts HookOptions) string {
	t.Helper()
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	var out bytes.Buffer
	RunHook(context.Background(), bytes.NewReader(encoded), &out, opts)
	return out.String()
}

func decodeJSONFile(t *testing.T, path string, dest any) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if err := json.Unmarshal(raw, dest); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
}

func mustJSON(t *testing.T, value any) json.RawMessage {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal json: %v", err)
	}
	return encoded
}

func initTestGitRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	runGit(t, repo, "init", "-b", "main")
	runGit(t, repo, "config", "user.name", "Test User")
	runGit(t, repo, "config", "user.email", "test@example.com")
	return repo
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func gitCommitAll(t *testing.T, repo, message string) string {
	t.Helper()
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "-m", message)
	sha, err := gitcmd.HeadSHA(context.Background(), repo)
	if err != nil {
		t.Fatalf("HeadSHA: %v", err)
	}
	return sha
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(context.Background(), "git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, out)
	}
}
