package rpc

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

type decodedResponse struct {
	ProtocolVersion int             `json:"protocol_version"`
	OK              bool            `json:"ok"`
	Result          json.RawMessage `json:"result"`
	Error           *responseError  `json:"error"`
}

func TestEveryRPCv2Method(t *testing.T) {
	repository := initializeTestRepository(t, filepath.Join(t.TempDir(), "repository with spaces"))
	home := filepath.Join(t.TempDir(), "Madeleine home with spaces")
	ctx := context.Background()

	// 1. repository.resolve
	resolveResp := callRPC(t, ctx, home, "repository.resolve", resolveRepositoryParams{Path: repository})
	var repo madeleine.Repository
	decodeResult(t, resolveResp, &repo)
	if repo.ID == "" {
		t.Fatalf("resolved repo = %#v", repo)
	}

	// 2. conversation.bump_compaction
	convKey := madeleine.ConversationKey{Harness: madeleine.HarnessPi, ExternalID: "conv-rpc-1"}
	bumpResp := callRPC(t, ctx, home, "conversation.bump_compaction", madeleine.BumpCompactionRequest{
		ConversationKey: convKey,
	})
	var conv madeleine.Conversation
	decodeResult(t, bumpResp, &conv)
	if conv.CompactionEpoch != 1 {
		t.Fatalf("compaction epoch = %d, want 1", conv.CompactionEpoch)
	}

	// Create a commit on the repo.
	path := filepath.Join(repo.WorktreeRoot, "path with spaces.txt")
	if err := os.WriteFile(path, []byte("changed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit(t, repository, "add", "path with spaces.txt")
	runGit(t, repository, "commit", "-m", "feat: add spaced path")
	commitSHA := strings.TrimSpace(runGitOutput(t, repository, "rev-parse", "HEAD"))

	// 3. episode.create
	createResp := callRPC(t, ctx, home, "episode.create", madeleine.CreateEpisodeRequest{
		ConversationKey: convKey,
		BoundaryCursor:  "cursor-1",
		Entries: []madeleine.TranscriptEntry{
			{Kind: madeleine.TranscriptEntryUser, Text: "Add spaced path for testing"},
			{Kind: madeleine.TranscriptEntryAssistant, Text: "Using deterministic delimiter token"},
		},
		Files:   []madeleine.EpisodeFileInput{{RepositoryRoot: repository, Path: path}},
		Commits: []madeleine.EpisodeCommitInput{{RepositoryRoot: repository, SHA: commitSHA}},
	})
	var created madeleine.CreateEpisodeResult
	decodeResult(t, createResp, &created)
	if !created.Created || created.Episode.ID == "" {
		t.Fatalf("created = %#v", created)
	}

	// 3b. conversation.boundaries
	boundariesResp := callRPC(t, ctx, home, "conversation.boundaries", madeleine.ConversationBoundariesRequest{
		ConversationKey: convKey,
	})
	var boundaries []string
	decodeResult(t, boundariesResp, &boundaries)
	if len(boundaries) != 1 || boundaries[0] != "cursor-1" {
		t.Fatalf("boundaries = %#v, want [cursor-1]", boundaries)
	}

	// 4. episode.sync_rebases
	syncResp := callRPC(t, ctx, home, "episode.sync_rebases", madeleine.SyncRebasesRequest{
		RepositoryRoot: repository,
	})
	var syncRes madeleine.SyncRebasesResult
	decodeResult(t, syncResp, &syncRes)
	if syncRes.RepositoryID != repo.ID {
		t.Fatalf("syncRes = %#v", syncRes)
	}

	// 5. episode.list_pending
	pendingResp := callRPC(t, ctx, home, "episode.list_pending", madeleine.ListPendingRequest{})
	var pending []madeleine.PendingEpisode
	decodeResult(t, pendingResp, &pending)
	if len(pending) != 1 || pending[0].Episode.ID != created.Episode.ID {
		t.Fatalf("pending = %#v", pending)
	}

	// 6. episode.publish
	pubResp := callRPC(t, ctx, home, "episode.publish", madeleine.PublishEpisodeRequest{
		EpisodeID: created.Episode.ID,
		L1:        "Added spaced path with deterministic delimiter.",
		L2:        "Integration test verifying all 11 protocol v2 RPC methods.",
	})
	var published madeleine.Episode
	decodeResult(t, pubResp, &published)
	if published.SummaryStatus != madeleine.SummaryStatusPublished {
		t.Fatalf("published = %#v", published)
	}

	// 7. repository.reconcile
	runGit(t, repository, "update-ref", "refs/remotes/origin/main", commitSHA)
	runGit(t, repository, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	recResp := callRPC(t, ctx, home, "repository.reconcile", madeleine.ReconcileRepositoryRequest{
		RepositoryRoot: repository,
	})
	var recRes madeleine.ReconcileResult
	decodeResult(t, recResp, &recRes)
	if recRes.Landed != 1 {
		t.Fatalf("recRes = %#v, want Landed=1", recRes)
	}

	// 8. context.for_paths
	ctxResp := callRPC(t, ctx, home, "context.for_paths", madeleine.ContextRequest{
		RepositoryRoot: repository,
		Paths:          []string{path},
	})
	var contexts []madeleine.FileContext
	decodeResult(t, ctxResp, &contexts)
	if len(contexts) != 1 || len(contexts[0].Episodes) != 1 ||
		contexts[0].Episodes[0].EpisodeID != created.Episode.ID ||
		contexts[0].Episodes[0].Scope != madeleine.ScopeLanded {
		t.Fatalf("contexts = %#v", contexts)
	}

	// 9. episode.get
	detailResp := callRPC(t, ctx, home, "episode.get", madeleine.EpisodeRequest{
		EpisodeID: created.Episode.ID,
	})
	var detail madeleine.EpisodeDetail
	decodeResult(t, detailResp, &detail)
	if detail.EpisodeID != created.Episode.ID || detail.EntryCount != 2 {
		t.Fatalf("detail = %#v", detail)
	}

	// 10. transcript.get (FTS5 query)
	transcriptResp := callRPC(t, ctx, home, "transcript.get", madeleine.TranscriptRequest{
		EpisodeID: created.Episode.ID,
		Query:     "deterministic delimiter",
	})
	var transcript madeleine.TranscriptView
	decodeResult(t, transcriptResp, &transcript)
	if len(transcript.Entries) != 2 || !transcript.Entries[1].Matched {
		t.Fatalf("transcript = %#v", transcript)
	}

	// 11. path.search
	searchResp := callRPC(t, ctx, home, "path.search", madeleine.SearchPathRequest{
		RepositoryRoot: repository,
		Path:           path,
		Query:          "delimiter",
	})
	var searchRes madeleine.SearchPathResult
	decodeResult(t, searchResp, &searchRes)
	if len(searchRes.Hits) != 1 || searchRes.Hits[0].EpisodeID != created.Episode.ID {
		t.Fatalf("searchRes = %#v", searchRes)
	}
}

func callRPC(t *testing.T, ctx context.Context, home, method string, params any) decodedResponse {
	t.Helper()
	request, err := json.Marshal(struct {
		ProtocolVersion int `json:"protocol_version"`
		Params          any `json:"params"`
	}{ProtocolVersion: ProtocolVersion, Params: params})
	if err != nil {
		t.Fatal(err)
	}

	var output, diagnostics bytes.Buffer
	outcome := Run(ctx, method, bytes.NewReader(request), &output, &diagnostics, home)
	if outcome != OutcomeSuccess {
		t.Fatalf("%s outcome = %d, stdout = %q, stderr = %q", method, outcome, output.String(), diagnostics.String())
	}
	if diagnostics.Len() != 0 {
		t.Fatalf("%s stderr = %q, want empty", method, diagnostics.String())
	}
	if strings.Count(output.String(), "\n") != 1 || !strings.HasSuffix(output.String(), "\n") {
		t.Fatalf("%s stdout is not one newline-terminated object: %q", method, output.String())
	}

	var response decodedResponse
	if err := json.Unmarshal(output.Bytes(), &response); err != nil {
		t.Fatalf("decode %s response: %v", method, err)
	}
	if response.ProtocolVersion != ProtocolVersion || !response.OK || response.Error != nil {
		t.Fatalf("%s response = %#v", method, response)
	}
	return response
}

func decodeResult(t *testing.T, response decodedResponse, destination any) {
	t.Helper()
	if err := json.Unmarshal(response.Result, destination); err != nil {
		t.Fatalf("decode result: %v", err)
	}
}

func initializeTestRepository(t *testing.T, directory string) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is unavailable")
	}
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	runGit(t, directory, "init", "-b", "main")
	runGit(t, directory, "config", "user.email", "test@example.com")
	runGit(t, directory, "config", "user.name", "Test User")
	if err := os.WriteFile(filepath.Join(directory, "initial.txt"), []byte("initial\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit(t, directory, "add", "initial.txt")
	runGit(t, directory, "commit", "-m", "initial")
	return directory
}

func runGit(t *testing.T, directory string, args ...string) {
	t.Helper()
	_ = runGitOutput(t, directory, args...)
}

func runGitOutput(t *testing.T, directory string, args ...string) string {
	t.Helper()
	command := exec.Command("git", args...)
	command.Dir = directory
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, output)
	}
	return string(output)
}
