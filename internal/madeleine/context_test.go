package madeleine

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestThreeTierVisibilityAntiEchoAndPendingFallback(t *testing.T) {
	ctx := context.Background()
	repo := newTestGitRepository(t, "https://github.com/acme/tiers.git")
	writeRepoFile(t, repo, "app.go", "package app // base\n")
	baseSHA := commitRepo(t, repo, "base", "2026-01-01T00:00:00Z")
	setOriginHead(t, repo, "main", baseSHA)

	service, err := Open(ctx, Options{Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()

	convA := ConversationKey{Harness: HarnessPi, ExternalID: "conv-A"}
	convB := ConversationKey{Harness: HarnessPi, ExternalID: "conv-B"}

	// Tier 1: Uncommitted Episode in convA at epoch 0.
	epTier1, err := service.CreateEpisode(ctx, CreateEpisodeRequest{
		ConversationKey: convA,
		BoundaryCursor:  "compact-1",
		Entries:         sampleEntries("Pre-compaction draft using token bucket limiter."),
		Files:           []EpisodeFileInput{{RepositoryRoot: repo, Path: "app.go"}},
		EndedAt:         time.Date(2026, 1, 2, 1, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}

	// Hidden in convA's own current epoch 0 (anti-echo).
	ctxSameEpoch, err := service.ContextForPaths(ctx, ContextRequest{
		RepositoryRoot:  repo,
		Paths:           []string{"app.go"},
		ConversationKey: &convA,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(ctxSameEpoch[0].Episodes) != 0 {
		t.Fatalf("same-epoch Tier 1 should be hidden by anti-echo, got %#v", ctxSameEpoch[0].Episodes)
	}

	// Hidden from another conversation convB.
	ctxOtherConv, err := service.ContextForPaths(ctx, ContextRequest{
		RepositoryRoot:  repo,
		Paths:           []string{"app.go"},
		ConversationKey: &convB,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(ctxOtherConv[0].Episodes) != 0 {
		t.Fatalf("Tier 1 must be hidden from other conversations, got %#v", ctxOtherConv[0].Episodes)
	}

	// After BumpCompactionEpoch on convA, Tier 1 is immediately visible to convA!
	bumped, err := service.BumpCompactionEpoch(ctx, BumpCompactionRequest{ConversationKey: convA})
	if err != nil || bumped.CompactionEpoch != 1 {
		t.Fatalf("BumpCompactionEpoch = %#v, %v", bumped, err)
	}
	ctxPostCompact, err := service.ContextForPaths(ctx, ContextRequest{
		RepositoryRoot:  repo,
		Paths:           []string{"app.go"},
		ConversationKey: &convA,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(ctxPostCompact[0].Episodes) != 1 ||
		ctxPostCompact[0].Episodes[0].EpisodeID != epTier1.Episode.ID ||
		ctxPostCompact[0].Episodes[0].Scope != ScopeSession ||
		ctxPostCompact[0].Episodes[0].L1 != pendingFallbackNoCommits {
		t.Fatalf("post-compact Tier 1 = %#v", ctxPostCompact[0].Episodes)
	}

	// Tier 2: Commit-before-compact on feature branch.
	git(t, repo, "checkout", "-b", "feat/limiter")
	writeRepoFile(t, repo, "app.go", "package app // limiter\n")
	branchSHA := commitRepo(t, repo, "feat: add token bucket limiter", "2026-01-02T02:00:00Z")

	epTier2, err := service.CreateEpisode(ctx, CreateEpisodeRequest{
		ConversationKey: convA,
		BoundaryCursor:  "commit-1",
		Entries:         sampleEntries("Implemented token bucket limiter to smooth bursty webhooks."),
		Files:           []EpisodeFileInput{{RepositoryRoot: repo, Path: "app.go", BaseSHA: baseSHA}},
		Commits:         []EpisodeCommitInput{{RepositoryRoot: repo, SHA: branchSHA}},
		EndedAt:         time.Date(2026, 1, 2, 2, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	// Retroactive linking graduated epTier1 to branchSHA as well!
	if epTier2.LinkedEpisodes != 1 {
		t.Fatalf("LinkedEpisodes = %d, want 1", epTier2.LinkedEpisodes)
	}

	// Bump compaction epoch for commit-before-compact workflow:
	if _, err := service.BumpCompactionEpoch(ctx, BumpCompactionRequest{ConversationKey: convA}); err != nil {
		t.Fatal(err)
	}

	// Pending Episode read immediately after compaction returns commit-subject fallback.
	ctxBranchPending, err := service.ContextForPaths(ctx, ContextRequest{
		RepositoryRoot:  repo,
		Paths:           []string{"app.go"},
		ConversationKey: &convA,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(ctxBranchPending[0].Episodes) != 2 ||
		ctxBranchPending[0].Episodes[0].EpisodeID != epTier2.Episode.ID ||
		ctxBranchPending[0].Episodes[0].Scope != ScopeBranch ||
		ctxBranchPending[0].Episodes[0].L1 != "feat: add token bucket limiter" {
		t.Fatalf("pending branch fallback = %#v", ctxBranchPending[0].Episodes)
	}

	// Different conversation convB on the same feature branch ALSO sees Tier 2 Episodes.
	ctxConvBOnBranch, err := service.ContextForPaths(ctx, ContextRequest{
		RepositoryRoot:  repo,
		Paths:           []string{"app.go"},
		ConversationKey: &convB,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(ctxConvBOnBranch[0].Episodes) != 2 {
		t.Fatalf("convB on same branch = %#v, want 2 episodes", ctxConvBOnBranch[0].Episodes)
	}

	// Publish epTier2: L1 replaces commit-subject fallback.
	if _, err := service.PublishEpisodeSummary(ctx, PublishEpisodeRequest{
		EpisodeID: epTier2.Episode.ID,
		L1:        "Smoothed webhook spikes with a token bucket limiter.",
		L2:        "Detailed token bucket implementation brief.",
	}); err != nil {
		t.Fatal(err)
	}
	ctxPublished, err := service.ContextForPaths(ctx, ContextRequest{
		RepositoryRoot:  repo,
		Paths:           []string{"app.go"},
		ConversationKey: &convB,
	})
	if err != nil {
		t.Fatal(err)
	}
	if ctxPublished[0].Episodes[0].L1 != "Smoothed webhook spikes with a token bucket limiter." {
		t.Fatalf("published L1 = %q", ctxPublished[0].Episodes[0].L1)
	}

	// SearchPath works on Tier 2 and finds matching turns + +/-1 neighbors.
	searchRes, err := service.SearchPath(ctx, SearchPathRequest{
		RepositoryRoot:  repo,
		Path:            "app.go",
		Query:           "bursty webhooks",
		ConversationKey: &convB,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(searchRes.Hits) != 1 || searchRes.Hits[0].EpisodeID != epTier2.Episode.ID || len(searchRes.Hits[0].Entries) != 3 {
		t.Fatalf("SearchPath Tier 2 = %#v", searchRes)
	}

	// Switching to main hides unlanded branch episodes.
	git(t, repo, "checkout", "main")
	ctxOnMain, err := service.ContextForPaths(ctx, ContextRequest{
		RepositoryRoot:  repo,
		Paths:           []string{"app.go"},
		ConversationKey: &convB,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(ctxOnMain[0].Episodes) != 0 {
		t.Fatalf("main must not see unlanded branch episodes, got %#v", ctxOnMain[0].Episodes)
	}

	// Switching to a sibling branch also hides unlanded branch episodes.
	git(t, repo, "checkout", "-b", "feat/unrelated")
	ctxSibling, err := service.ContextForPaths(ctx, ContextRequest{
		RepositoryRoot:  repo,
		Paths:           []string{"app.go"},
		ConversationKey: &convB,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(ctxSibling[0].Episodes) != 0 {
		t.Fatalf("sibling branch must not see unlanded branch episodes, got %#v", ctxSibling[0].Episodes)
	}

	// Tier 3: Land branchSHA onto origin/main and reconcile.
	git(t, repo, "checkout", "main")
	setOriginHead(t, repo, "main", branchSHA)
	rec, err := service.ReconcileRepository(ctx, ReconcileRepositoryRequest{RepositoryRoot: repo})
	if err != nil {
		t.Fatal(err)
	}
	if rec.Landed != 2 {
		t.Fatalf("rec = %#v, want 2 landed commits", rec)
	}

	// Prove Tier 3 read runs ZERO git calls by clearing PATH completely!
	t.Setenv("PATH", "")
	ctxTier3, err := service.ContextForPaths(ctx, ContextRequest{
		RepositoryRoot:  repo,
		Paths:           []string{"app.go"},
		ConversationKey: &convB,
	})
	if err != nil {
		t.Fatalf("Tier 3 read with empty PATH (zero git calls) failed: %v", err)
	}
	if len(ctxTier3[0].Episodes) != 2 || ctxTier3[0].Episodes[0].Scope != ScopeLanded {
		t.Fatalf("Tier 3 episodes = %#v", ctxTier3[0].Episodes)
	}
}

func TestContextForPathsCapsAtFiveNewestWhileSearchPathFindsOlderLandedEpisode(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	repo := newTestGitRepository(t, "")
	writeRepoFile(t, repo, "hot.go", "package hot\n")
	sha := commitRepo(t, repo, "feat: hot file", "2026-01-01T00:00:00Z")
	setOriginHead(t, repo, "main", sha)

	service, err := Open(ctx, Options{Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()

	baseTime := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	ids := make([]EpisodeID, 7)
	for i := range 7 {
		note := fmt.Sprintf("ordinary change %d", i)
		if i == 0 {
			note = "oldest episode explains historic-quirk-token invariant"
		}
		res, err := service.CreateEpisode(ctx, CreateEpisodeRequest{
			ConversationKey: ConversationKey{Harness: HarnessPi, ExternalID: fmt.Sprintf("conv-%d", i)},
			BoundaryCursor:  "b1",
			Entries:         sampleEntries(note),
			Files:           []EpisodeFileInput{{RepositoryRoot: repo, Path: "hot.go"}},
			Commits:         []EpisodeCommitInput{{RepositoryRoot: repo, SHA: sha}},
			EndedAt:         baseTime.Add(time.Duration(i) * time.Hour),
		})
		if err != nil {
			t.Fatal(err)
		}
		ids[i] = res.Episode.ID
	}

	if _, err := service.ReconcileRepository(ctx, ReconcileRepositoryRequest{RepositoryRoot: repo}); err != nil {
		t.Fatal(err)
	}

	contexts, err := service.ContextForPaths(ctx, ContextRequest{
		RepositoryRoot: repo,
		Paths:          []string{"hot.go"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(contexts[0].Episodes) != 5 {
		t.Fatalf("len(episodes) = %d, want 5", len(contexts[0].Episodes))
	}
	if contexts[0].Episodes[0].EpisodeID != ids[6] || contexts[0].Episodes[4].EpisodeID != ids[2] {
		t.Fatalf("expected newest 5 episodes (6..2), got %#v", contexts[0].Episodes)
	}

	// SearchPath searches ALL eligible episodes, finding oldest episode 0 beyond the top-5 L1 cap.
	search, err := service.SearchPath(ctx, SearchPathRequest{
		RepositoryRoot: repo,
		Path:           "hot.go",
		Query:          "historic-quirk-token",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(search.Hits) != 1 || search.Hits[0].EpisodeID != ids[0] {
		t.Fatalf("SearchPath hits = %#v, want oldest episode %s", search.Hits, ids[0])
	}
}
