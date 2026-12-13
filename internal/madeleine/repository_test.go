package madeleine

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestLinkedWorktreeSharesRepositoryHistory(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	mainRoot := newTestGitRepository(t, "")
	writeRepoFile(t, mainRoot, "README.md", "initial\n")
	baseSHA := commitRepo(t, mainRoot, "initial", "2026-01-01T00:00:00Z")

	writeRepoFile(t, mainRoot, "README.md", "updated\n")
	commitSHA := commitRepo(t, mainRoot, "feat: update readme", "2026-01-02T00:00:00Z")
	setOriginHead(t, mainRoot, "main", commitSHA)

	linkedRoot := filepath.Join(t.TempDir(), "linked worktree")
	git(t, mainRoot, "worktree", "add", "-b", "linked-test", linkedRoot)

	service, err := Open(ctx, Options{Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()

	created, err := service.ObserveTurn(ctx, ObserveTurnRequest{
		ConversationKey: ConversationKey{Harness: HarnessPi, ExternalID: "conv-wt"},
		Worktrees:       []TurnWorktree{{RepositoryRoot: mainRoot, PreviousHead: baseSHA}},
		Slice: &TurnSlice{
			BoundaryCursor: "b1",
			Entries:        sampleEntries("Updated README in main worktree."),
			Files:          []EpisodeFileInput{{RepositoryRoot: mainRoot, Path: "README.md"}},
		},
	})
	if err != nil || !created.Created {
		t.Fatalf("ObserveTurn = (%#v, %v)", created, err)
	}

	// Reading README.md from the linked worktree (without passing RepositoryRoot) sees the same repository history.
	fc, err := service.ContextForPath(ctx, ContextRequest{
		Path: filepath.Join(linkedRoot, "README.md"),
	})
	if err != nil {
		t.Fatalf("ContextForPath from linked worktree: %v", err)
	}
	if len(fc.Episodes) != 1 || fc.Episodes[0].EpisodeID != created.Episode.ID {
		t.Fatalf("linked worktree context = %#v, want episode %s", fc, created.Episode.ID)
	}

	outsideFile := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outsideFile, []byte("plain\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := service.ContextForPath(ctx, ContextRequest{
		Path: outsideFile,
	}); !errors.Is(err, ErrNotGitRepository) {
		t.Fatalf("outside git error = %v, want ErrNotGitRepository", err)
	}
}

func git(t *testing.T, directory string, args ...string) {
	t.Helper()
	command := exec.CommandContext(context.Background(), "git", args...)
	command.Dir = directory
	command.Env = append(os.Environ(),
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_AUTHOR_DATE=2026-01-01T00:00:00Z",
		"GIT_COMMITTER_DATE=2026-01-01T00:00:00Z",
	)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, output)
	}
}
