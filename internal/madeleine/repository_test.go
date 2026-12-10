package madeleine

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestRepositoryLinkedWorktreeAndCache(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	mainRoot := t.TempDir()
	git(t, mainRoot, "init")
	if err := os.WriteFile(filepath.Join(mainRoot, "README.md"), []byte("initial\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, mainRoot, "add", "README.md")
	git(t, mainRoot, "-c", "user.name=Madeleine Test", "-c", "user.email=test@example.com", "commit", "-m", "initial")

	linkedRoot := filepath.Join(t.TempDir(), "linked worktree")
	git(t, mainRoot, "worktree", "add", "-b", "linked-test", linkedRoot)

	service, err := Open(ctx, Options{Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()

	mainRepo, err := service.resolveRepository(ctx, mainRoot, "")
	if err != nil {
		t.Fatalf("resolve main worktree: %v", err)
	}
	linkedRepo, err := service.resolveRepository(ctx, "", filepath.Join(linkedRoot, "README.md"))
	if err != nil {
		t.Fatalf("resolve linked worktree: %v", err)
	}
	if mainRepo.id == "" || mainRepo.id != linkedRepo.id {
		t.Fatalf("linked worktree resolved to different repo ID: main=%q linked=%q", mainRepo.id, linkedRepo.id)
	}
	if mainRepo.worktreeRoot == linkedRepo.worktreeRoot {
		t.Fatalf("worktree roots unexpectedly equal: %q", mainRepo.worktreeRoot)
	}

	if _, err := service.resolveRepository(ctx, t.TempDir(), ""); !errors.Is(err, ErrNotGitRepository) {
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
