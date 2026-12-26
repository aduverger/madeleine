package madeleine

import (
	"context"
	"testing"
)

func TestServiceEndToEnd(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	repo := newTestGitRepository(t, "")
	writeRepoFile(t, repo, "tracked.txt", "initial\n")
	baseSHA := commitRepo(t, repo, "initial", "2026-01-01T10:00:00Z")
	setOriginHead(t, repo, "main", baseSHA)

	service, err := Open(ctx, Options{Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()

	writeRepoFile(t, repo, "tracked.txt", "changed\n")
	commitRepo(t, repo, "feat: update tracked file", "2026-01-02T10:00:00Z")

	created, err := service.ObserveTurn(ctx, ObserveTurnRequest{
		ConversationKey: ConversationKey{Harness: HarnessPi, ExternalID: "service-e2e"},
		Worktrees:       []TurnWorktree{{RepositoryRoot: repo, PreviousHead: baseSHA}},
		Slice: &TurnSlice{
			BoundaryCursor: "cursor-1",
			Entries:        sampleEntries("Updated tracked file for retry safety."),
			Files:          []EpisodeFileInput{{RepositoryRoot: repo, Path: "tracked.txt"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !created.Created || created.Episode == nil || created.Episode.SummaryStatus != SummaryStatusPending {
		t.Fatalf("created = %#v", created)
	}

	episode, err := service.PublishEpisodeSummary(
		ctx,
		created.Episode.ID,
		"Updated the tracked file for retry safety.",
		"Added retry safety to tracked.txt after verifying timeout behavior.",
		CategoryChange,
	)
	if err != nil {
		t.Fatal(err)
	}

	fc, err := service.ContextForPath(ctx, ContextRequest{
		RepositoryRoot: repo,
		Path:           "tracked.txt",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(fc.Episodes) != 1 || fc.Episodes[0].EpisodeID != episode.ID || fc.Episodes[0].Scope != ScopeBranch {
		t.Fatalf("fc = %#v, Episode = %#v", fc, episode)
	}

	status, err := service.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if status.Repositories != 1 || status.Conversations != 1 ||
		status.PublishedEpisodes != 1 || status.PendingEpisodes != 0 ||
		status.UnlandedCommits != 1 || status.LandedCommits != 0 {
		t.Fatalf("status = %#v", status)
	}
}
