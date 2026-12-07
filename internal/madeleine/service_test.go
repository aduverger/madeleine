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

	repository, err := service.ResolveRepository(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}

	writeRepoFile(t, repo, "tracked.txt", "changed\n")
	commitSHA := commitRepo(t, repo, "feat: update tracked file", "2026-01-02T10:00:00Z")

	created, err := service.CreateEpisode(ctx, CreateEpisodeRequest{
		ConversationKey: ConversationKey{Harness: HarnessPi, ExternalID: "service-e2e"},
		BoundaryCursor:  "cursor-1",
		Entries:         sampleEntries("Updated tracked file for retry safety."),
		Files:           []EpisodeFileInput{{RepositoryRoot: repo, Path: "tracked.txt", BaseSHA: baseSHA}},
		Commits:         []EpisodeCommitInput{{RepositoryRoot: repo, SHA: commitSHA}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !created.Created || created.Episode.SummaryStatus != SummaryStatusPending {
		t.Fatalf("created = %#v", created)
	}

	episode, err := service.PublishEpisodeSummary(ctx, PublishEpisodeRequest{
		EpisodeID: created.Episode.ID,
		L1:        "Updated the tracked file for retry safety.",
		L2:        "Added retry safety to tracked.txt after verifying timeout behavior.",
	})
	if err != nil {
		t.Fatal(err)
	}

	contexts, err := service.ContextForPaths(ctx, ContextRequest{
		RepositoryRoot: repo,
		Paths:          []string{"tracked.txt"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if repository.ID == "" || len(contexts) != 1 || len(contexts[0].Episodes) != 1 ||
		contexts[0].Episodes[0].EpisodeID != episode.ID || contexts[0].Episodes[0].Scope != ScopeBranch {
		t.Fatalf("repository = %#v, contexts = %#v, Episode = %#v", repository, contexts, episode)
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
