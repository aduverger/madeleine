package madeleine

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestCreatePublishListAndMultiRepoWorkspace(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	repoA := newTestGitRepository(t, "https://github.com/acme/repo-a.git")
	repoB := newTestGitRepository(t, "https://github.com/acme/repo-b.git")

	writeRepoFile(t, repoA, "a.go", "package a\n")
	shaA1 := commitRepo(t, repoA, "base a", "2026-01-01T00:00:00Z")
	setOriginHead(t, repoA, "main", shaA1)

	writeRepoFile(t, repoB, "b.go", "package b\n")
	shaB1 := commitRepo(t, repoB, "base b", "2026-01-01T00:00:00Z")
	setOriginHead(t, repoB, "main", shaB1)

	writeRepoFile(t, repoA, "a.go", "package a // v2\n")
	shaA2 := commitRepo(t, repoA, "feat: change a", "2026-01-02T00:00:00Z")

	writeRepoFile(t, repoB, "b.go", "package b // v2\n")
	shaB2 := commitRepo(t, repoB, "feat: change b", "2026-01-02T00:00:00Z")

	service, err := Open(ctx, Options{Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()

	started := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	ended := started.Add(5 * time.Minute)
	req := CreateEpisodeRequest{
		ConversationKey: ConversationKey{Harness: HarnessAGY, ExternalID: "conv-multi"},
		BoundaryCursor:  "step-42",
		StartedAt:       started,
		EndedAt:         ended,
		Entries: []TranscriptEntry{
			{Kind: TranscriptEntryUser, Text: "Update shared contract across repo A and repo B"},
			{Kind: TranscriptEntryAssistant, Text: "Using strict schema versioning to avoid wire breaks"},
			{Kind: TranscriptEntryMutation, Operation: "edit", Path: "a.go", Status: "success"},
			{Kind: TranscriptEntryCommit, CommitSHA: shaA2, Text: "feat: change a"},
		},
		Files: []EpisodeFileInput{
			{RepositoryRoot: repoA, Path: "a.go", BaseSHA: shaA1},
			{RepositoryRoot: repoB, Path: "b.go", BaseSHA: shaB1},
		},
		Commits: []EpisodeCommitInput{
			{RepositoryRoot: repoA, SHA: shaA2},
			{RepositoryRoot: repoB, SHA: shaB2},
		},
	}

	first, err := service.CreateEpisode(ctx, req)
	if err != nil {
		t.Fatalf("CreateEpisode: %v", err)
	}
	if !first.Created || len(first.Episode.Files) != 2 || len(first.Episode.Commits) != 2 {
		t.Fatalf("first = %#v", first)
	}

	// Idempotent retry on same (conversation_id, boundary_cursor).
	second, err := service.CreateEpisode(ctx, req)
	if err != nil {
		t.Fatalf("idempotent CreateEpisode: %v", err)
	}
	if second.Created || second.Episode.ID != first.Episode.ID {
		t.Fatalf("second = %#v, want existing episode %s", second, first.Episode.ID)
	}

	// Pending queue returns oldest-first globally with entries.
	pending, err := service.ListPendingEpisodes(ctx, ListPendingRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0].Episode.ID != first.Episode.ID || len(pending[0].Entries) != 4 {
		t.Fatalf("pending = %#v", pending)
	}

	// Validation errors on publish.
	if _, err := service.PublishEpisodeSummary(ctx, PublishEpisodeRequest{
		EpisodeID: first.Episode.ID,
		L1:        strings.Repeat("a", maxL1Characters+1),
		L2:        "Valid L2",
	}); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("oversized L1 error = %v, want ErrInvalidState", err)
	}

	// Publish summary.
	published, err := service.PublishEpisodeSummary(ctx, PublishEpisodeRequest{
		EpisodeID: first.Episode.ID,
		L1:        "Aligned wire contract across repo A and repo B.",
		L2:        "Detailed rationale for strict schema versioning across both repos.",
	})
	if err != nil {
		t.Fatal(err)
	}
	if published.SummaryStatus != SummaryStatusPublished {
		t.Fatalf("published = %#v", published)
	}

	// Idempotent publish with identical summaries succeeds; different summaries return ErrConflict.
	if _, err := service.PublishEpisodeSummary(ctx, PublishEpisodeRequest{
		EpisodeID: first.Episode.ID,
		L1:        "Aligned wire contract across repo A and repo B.",
		L2:        "Detailed rationale for strict schema versioning across both repos.",
	}); err != nil {
		t.Fatalf("idempotent publish: %v", err)
	}
	if _, err := service.PublishEpisodeSummary(ctx, PublishEpisodeRequest{
		EpisodeID: first.Episode.ID,
		L1:        "Different L1",
		L2:        "Different L2",
	}); !errors.Is(err, ErrConflict) {
		t.Fatalf("conflicting publish error = %v, want ErrConflict", err)
	}

	// Land only repo A; repo B stays unlanded.
	setOriginHead(t, repoA, "main", shaA2)
	recA, err := service.ReconcileRepository(ctx, ReconcileRepositoryRequest{RepositoryRoot: repoA})
	if err != nil {
		t.Fatal(err)
	}
	if recA.Landed != 1 {
		t.Fatalf("recA = %#v, want Landed=1", recA)
	}

	// GetEpisode works directly by episode_id without cwd repo and labels files by repository.
	detail, err := service.GetEpisode(ctx, EpisodeRequest{EpisodeID: first.Episode.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(detail.Files) != 2 || detail.EntryCount != 4 {
		t.Fatalf("detail = %#v", detail)
	}
	landedByLabel := make(map[string]bool)
	for _, f := range detail.Files {
		landedByLabel[f.RepositoryLabel+":"+f.Path] = f.Landed
	}
	if !landedByLabel["github.com/acme/repo-a:a.go"] {
		t.Fatalf("expected repo-a:a.go to be landed: %#v", detail.Files)
	}
	if landedByLabel["github.com/acme/repo-b:b.go"] {
		t.Fatalf("expected repo-b:b.go to remain unlanded: %#v", detail.Files)
	}

	// Checkout base commit on repo B: b.go must NOT be exposed because repo A landing must not leak B paths.
	git(t, repoB, "checkout", shaB1)
	ctxB, err := service.ContextForPaths(ctx, ContextRequest{RepositoryRoot: repoB, Paths: []string{"b.go"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(ctxB) != 1 || len(ctxB[0].Episodes) != 0 {
		t.Fatalf("repo B on base should have 0 episodes, got %#v", ctxB)
	}
}

func TestTranscriptSearchNeighborsAndPaging(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	repo := newTestGitRepository(t, "")
	writeRepoFile(t, repo, "a.go", "package a\n")

	service, err := Open(ctx, Options{Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()

	entries := make([]TranscriptEntry, 60)
	for i := range entries {
		text := "ordinary discussion turn"
		if i == 25 {
			text = "selected circuit-breaker threshold because upstream rate-limits burst traffic"
		}
		entries[i] = TranscriptEntry{Kind: TranscriptEntryAssistant, Text: text}
	}

	created, err := service.CreateEpisode(ctx, CreateEpisodeRequest{
		ConversationKey: ConversationKey{Harness: HarnessPi, ExternalID: "conv-transcript"},
		BoundaryCursor:  "b1",
		Entries:         entries,
		Files:           []EpisodeFileInput{{RepositoryRoot: repo, Path: "a.go"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Query search returns matched entry 25 plus +/-1 neighbors (24, 25, 26).
	searched, err := service.GetTranscript(ctx, TranscriptRequest{
		EpisodeID: created.Episode.ID,
		Query:     "circuit-breaker threshold",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(searched.Entries) != 3 ||
		searched.Entries[0].Position != 24 || searched.Entries[0].Matched ||
		searched.Entries[1].Position != 25 || !searched.Entries[1].Matched ||
		searched.Entries[2].Position != 26 || searched.Entries[2].Matched {
		t.Fatalf("searched entries = %#v", searched.Entries)
	}

	// Paged retrieval returns first 50, then remaining 10.
	page1, err := service.GetTranscript(ctx, TranscriptRequest{EpisodeID: created.Episode.ID, Offset: 0})
	if err != nil {
		t.Fatal(err)
	}
	if len(page1.Entries) != 50 || page1.NextOffset == nil || *page1.NextOffset != 50 || page1.TotalCount != 60 {
		t.Fatalf("page1 = len:%d next:%v total:%d", len(page1.Entries), page1.NextOffset, page1.TotalCount)
	}
	page2, err := service.GetTranscript(ctx, TranscriptRequest{EpisodeID: created.Episode.ID, Offset: *page1.NextOffset})
	if err != nil {
		t.Fatal(err)
	}
	if len(page2.Entries) != 10 || page2.NextOffset != nil {
		t.Fatalf("page2 = len:%d next:%v", len(page2.Entries), page2.NextOffset)
	}
}
