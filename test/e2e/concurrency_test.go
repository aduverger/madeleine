package e2e

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/aduverger/madeleine/internal/madeleine"
)

func TestConcurrentTier3ReadsEpisodeCreationPublishingAndReconciliation(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	repo := newGitRepository(t)
	service, err := madeleine.Open(ctx, madeleine.Options{Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()

	const agents = 20
	readerPaths := make([]string, agents)
	for i := range agents {
		rel := fmt.Sprintf("reader/%03d.go", i)
		readerPaths[i] = rel
		writeTestFile(t, repo, rel, fmt.Sprintf("package r\nconst V%d = %d\n", i, i))
	}
	landedSHA := commitAll(t, repo, "feat: seed landed reader files")
	runGit(t, repo, "update-ref", "refs/remotes/origin/main", landedSHA)
	runGit(t, repo, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")

	// Seed landed Tier 3 Episodes for concurrent readers, plus pending Episodes for concurrent publishers.
	pendingEpisodeIDs := make([]madeleine.EpisodeID, agents)
	for i := range agents {
		res, err := service.CreateEpisode(ctx, madeleine.CreateEpisodeRequest{
			ConversationKey: madeleine.ConversationKey{
				Harness:    madeleine.HarnessPi,
				ExternalID: fmt.Sprintf("reader-%03d", i),
			},
			BoundaryCursor: "c1",
			Entries:        sampleEntries(readerPaths[i]),
			Files:          []madeleine.EpisodeFileInput{{RepositoryRoot: repo, Path: readerPaths[i]}},
			Commits:        []madeleine.EpisodeCommitInput{{RepositoryRoot: repo, SHA: landedSHA}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := service.PublishEpisodeSummary(ctx, madeleine.PublishEpisodeRequest{
			EpisodeID: res.Episode.ID,
			L1:        fmt.Sprintf("Seeded reader file %d", i),
			L2:        "Landed before concurrent reads",
		}); err != nil {
			t.Fatal(err)
		}

		pubPath := fmt.Sprintf("publisher/%03d.go", i)
		pubRes, err := service.CreateEpisode(ctx, madeleine.CreateEpisodeRequest{
			ConversationKey: madeleine.ConversationKey{
				Harness:    madeleine.HarnessAGY,
				ExternalID: fmt.Sprintf("publisher-%03d", i),
			},
			BoundaryCursor: "p1",
			Entries:        sampleEntries(pubPath),
			Files:          []madeleine.EpisodeFileInput{{RepositoryRoot: repo, Path: pubPath}},
		})
		if err != nil {
			t.Fatal(err)
		}
		pendingEpisodeIDs[i] = pubRes.Episode.ID
	}

	// Land all seeded reader commits so Tier 3 reads run purely against SQLite.
	rec, err := service.ReconcileRepository(ctx, madeleine.ReconcileRepositoryRequest{
		RepositoryRoot: repo,
		BatchLimit:     agents,
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec.Landed != agents {
		t.Fatalf("seeded landed = %d, want %d", rec.Landed, agents)
	}

	start := make(chan struct{})
	operationErrors := make(chan error, agents*3+2)
	var workers sync.WaitGroup

	// Concurrent readers (Tier 3), writers (CreateEpisode), publishers (PublishEpisodeSummary),
	// and reconcilers (ReconcileRepository).
	for i := range agents {
		workers.Add(3)
		go func() {
			defer workers.Done()
			<-start
			for range 20 {
				contexts, err := service.ContextForPaths(ctx, madeleine.ContextRequest{
					RepositoryRoot: repo,
					Paths:          []string{readerPaths[i]},
				})
				if err != nil {
					operationErrors <- err
					return
				}
				if len(contexts) != 1 || len(contexts[0].Episodes) != 1 || contexts[0].Episodes[0].Scope != madeleine.ScopeLanded {
					operationErrors <- fmt.Errorf("reader %d got incomplete Tier 3 context: %#v", i, contexts)
					return
				}
			}
		}()
		go func() {
			defer workers.Done()
			<-start
			path := fmt.Sprintf("writer/%03d.go", i)
			res, err := service.CreateEpisode(ctx, madeleine.CreateEpisodeRequest{
				ConversationKey: madeleine.ConversationKey{
					Harness:    madeleine.HarnessPi,
					ExternalID: fmt.Sprintf("writer-%03d", i),
				},
				BoundaryCursor: "w1",
				Entries:        sampleEntries(path),
				Files:          []madeleine.EpisodeFileInput{{RepositoryRoot: repo, Path: path}},
				Commits:        []madeleine.EpisodeCommitInput{{RepositoryRoot: repo, SHA: landedSHA}},
			})
			if err != nil {
				operationErrors <- err
				return
			}
			if !res.Created {
				operationErrors <- fmt.Errorf("writer %d did not create episode", i)
			}
		}()
		go func() {
			defer workers.Done()
			<-start
			if _, err := service.PublishEpisodeSummary(ctx, madeleine.PublishEpisodeRequest{
				EpisodeID: pendingEpisodeIDs[i],
				L1:        fmt.Sprintf("Published agent %d", i),
				L2:        "Concurrent publication test",
			}); err != nil {
				operationErrors <- err
			}
		}()
	}

	workers.Add(2)
	for range 2 {
		go func() {
			defer workers.Done()
			<-start
			if _, err := service.ReconcileRepository(ctx, madeleine.ReconcileRepositoryRequest{
				RepositoryRoot: repo,
				BatchLimit:     25,
			}); err != nil {
				operationErrors <- err
			}
		}()
	}

	close(start)
	workers.Wait()
	close(operationErrors)
	for err := range operationErrors {
		t.Errorf("concurrent operation: %v", err)
	}
}

func sampleEntries(path string) []madeleine.TranscriptEntry {
	return []madeleine.TranscriptEntry{
		{Kind: madeleine.TranscriptEntryUser, Text: "Update " + path},
		{Kind: madeleine.TranscriptEntryAssistant, Text: "Applied deterministic update for " + path},
		{Kind: madeleine.TranscriptEntryMutation, Operation: "write", Path: path, Status: "success"},
	}
}

func newGitRepository(t testing.TB) string {
	t.Helper()
	repository := t.TempDir()
	runGit(t, repository, "init", "-b", "main")
	runGit(t, repository, "config", "user.email", "test@example.com")
	runGit(t, repository, "config", "user.name", "Test User")
	output := runGit(t, repository, "rev-parse", "--show-toplevel")
	return filepath.Clean(strings.TrimSpace(output))
}

func writeTestFile(t testing.TB, repo, relPath, contents string) {
	t.Helper()
	full := filepath.Join(repo, filepath.FromSlash(relPath))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}

func commitAll(t testing.TB, repo, message string) string {
	t.Helper()
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "-m", message)
	return strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD"))
}

func runGit(t testing.TB, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}
