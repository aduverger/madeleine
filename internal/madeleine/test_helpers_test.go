package madeleine

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func newTestGitRepository(t *testing.T, origin string) string {
	t.Helper()
	root := t.TempDir()
	git(t, root, "init", "-b", "main")
	git(t, root, "config", "user.email", "dev@example.com")
	git(t, root, "config", "user.name", "Dev User")
	if origin != "" {
		git(t, root, "remote", "add", "origin", origin)
	}
	return root
}

func writeRepoFile(t *testing.T, repo, relPath, contents string) string {
	t.Helper()
	full := filepath.Join(repo, filepath.FromSlash(relPath))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	return full
}

func commitRepo(t *testing.T, repo, message, authorDate string) string {
	t.Helper()
	git(t, repo, "add", "-A")
	cmd := exec.CommandContext(context.Background(), "git", "commit", "-m", message)
	cmd.Dir = repo
	cmd.Env = append(os.Environ(),
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_AUTHOR_DATE="+authorDate,
		"GIT_COMMITTER_DATE="+authorDate,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git commit: %v\n%s", err, out)
	}
	return gitOutput(t, repo, "rev-parse", "HEAD")
}

func gitOutput(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(context.Background(), "git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL="+os.DevNull,
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func setOriginHead(t *testing.T, repo, branch, targetSHA string) {
	t.Helper()
	git(t, repo, "update-ref", "refs/remotes/origin/"+branch, targetSHA)
	git(t, repo, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/"+branch)
}

func sampleEntries(text string) []TranscriptEntryInput {
	return []TranscriptEntryInput{
		{Kind: TranscriptEntryUser, Text: "Please update the handler."},
		{Kind: TranscriptEntryAssistant, Text: text},
		{Kind: TranscriptEntryMutation, Operation: "edit", Path: "handler.go", Status: "success"},
	}
}
