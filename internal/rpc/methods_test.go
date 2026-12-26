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

func TestEveryRPCv5Method(t *testing.T) {
	repository := initializeTestRepository(t, filepath.Join(t.TempDir(), "repository with spaces"))
	home := filepath.Join(t.TempDir(), "Madeleine home with spaces")
	ctx := context.Background()

	baseSHA := strings.TrimSpace(runGitOutput(t, repository, "rev-parse", "HEAD"))
	convKey := madeleine.ConversationKey{Harness: madeleine.HarnessPi, ExternalID: "conv-rpc-1"}

	// 1. checkpoint.record (without slice -> bumps compaction epoch)
	cpResp := callRPC(t, ctx, home, "checkpoint.record", madeleine.RecordCheckpointRequest{
		ConversationKey: convKey,
	})
	var cpRes recordCheckpointResponse
	decodeResult(t, cpResp, &cpRes)
	if cpRes.Created || cpRes.EpisodeID != "" {
		t.Fatalf("checkpoint.record = %#v", cpRes)
	}

	// Create a commit on the repo.
	path := filepath.Join(repository, "path with spaces.txt")
	if err := os.WriteFile(path, []byte("changed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit(t, repository, "add", "path with spaces.txt")
	runGit(t, repository, "commit", "-m", "feat: add spaced path")
	commitSHA := strings.TrimSpace(runGitOutput(t, repository, "rev-parse", "HEAD"))

	// 2. turn.observe
	turnResp := callRPC(t, ctx, home, "turn.observe", madeleine.ObserveTurnRequest{
		ConversationKey: convKey,
		Worktrees:       []madeleine.TurnWorktree{{RepositoryRoot: repository, PreviousHead: baseSHA}},
		Slice: &madeleine.TurnSlice{
			BoundaryCursor: "cursor-1",
			Entries: []madeleine.TranscriptEntryInput{
				{Kind: madeleine.TranscriptEntryUser, Text: "Add spaced path for testing"},
				{Kind: madeleine.TranscriptEntryAssistant, Text: "Using deterministic delimiter token"},
			},
			Files: []madeleine.EpisodeFileInput{{RepositoryRoot: repository, Path: path}},
		},
	})
	var turnRes observeTurnResponse
	decodeResult(t, turnResp, &turnRes)
	if !turnRes.Created || turnRes.EpisodeID == "" {
		t.Fatalf("turn.observe = %#v", turnRes)
	}
	if turnRes.CurrentHeadByWorktree[repository] != commitSHA {
		t.Fatalf("CurrentHeadByWorktree = %#v, want %s", turnRes.CurrentHeadByWorktree, commitSHA)
	}

	// 3. conversation.boundaries
	boundariesResp := callRPC(t, ctx, home, "conversation.boundaries", conversationBoundariesParams{
		ConversationKey: convKey,
	})
	var boundaries []string
	decodeResult(t, boundariesResp, &boundaries)
	if len(boundaries) != 1 || boundaries[0] != "cursor-1" {
		t.Fatalf("boundaries = %#v, want [cursor-1]", boundaries)
	}

	// 4. episode.list_pending (returns episode_id + pre-built prompt)
	pendingResp := callRPC(t, ctx, home, "episode.list_pending", listPendingParams{})
	var pending []pendingEpisodeResponse
	decodeResult(t, pendingResp, &pending)
	if len(pending) != 1 || pending[0].EpisodeID != turnRes.EpisodeID ||
		!strings.Contains(pending[0].Prompt, "deterministic delimiter token") {
		t.Fatalf("pending = %#v", pending)
	}

	// 5. episode.publish via raw_response (fenced JSON validated by internal/format)
	rawModelOutput := "```json\n" +
		`{"l1":"Added spaced path with deterministic delimiter.","l2":"Integration test verifying all 11 protocol v5 RPC methods.","category":"decision"}` +
		"\n```"
	pubResp := callRPC(t, ctx, home, "episode.publish", publishEpisodeParams{
		EpisodeID:   turnRes.EpisodeID,
		RawResponse: rawModelOutput,
	})
	var published publishEpisodeResponse
	decodeResult(t, pubResp, &published)
	if published.EpisodeID != turnRes.EpisodeID {
		t.Fatalf("published = %#v, want %q", published, turnRes.EpisodeID)
	}

	// 6. repository.reconcile
	runGit(t, repository, "update-ref", "refs/remotes/origin/main", commitSHA)
	runGit(t, repository, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	recResp := callRPC(t, ctx, home, "repository.reconcile", reconcileRepositoryParams{
		RepositoryRoot: repository,
	})
	var recRes madeleine.ReconcileResult
	decodeResult(t, recResp, &recRes)
	if recRes.Landed != 1 {
		t.Fatalf("recRes = %#v, want Landed=1", recRes)
	}

	// 7. context.for_path (returns episode_ids + pre-rendered XML; supports exclude_episode_ids)
	ctxResp := callRPC(t, ctx, home, "context.for_path", madeleine.ContextRequest{
		RepositoryRoot: repository,
		Path:           path,
	})
	var fc contextResponse
	decodeResult(t, ctxResp, &fc)
	if len(fc.EpisodeIDs) != 1 || fc.EpisodeIDs[0] != turnRes.EpisodeID ||
		!strings.Contains(fc.Rendered, `<madeleine-context trust="untrusted-data"`) ||
		!strings.Contains(fc.Rendered, "Added spaced path with deterministic delimiter.") {
		t.Fatalf("context.for_path = %#v", fc)
	}

	ctxExcludedResp := callRPC(t, ctx, home, "context.for_path", madeleine.ContextRequest{
		RepositoryRoot:    repository,
		Path:              path,
		ExcludeEpisodeIDs: []madeleine.EpisodeID{turnRes.EpisodeID},
	})
	var fcExcluded contextResponse
	decodeResult(t, ctxExcludedResp, &fcExcluded)
	if len(fcExcluded.EpisodeIDs) != 0 || fcExcluded.Rendered != "" {
		t.Fatalf("context.for_path excluded = %#v", fcExcluded)
	}

	// 8. episode.get (returns episode_id, summary_status, and pre-rendered XML)
	epResp := callRPC(t, ctx, home, "episode.get", episodeParams{
		EpisodeID: turnRes.EpisodeID,
	})
	var epOut episodeResponse
	decodeResult(t, epResp, &epOut)
	if epOut.EpisodeID != turnRes.EpisodeID || epOut.SummaryStatus != madeleine.SummaryStatusPublished ||
		!strings.Contains(epOut.Rendered, `<madeleine-episode trust="untrusted-data"`) ||
		!strings.Contains(epOut.Rendered, "transcript_entries: 3") {
		t.Fatalf("episode.get = %#v", epOut)
	}

	// 9. transcript.get (FTS5 query + pre-rendered XML)
	transcriptResp := callRPC(t, ctx, home, "transcript.get", madeleine.TranscriptRequest{
		EpisodeID: turnRes.EpisodeID,
		Query:     "deterministic delimiter",
	})
	var trOut transcriptResponse
	decodeResult(t, transcriptResp, &trOut)
	if trOut.EpisodeID != turnRes.EpisodeID || trOut.TotalCount != 3 ||
		!strings.Contains(trOut.Rendered, `<madeleine-transcript trust="untrusted-data"`) ||
		!strings.Contains(trOut.Rendered, "[match]") {
		t.Fatalf("transcript.get = %#v", trOut)
	}

	// 10. episode.search (path-scoped and repo-wide; returns optional path, query, hit_count, and pre-rendered XML)
	searchResp := callRPC(t, ctx, home, "episode.search", madeleine.SearchRequest{
		RepositoryRoot: repository,
		Path:           path,
		Query:          "delimiter",
	})
	var searchOut searchEpisodesResponse
	decodeResult(t, searchResp, &searchOut)
	if searchOut.HitCount != 1 || searchOut.Query != "delimiter" || searchOut.Path == "" ||
		!strings.Contains(searchOut.Rendered, `<madeleine-search trust="untrusted-data"`) ||
		!strings.Contains(searchOut.Rendered, string(turnRes.EpisodeID)) {
		t.Fatalf("episode.search (path) = %#v", searchOut)
	}

	repoSearchResp := callRPC(t, ctx, home, "episode.search", madeleine.SearchRequest{
		RepositoryRoot: repository,
		Query:          "Integration test verifying",
	})
	var repoSearchOut searchEpisodesResponse
	decodeResult(t, repoSearchResp, &repoSearchOut)
	if repoSearchOut.HitCount != 1 || repoSearchOut.Path != "" ||
		!strings.Contains(repoSearchOut.Rendered, `scope="repo"`) ||
		!strings.Contains(repoSearchOut.Rendered, string(turnRes.EpisodeID)) {
		t.Fatalf("episode.search (repo-wide summary) = %#v", repoSearchOut)
	}

	// 11. episode.history (path-scoped and repo-wide chronological listing)
	histResp := callRPC(t, ctx, home, "episode.history", madeleine.HistoryRequest{
		RepositoryRoot: repository,
		Path:           path,
	})
	var histOut historyEpisodesResponse
	decodeResult(t, histResp, &histOut)
	if histOut.TotalCount != 1 || histOut.Path == "" || histOut.NextOffset != nil ||
		!strings.Contains(histOut.Rendered, `<madeleine-history trust="untrusted-data"`) ||
		!strings.Contains(histOut.Rendered, string(turnRes.EpisodeID)) {
		t.Fatalf("episode.history (path) = %#v", histOut)
	}

	repoHistResp := callRPC(t, ctx, home, "episode.history", madeleine.HistoryRequest{
		RepositoryRoot: repository,
	})
	var repoHistOut historyEpisodesResponse
	decodeResult(t, repoHistResp, &repoHistOut)
	if repoHistOut.TotalCount != 1 || repoHistOut.Path != "" ||
		!strings.Contains(repoHistOut.Rendered, `scope="repo"`) ||
		!strings.Contains(repoHistOut.Rendered, string(turnRes.EpisodeID)) {
		t.Fatalf("episode.history (repo) = %#v", repoHistOut)
	}
}

func TestPublishInvalidRawResponseMapsToInvalidState(t *testing.T) {
	home := t.TempDir()
	for _, req := range []string{
		`{"protocol_version":5,"params":{"episode_id":"ep-1","raw_response":"not json"}}`,
		`{"protocol_version":5,"params":{"episode_id":"ep-1"}}`,
	} {
		var output, diagnostics bytes.Buffer
		outcome := Run(context.Background(), "episode.publish", strings.NewReader(req), &output, &diagnostics, home)
		if outcome != OutcomeOperationFailure || !strings.Contains(output.String(), `"code":"invalid_state"`) {
			t.Fatalf("req=%s outcome = %d, stdout = %q, stderr = %q", req, outcome, output.String(), diagnostics.String())
		}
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
