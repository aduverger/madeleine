package madeleine

import (
	"context"
	"errors"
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

	// Tier 1: RecordCheckpoint atomically saves uncommitted Episode at epoch 0 and bumps to epoch 1!
	epTier1, err := service.RecordCheckpoint(ctx, RecordCheckpointRequest{
		ConversationKey: convA,
		Slice: &TurnSlice{
			BoundaryCursor: "compact-1",
			StartedAt:      time.Date(2026, 1, 2, 0, 55, 0, 0, time.UTC),
			EndedAt:        time.Date(2026, 1, 2, 1, 0, 0, 0, time.UTC),
			Entries:        sampleEntries("Pre-compaction draft using token bucket limiter."),
			Files:          []EpisodeFileInput{{RepositoryRoot: repo, Path: "app.go"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !epTier1.Created || epTier1.Episode == nil || epTier1.Episode.CompactionEpoch != 0 || epTier1.Conversation.CompactionEpoch != 1 {
		t.Fatalf("RecordCheckpoint = %#v", epTier1)
	}

	// Hidden from another conversation convB.
	ctxOtherConv, err := service.ContextForPath(ctx, ContextRequest{
		RepositoryRoot:  repo,
		Path:            "app.go",
		ConversationKey: &convB,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(ctxOtherConv.Episodes) != 0 {
		t.Fatalf("Tier 1 must be hidden from other conversations, got %#v", ctxOtherConv.Episodes)
	}

	// Immediately visible to convA after checkpoint because epoch bumped from 0 -> 1!
	ctxPostCompact, err := service.ContextForPath(ctx, ContextRequest{
		RepositoryRoot:  repo,
		Path:            "app.go",
		ConversationKey: &convA,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(ctxPostCompact.Episodes) != 1 ||
		ctxPostCompact.Episodes[0].EpisodeID != epTier1.Episode.ID ||
		ctxPostCompact.Episodes[0].Scope != ScopeSession ||
		ctxPostCompact.Episodes[0].L1 != pendingFallbackNoCommits {
		t.Fatalf("post-compact Tier 1 = %#v", ctxPostCompact.Episodes)
	}

	// ExcludeEpisodeIDs filters out already-injected episode IDs.
	ctxExcluded, err := service.ContextForPath(ctx, ContextRequest{
		RepositoryRoot:    repo,
		Path:              "app.go",
		ConversationKey:   &convA,
		ExcludeEpisodeIDs: []EpisodeID{epTier1.Episode.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(ctxExcluded.Episodes) != 0 {
		t.Fatalf("excluded episode still returned: %#v", ctxExcluded.Episodes)
	}

	// Tier 2: Commit-before-compact on feature branch.
	git(t, repo, "checkout", "-b", "feat/limiter")
	writeRepoFile(t, repo, "app.go", "package app // limiter\n")
	branchSHA := commitRepo(t, repo, "feat: add token bucket limiter", "2026-01-02T02:00:00Z")

	epTier2, err := service.ObserveTurn(ctx, ObserveTurnRequest{
		ConversationKey: convA,
		Worktrees:       []TurnWorktree{{RepositoryRoot: repo, PreviousHead: baseSHA}},
		Slice: &TurnSlice{
			BoundaryCursor: "commit-1",
			StartedAt:      time.Date(2026, 1, 2, 1, 55, 0, 0, time.UTC),
			EndedAt:        time.Date(2026, 1, 2, 2, 0, 0, 0, time.UTC),
			Entries:        sampleEntries("Implemented token bucket limiter to smooth bursty webhooks."),
			Files:          []EpisodeFileInput{{RepositoryRoot: repo, Path: "app.go"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !epTier2.Created || epTier2.Episode == nil || epTier2.LinkedEpisodes != 1 {
		t.Fatalf("ObserveTurn Tier 2 = %#v, want Created=true LinkedEpisodes=1", epTier2)
	}

	// Anti-echo: epTier2 was created at epoch 1 so convA in epoch 1 does NOT see epTier2 yet.
	ctxSameEpoch, err := service.ContextForPath(ctx, ContextRequest{
		RepositoryRoot:  repo,
		Path:            "app.go",
		ConversationKey: &convA,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(ctxSameEpoch.Episodes) != 1 || ctxSameEpoch.Episodes[0].EpisodeID != epTier1.Episode.ID {
		t.Fatalf("same-epoch Tier 2 should be hidden by anti-echo, got %#v", ctxSameEpoch.Episodes)
	}

	// Bump compaction epoch via RecordCheckpoint (slice=nil) for commit-before-compact workflow:
	cp2, err := service.RecordCheckpoint(ctx, RecordCheckpointRequest{ConversationKey: convA})
	if err != nil || cp2.Conversation.CompactionEpoch != 2 {
		t.Fatalf("RecordCheckpoint(nil) = %#v, %v", cp2, err)
	}

	// Pending Episode read immediately after compaction returns commit-subject fallback.
	ctxBranchPending, err := service.ContextForPath(ctx, ContextRequest{
		RepositoryRoot:  repo,
		Path:            "app.go",
		ConversationKey: &convA,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(ctxBranchPending.Episodes) != 2 ||
		ctxBranchPending.Episodes[0].EpisodeID != epTier2.Episode.ID ||
		ctxBranchPending.Episodes[0].Scope != ScopeBranch ||
		ctxBranchPending.Episodes[0].L1 != "feat: add token bucket limiter" {
		t.Fatalf("pending branch fallback = %#v", ctxBranchPending.Episodes)
	}

	// Different conversation convB on the same feature branch ALSO sees Tier 2 Episodes.
	ctxConvBOnBranch, err := service.ContextForPath(ctx, ContextRequest{
		RepositoryRoot:  repo,
		Path:            "app.go",
		ConversationKey: &convB,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(ctxConvBOnBranch.Episodes) != 2 {
		t.Fatalf("convB on same branch = %#v, want 2 episodes", ctxConvBOnBranch.Episodes)
	}

	// Publish epTier2: L1 replaces commit-subject fallback.
	if _, err := service.PublishEpisodeSummary(
		ctx,
		epTier2.Episode.ID,
		"Smoothed webhook spikes with a token bucket limiter.",
		"Detailed token bucket implementation brief.",
		CategoryDecision,
	); err != nil {
		t.Fatal(err)
	}
	ctxPublished, err := service.ContextForPath(ctx, ContextRequest{
		RepositoryRoot:  repo,
		Path:            "app.go",
		ConversationKey: &convB,
	})
	if err != nil {
		t.Fatal(err)
	}
	if ctxPublished.Episodes[0].L1 != "Smoothed webhook spikes with a token bucket limiter." {
		t.Fatalf("published L1 = %q", ctxPublished.Episodes[0].L1)
	}

	// SearchEpisodes works on Tier 2 and finds matching turns + +/-1 neighbors (and also matches auto-appended commit entry).
	searchRes, err := service.SearchEpisodes(ctx, SearchRequest{
		RepositoryRoot:  repo,
		Path:            "app.go",
		Query:           "bursty webhooks",
		ConversationKey: &convB,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(searchRes.Hits) != 1 || searchRes.Hits[0].EpisodeID != epTier2.Episode.ID || len(searchRes.Hits[0].Entries) != 3 {
		t.Fatalf("SearchEpisodes Tier 2 = %#v", searchRes)
	}

	// Switching to main hides unlanded branch episodes.
	git(t, repo, "checkout", "main")
	ctxOnMain, err := service.ContextForPath(ctx, ContextRequest{
		RepositoryRoot:  repo,
		Path:            "app.go",
		ConversationKey: &convB,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(ctxOnMain.Episodes) != 0 {
		t.Fatalf("main must not see unlanded branch episodes, got %#v", ctxOnMain.Episodes)
	}

	// Switching to a sibling branch also hides unlanded branch episodes.
	git(t, repo, "checkout", "-b", "feat/unrelated")
	ctxSibling, err := service.ContextForPath(ctx, ContextRequest{
		RepositoryRoot:  repo,
		Path:            "app.go",
		ConversationKey: &convB,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(ctxSibling.Episodes) != 0 {
		t.Fatalf("sibling branch must not see unlanded branch episodes, got %#v", ctxSibling.Episodes)
	}

	// Tier 3: Land branchSHA onto origin/main and reconcile.
	git(t, repo, "checkout", "main")
	setOriginHead(t, repo, "main", branchSHA)
	rec, err := service.ReconcileRepository(ctx, repo, 0)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Landed != 2 {
		t.Fatalf("rec = %#v, want 2 landed commits", rec)
	}

	// Prove Tier 3 read runs ZERO git calls by clearing PATH completely!
	// epTier1 and epTier2 shared branchSHA, so reconciliation folded them into 1 landed Episode.
	t.Setenv("PATH", "")
	ctxTier3, err := service.ContextForPath(ctx, ContextRequest{
		RepositoryRoot:  repo,
		Path:            "app.go",
		ConversationKey: &convB,
	})
	if err != nil {
		t.Fatalf("Tier 3 read with empty PATH (zero git calls) failed: %v", err)
	}
	if len(ctxTier3.Episodes) != 1 ||
		ctxTier3.Episodes[0].EpisodeID == epTier1.Episode.ID ||
		ctxTier3.Episodes[0].EpisodeID == epTier2.Episode.ID ||
		ctxTier3.Episodes[0].Scope != ScopeLanded ||
		ctxTier3.Episodes[0].L1 != "Smoothed webhook spikes with a token bucket limiter." {
		t.Fatalf("Tier 3 episodes = %#v", ctxTier3.Episodes)
	}
}

func TestContextForPathCapsAtSixWhileSearchPathFindsOlderLandedEpisode(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	repo := newTestGitRepository(t, "")
	writeRepoFile(t, repo, "hot.go", "package hot\n")
	prevSHA := commitRepo(t, repo, "base", "2026-01-01T00:00:00Z")

	service, err := Open(ctx, Options{Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()

	baseTime := time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC)
	ids := make([]EpisodeID, 8)
	for i := range 8 {
		writeRepoFile(t, repo, "hot.go", fmt.Sprintf("package hot\nconst V = %d\n", i))
		ts := baseTime.Add(time.Duration(i) * time.Hour)
		nextSHA := commitRepo(t, repo, fmt.Sprintf("feat: hot change %d", i), ts.Format(time.RFC3339))
		note := fmt.Sprintf("ordinary change %d", i)
		if i == 0 {
			note = "oldest episode explains historic-quirk-token invariant"
		}
		res, err := service.ObserveTurn(ctx, ObserveTurnRequest{
			ConversationKey: ConversationKey{Harness: HarnessPi, ExternalID: fmt.Sprintf("conv-%d", i)},
			Worktrees:       []TurnWorktree{{RepositoryRoot: repo, PreviousHead: prevSHA}},
			Slice: &TurnSlice{
				BoundaryCursor: "b1",
				Entries:        sampleEntries(note),
				Files:          []EpisodeFileInput{{RepositoryRoot: repo, Path: "hot.go"}},
				EndedAt:        ts,
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		ids[i] = res.Episode.ID
		prevSHA = nextSHA
	}

	setOriginHead(t, repo, "main", prevSHA)
	if _, err := service.ReconcileRepository(ctx, repo, 0); err != nil {
		t.Fatal(err)
	}

	fc, err := service.ContextForPath(ctx, ContextRequest{
		RepositoryRoot: repo,
		Path:           "hot.go",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(fc.Episodes) != 6 || fc.HiddenCount != 2 {
		t.Fatalf("len(episodes) = %d, HiddenCount = %d, want 6 and 2", len(fc.Episodes), fc.HiddenCount)
	}
	if fc.Episodes[0].EpisodeID != ids[7] || fc.Episodes[5].EpisodeID != ids[2] {
		t.Fatalf("expected newest 6 episodes (7..2), got %#v", fc.Episodes)
	}

	// Excluding top-6 episodes does not trickle out older episodes 0..1 on re-read,
	// and preserves the pre-exclusion HiddenCount (2).
	excluded, err := service.ContextForPath(ctx, ContextRequest{
		RepositoryRoot:    repo,
		Path:              "hot.go",
		ExcludeEpisodeIDs: []EpisodeID{ids[7], ids[6], ids[5], ids[4], ids[3], ids[2]},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(excluded.Episodes) != 0 || excluded.HiddenCount != 2 {
		t.Fatalf("expected 0 episodes and HiddenCount=2 when top 6 excluded, got %#v", excluded)
	}

	// Adding an unlanded Tier 2 branch episode increases HiddenCount from 2 to 3.
	git(t, repo, "checkout", "-b", "feat/extra")
	writeRepoFile(t, repo, "hot.go", "package hot\nconst V = 99\n")
	extraTS := baseTime.Add(9 * time.Hour)
	_ = commitRepo(t, repo, "feat: hot change 9", extraTS.Format(time.RFC3339))
	if _, err := service.ObserveTurn(ctx, ObserveTurnRequest{
		ConversationKey: ConversationKey{Harness: HarnessPi, ExternalID: "conv-branch"},
		Worktrees:       []TurnWorktree{{RepositoryRoot: repo, PreviousHead: prevSHA}},
		Slice: &TurnSlice{
			BoundaryCursor: "b1",
			Entries:        sampleEntries("branch change"),
			Files:          []EpisodeFileInput{{RepositoryRoot: repo, Path: "hot.go"}},
			EndedAt:        extraTS,
		},
	}); err != nil {
		t.Fatal(err)
	}
	withBranch, err := service.ContextForPath(ctx, ContextRequest{
		RepositoryRoot: repo,
		Path:           "hot.go",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(withBranch.Episodes) != 6 || withBranch.HiddenCount != 3 {
		t.Fatalf("with branch episode: len = %d, HiddenCount = %d, want 6 and 3", len(withBranch.Episodes), withBranch.HiddenCount)
	}

	// SearchEpisodes searches ALL eligible episodes, finding oldest episode 0 beyond the top-6 L1 cap.
	search, err := service.SearchEpisodes(ctx, SearchRequest{
		RepositoryRoot: repo,
		Path:           "hot.go",
		Query:          "historic-quirk-token",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(search.Hits) != 1 || search.Hits[0].EpisodeID != ids[0] {
		t.Fatalf("SearchEpisodes hits = %#v, want oldest episode %s", search.Hits, ids[0])
	}

	// HistoryEpisodes lists all 9 eligible episodes (8 landed + 1 branch) newest-first without needing a query,
	// and supports offset pagination (e.g. offset=6 fetches older episodes beyond the top-6 read cap).
	allHist, err := service.HistoryEpisodes(ctx, HistoryRequest{
		RepositoryRoot: repo,
		Path:           "hot.go",
	})
	if err != nil {
		t.Fatal(err)
	}
	if allHist.TotalCount != 9 || len(allHist.Episodes) != 9 || allHist.NextOffset != nil {
		t.Fatalf("HistoryEpisodes(offset=0) = %#v, want 9 episodes and nil NextOffset", allHist)
	}
	if allHist.Episodes[8].EpisodeID != ids[0] {
		t.Fatalf("oldest episode = %s, want %s", allHist.Episodes[8].EpisodeID, ids[0])
	}

	olderHist, err := service.HistoryEpisodes(ctx, HistoryRequest{
		RepositoryRoot: repo,
		Path:           "hot.go",
		Offset:         6,
	})
	if err != nil {
		t.Fatal(err)
	}
	if olderHist.TotalCount != 9 || len(olderHist.Episodes) != 3 || olderHist.Episodes[2].EpisodeID != ids[0] {
		t.Fatalf("HistoryEpisodes(offset=6) = %#v, want 3 older episodes ending with %s", olderHist, ids[0])
	}
	if _, err := service.HistoryEpisodes(ctx, HistoryRequest{
		RepositoryRoot: repo,
		Path:           "hot.go",
		Offset:         9,
	}); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("HistoryEpisodes(offset=9) err = %v, want ErrInvalidState", err)
	}
}

func TestSearchEpisodesRepoWideMatchesSummariesAndRespectsBranchVisibility(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	repo := newTestGitRepository(t, "https://github.com/acme/repo-wide.git")
	writeRepoFile(t, repo, "base.go", "package base\n")
	baseSHA := commitRepo(t, repo, "base", "2026-01-01T00:00:00Z")
	setOriginHead(t, repo, "main", baseSHA)

	service, err := Open(ctx, Options{Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()

	// Landed episode on file a.go with synthesized rationale ONLY in L2.
	writeRepoFile(t, repo, "a.go", "package a\n")
	landedSHA := commitRepo(t, repo, "feat: add a", "2026-01-02T01:00:00Z")
	epLanded, err := service.ObserveTurn(ctx, ObserveTurnRequest{
		ConversationKey: ConversationKey{Harness: HarnessAGY, ExternalID: "c1"},
		Worktrees:       []TurnWorktree{{RepositoryRoot: repo, PreviousHead: baseSHA}},
		Slice: &TurnSlice{
			BoundaryCursor: "b1",
			Entries:        sampleEntries("Added module a."),
			Files:          []EpisodeFileInput{{RepositoryRoot: repo, Path: "a.go"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.PublishEpisodeSummary(
		ctx,
		epLanded.Episode.ID,
		"Added module a.",
		"Chose idempotency-envelope-strategy to avoid duplicate billing.",
		CategoryDecision,
	); err != nil {
		t.Fatal(err)
	}
	setOriginHead(t, repo, "main", landedSHA)
	if _, err := service.ReconcileRepository(ctx, repo, 0); err != nil {
		t.Fatal(err)
	}

	// Unlanded episode on abandoned feature branch touching b.go mentioning the same term.
	git(t, repo, "checkout", "-b", "feat/abandoned")
	writeRepoFile(t, repo, "b.go", "package b\n")
	_ = commitRepo(t, repo, "feat: abandoned", "2026-01-02T02:00:00Z")
	epAbandoned, err := service.ObserveTurn(ctx, ObserveTurnRequest{
		ConversationKey: ConversationKey{Harness: HarnessAGY, ExternalID: "c2"},
		Worktrees:       []TurnWorktree{{RepositoryRoot: repo, PreviousHead: landedSHA}},
		Slice: &TurnSlice{
			BoundaryCursor: "b2",
			Entries:        sampleEntries("Trying idempotency-envelope-strategy on abandoned branch."),
			Files:          []EpisodeFileInput{{RepositoryRoot: repo, Path: "b.go"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// While on feat/abandoned, repo-wide search and history (Path == "") see BOTH landed and active-branch episodes.
	onBranch, err := service.SearchEpisodes(ctx, SearchRequest{
		RepositoryRoot: repo,
		Query:          "idempotency-envelope-strategy",
	})
	if err != nil {
		t.Fatal(err)
	}
	if onBranch.Path != "" || onBranch.RepositoryLabel != "github.com/acme/repo-wide" || len(onBranch.Hits) != 2 {
		t.Fatalf("repo-wide on branch = %#v, want 2 hits and repo label", onBranch)
	}
	histOnBranch, err := service.HistoryEpisodes(ctx, HistoryRequest{
		RepositoryRoot: repo,
	})
	if err != nil {
		t.Fatal(err)
	}
	if histOnBranch.Path != "" || histOnBranch.RepositoryLabel != "github.com/acme/repo-wide" ||
		histOnBranch.TotalCount != 2 || len(histOnBranch.Episodes) != 2 {
		t.Fatalf("repo-wide history on branch = %#v, want 2 episodes and repo label", histOnBranch)
	}

	// Switching back to main hides the unlanded branch episode for both search and history.
	git(t, repo, "checkout", "main")
	onMain, err := service.SearchEpisodes(ctx, SearchRequest{
		RepositoryRoot: repo,
		Query:          "idempotency-envelope-strategy",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(onMain.Hits) != 1 || onMain.Hits[0].EpisodeID != epLanded.Episode.ID ||
		onMain.Hits[0].SummarySnippet == "" || len(onMain.Hits[0].Entries) != 0 {
		t.Fatalf("repo-wide on main = %#v, want only landed summary hit %s (not abandoned %s)",
			onMain.Hits, epLanded.Episode.ID, epAbandoned.Episode.ID)
	}
	histOnMain, err := service.HistoryEpisodes(ctx, HistoryRequest{
		RepositoryRoot: repo,
	})
	if err != nil {
		t.Fatal(err)
	}
	if histOnMain.TotalCount != 1 || len(histOnMain.Episodes) != 1 || histOnMain.Episodes[0].EpisodeID != epLanded.Episode.ID {
		t.Fatalf("repo-wide history on main = %#v, want only landed episode %s", histOnMain, epLanded.Episode.ID)
	}
}

func TestSelectContextEpisodesSalienceAndReservedSlots(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	makeEp := func(id string, hour int, cat EpisodeCategory) EpisodeSummary {
		return EpisodeSummary{
			EpisodeID: EpisodeID(id),
			EndedAt:   base.Add(time.Duration(hour) * time.Hour),
			Category:  cat,
			Scope:     ScopeLanded,
		}
	}
	idsOf := func(eps []EpisodeSummary) []string {
		out := make([]string, len(eps))
		for i, ep := range eps {
			out[i] = string(ep.EpisodeID)
		}
		return out
	}

	cases := []struct {
		name     string
		eligible []EpisodeSummary
		wantIDs  []string
	}{
		{
			name:     "empty input",
			eligible: nil,
			wantIDs:  []string{},
		},
		{
			name: "chore starvation preserves older incident and decision plus 4 newest changes",
			eligible: []EpisodeSummary{
				makeEp("r5", 13, CategoryRoutine),
				makeEp("r4", 12, CategoryRoutine),
				makeEp("r3", 11, CategoryRoutine),
				makeEp("r2", 10, CategoryRoutine),
				makeEp("r1", 9, CategoryRoutine),
				makeEp("c4", 8, CategoryChange),
				makeEp("c3", 7, CategoryChange),
				makeEp("c2", 6, CategoryChange),
				makeEp("c1", 5, CategoryChange),
				makeEp("d1", 2, CategoryDecision),
				makeEp("i1", 1, CategoryIncident),
			},
			wantIDs: []string{"c4", "c3", "c2", "c1", "d1", "i1"},
		},
		{
			name: "zero-decision file caps at 6 newest changes and demotes routines",
			eligible: []EpisodeSummary{
				makeEp("r1", 9, CategoryRoutine),
				makeEp("c7", 8, CategoryChange),
				makeEp("c6", 7, CategoryChange),
				makeEp("c5", 6, CategoryChange),
				makeEp("c4", 5, CategoryChange),
				makeEp("c3", 4, CategoryChange),
				makeEp("c2", 3, CategoryChange),
				makeEp("c1", 2, CategoryChange),
			},
			wantIDs: []string{"c7", "c6", "c5", "c4", "c3", "c2"},
		},
		{
			name: "older salient plus newer changes yields 3 reserved salient plus 3 newest changes",
			eligible: []EpisodeSummary{
				makeEp("r2", 12, CategoryRoutine),
				makeEp("r1", 11, CategoryRoutine),
				makeEp("c4", 10, CategoryChange),
				makeEp("c3", 9, CategoryChange),
				makeEp("c2", 8, CategoryChange),
				makeEp("c1", 7, CategoryChange),
				makeEp("d5", 6, CategoryDecision),
				makeEp("i4", 5, CategoryIncident),
				makeEp("d3", 4, CategoryDecision),
				makeEp("i2", 3, CategoryIncident),
				makeEp("d1", 2, CategoryDecision),
			},
			wantIDs: []string{"c4", "c3", "c2", "d5", "i4", "d3"},
		},
		{
			name: "six newest salient episodes all display without being displaced by older changes",
			eligible: []EpisodeSummary{
				makeEp("r2", 12, CategoryRoutine),
				makeEp("r1", 11, CategoryRoutine),
				makeEp("i6", 10, CategoryIncident),
				makeEp("d5", 9, CategoryDecision),
				makeEp("i4", 8, CategoryIncident),
				makeEp("d3", 7, CategoryDecision),
				makeEp("i2", 6, CategoryIncident),
				makeEp("d1", 5, CategoryDecision),
				makeEp("c2", 4, CategoryChange),
				makeEp("c1", 3, CategoryChange),
			},
			wantIDs: []string{"i6", "d5", "i4", "d3", "i2", "d1"},
		},
		{
			name: "routine episodes backfill up to 6 when higher-priority pool is sparse",
			eligible: []EpisodeSummary{
				makeEp("r5", 7, CategoryRoutine),
				makeEp("r4", 6, CategoryRoutine),
				makeEp("r3", 5, CategoryRoutine),
				makeEp("r2", 4, CategoryRoutine),
				makeEp("r1", 3, CategoryRoutine),
				makeEp("c1", 2, CategoryChange),
				makeEp("i1", 1, CategoryIncident),
			},
			wantIDs: []string{"r5", "r4", "r3", "r2", "c1", "i1"},
		},
		{
			name: "interleaved salient and change fill remaining 3 slots purely by recency",
			eligible: []EpisodeSummary{
				makeEp("r1", 9, CategoryRoutine),
				makeEp("c2", 8, CategoryChange),
				makeEp("d5", 7, CategoryDecision),
				makeEp("c1", 6, CategoryChange),
				makeEp("i4", 5, CategoryIncident),
				makeEp("d3", 4, CategoryDecision),
				makeEp("i2", 3, CategoryIncident),
				makeEp("d1", 2, CategoryDecision),
			},
			wantIDs: []string{"c2", "d5", "c1", "i4", "d3", "i2"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := idsOf(selectContextEpisodes(tc.eligible))
			if fmt.Sprint(got) != fmt.Sprint(tc.wantIDs) {
				t.Fatalf("selectContextEpisodes() = %v, want %v", got, tc.wantIDs)
			}
		})
	}
}

func TestContextForPathSalienceSurvivesChoreStarvationWhileHistoryStaysChronological(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	repo := newTestGitRepository(t, "")
	writeRepoFile(t, repo, "payout.go", "package payout\n")
	prevSHA := commitRepo(t, repo, "base", "2026-01-01T00:00:00Z")

	service, err := Open(ctx, Options{Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()

	type spec struct {
		cat  EpisodeCategory
		note string
	}
	specs := []spec{
		{CategoryIncident, "SEV-1: do not parallelize payout dispatch."},
		{CategoryDecision, "Policy: max 10 items per batch."},
		{CategoryChange, "Added idempotency key."},
		{CategoryChange, "Added retry metrics."},
		{CategoryChange, "Added currency check."},
		{CategoryChange, "Added timeout flag."},
		{CategoryRoutine, "Formatted imports."},
		{CategoryRoutine, "Renamed local var."},
		{CategoryRoutine, "Updated doc comment."},
		{CategoryRoutine, "Cleaned lint warning."},
		{CategoryRoutine, "Sorted struct fields."},
	}

	baseTime := time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC)
	ids := make([]EpisodeID, len(specs))
	for i, sp := range specs {
		writeRepoFile(t, repo, "payout.go", fmt.Sprintf("package payout\nconst Step = %d\n", i))
		ts := baseTime.Add(time.Duration(i) * time.Hour)
		nextSHA := commitRepo(t, repo, fmt.Sprintf("commit %d", i), ts.Format(time.RFC3339))
		res, err := service.ObserveTurn(ctx, ObserveTurnRequest{
			ConversationKey: ConversationKey{Harness: HarnessAGY, ExternalID: fmt.Sprintf("conv-%d", i)},
			Worktrees:       []TurnWorktree{{RepositoryRoot: repo, PreviousHead: prevSHA}},
			Slice: &TurnSlice{
				BoundaryCursor: "b1",
				Entries:        sampleEntries(sp.note),
				Files:          []EpisodeFileInput{{RepositoryRoot: repo, Path: "payout.go"}},
				EndedAt:        ts,
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := service.PublishEpisodeSummary(ctx, res.Episode.ID, sp.note, "Detailed brief: "+sp.note, sp.cat); err != nil {
			t.Fatal(err)
		}
		ids[i] = res.Episode.ID
		prevSHA = nextSHA
	}

	setOriginHead(t, repo, "main", prevSHA)
	if _, err := service.ReconcileRepository(ctx, repo, 0); err != nil {
		t.Fatal(err)
	}

	fc, err := service.ContextForPath(ctx, ContextRequest{RepositoryRoot: repo, Path: "payout.go"})
	if err != nil {
		t.Fatal(err)
	}
	// Expect 2 salient (ids[0], ids[1]) + 4 newest changes (ids[5], ids[4], ids[3], ids[2]), sorted newest-first;
	// all 5 routines are hidden (HiddenCount = 5).
	wantCtx := []EpisodeID{ids[5], ids[4], ids[3], ids[2], ids[1], ids[0]}
	if len(fc.Episodes) != len(wantCtx) || fc.HiddenCount != 5 {
		t.Fatalf("ContextForPath len=%d HiddenCount=%d, want 6 and 5 (%#v)", len(fc.Episodes), fc.HiddenCount, fc.Episodes)
	}
	for i, want := range wantCtx {
		if fc.Episodes[i].EpisodeID != want {
			t.Fatalf("fc.Episodes[%d] = %s (%s), want %s", i, fc.Episodes[i].EpisodeID, fc.Episodes[i].Category, want)
		}
	}
	if fc.Episodes[4].Category != CategoryDecision || fc.Episodes[5].Category != CategoryIncident {
		t.Fatalf("salient categories = (%q, %q), want (decision, incident)", fc.Episodes[4].Category, fc.Episodes[5].Category)
	}

	// HistoryEpisodes remains strictly chronological (newest routine first, oldest incident last).
	hist, err := service.HistoryEpisodes(ctx, HistoryRequest{RepositoryRoot: repo, Path: "payout.go"})
	if err != nil {
		t.Fatal(err)
	}
	if hist.TotalCount != len(specs) || hist.Episodes[0].EpisodeID != ids[len(ids)-1] || hist.Episodes[len(ids)-1].EpisodeID != ids[0] {
		t.Fatalf("HistoryEpisodes not strictly chronological: first=%s last=%s", hist.Episodes[0].EpisodeID, hist.Episodes[len(hist.Episodes)-1].EpisodeID)
	}
}
