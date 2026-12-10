package gitcmd

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestGitOperationsAndPatchID(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	repo := initGitRepo(t)

	writeFile(t, repo, "base.txt", "base\n")
	baseSHA := commitAll(t, repo, "base commit", "2026-01-01T10:00:00Z")

	head, err := HeadSHA(ctx, repo)
	if err != nil || head != baseSHA {
		t.Fatalf("HeadSHA = %q, %v; want %q", head, err, baseSHA)
	}

	branch, err := CurrentBranch(ctx, repo)
	if err != nil || branch != "main" {
		t.Fatalf("CurrentBranch = %q, %v; want main", branch, err)
	}

	basePaths, err := ChangedPaths(ctx, repo, baseSHA)
	if err != nil || !slices.Equal(basePaths, []string{"base.txt"}) {
		t.Fatalf("ChangedPaths(root commit) = %#v, %v", basePaths, err)
	}

	// Create feature branch with a commit touching a file with spaces.
	runGit(t, repo, "checkout", "-b", "feat/demo")
	writeFile(t, repo, "dir with space/feature.go", "package demo\nfunc A() int { return 1 }\n")
	featSHA := commitAll(t, repo, "feat: add A", "2026-01-02T12:00:00+02:00")

	origPatchID, err := PatchID(ctx, repo, featSHA)
	if err != nil || origPatchID == "" {
		t.Fatalf("PatchID = %q, %v", origPatchID, err)
	}

	paths, err := ChangedPaths(ctx, repo, featSHA)
	if err != nil {
		t.Fatalf("ChangedPaths: %v", err)
	}
	if !slices.Equal(paths, []string{"dir with space/feature.go"}) {
		t.Fatalf("ChangedPaths = %#v", paths)
	}

	meta, err := CommitMetadata(ctx, repo, featSHA)
	if err != nil {
		t.Fatalf("CommitMetadata: %v", err)
	}
	if meta.SHA != featSHA || meta.Subject != "feat: add A" || meta.AuthorEmail != "dev@example.com" {
		t.Fatalf("CommitMetadata = %#v", meta)
	}

	// Advance main and rebase feat/demo onto main.
	runGit(t, repo, "checkout", "main")
	writeFile(t, repo, "other.txt", "main advance\n")
	mainSHA := commitAll(t, repo, "main: unrelated", "2026-01-03T10:00:00Z")

	runGit(t, repo, "checkout", "feat/demo")
	runGit(t, repo, "rebase", "main")
	rebasedSHA, err := HeadSHA(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	if rebasedSHA == featSHA {
		t.Fatal("rebase did not produce a new commit SHA")
	}

	rebasedPatchID, err := PatchID(ctx, repo, rebasedSHA)
	if err != nil {
		t.Fatal(err)
	}
	if rebasedPatchID != origPatchID {
		t.Fatalf("rebased patch ID = %q, want %q", rebasedPatchID, origPatchID)
	}

	between, err := CommitsBetween(ctx, repo, mainSHA, rebasedSHA, 50)
	if err != nil {
		t.Fatalf("CommitsBetween: %v", err)
	}
	if len(between) != 1 || between[0].SHA != rebasedSHA {
		t.Fatalf("CommitsBetween = %#v", between)
	}

	isAnc, err := IsAncestor(ctx, repo, mainSHA, rebasedSHA)
	if err != nil || !isAnc {
		t.Fatalf("IsAncestor(main, rebased) = %v, %v; want true", isAnc, err)
	}
	isAnc, err = IsAncestor(ctx, repo, featSHA, rebasedSHA)
	if err != nil || isAnc {
		t.Fatalf("IsAncestor(old feat, rebased) = %v, %v; want false", isAnc, err)
	}
	isAnc, err = IsAncestor(ctx, repo, "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef", rebasedSHA)
	if err != nil || isAnc {
		t.Fatalf("IsAncestor(missing, rebased) = %v, %v; want false, nil", isAnc, err)
	}

	// Detached HEAD returns empty branch name cleanly.
	runGit(t, repo, "checkout", "--detach", rebasedSHA)
	detached, err := CurrentBranch(ctx, repo)
	if err != nil || detached != "" {
		t.Fatalf("CurrentBranch detached = %q, %v; want empty", detached, err)
	}
}

func TestOriginGitHubRepo(t *testing.T) {
	t.Parallel()

	tests := []struct {
		origin    string
		wantOwner string
		wantRepo  string
		wantOK    bool
	}{
		{origin: "https://github.com/aduverger/madeleine.git", wantOwner: "aduverger", wantRepo: "madeleine", wantOK: true},
		{origin: "git@github.com:aduverger/madeleine.git", wantOwner: "aduverger", wantRepo: "madeleine", wantOK: true},
		{origin: "ssh://git@GitHub.COM/Owner/Repo", wantOwner: "Owner", wantRepo: "Repo", wantOK: true},
		{origin: "ssh://git@github.com:22/Owner/Repo.git", wantOwner: "Owner", wantRepo: "Repo", wantOK: true},
		{origin: "github.com:22/Owner/Repo", wantOwner: "Owner", wantRepo: "Repo", wantOK: true},
		{origin: "github.com:123/Repo", wantOwner: "123", wantRepo: "Repo", wantOK: true},
		{origin: "github.com/aduverger/madeleine", wantOwner: "aduverger", wantRepo: "madeleine", wantOK: true},
		{origin: "https://gitlab.com/owner/repo.git", wantOK: false},
		{origin: "git@github.enterprise.local:owner/repo.git", wantOK: false},
		{origin: "github.com/owner/nested/repo", wantOK: false},
		{origin: "../local/repo.git", wantOK: false},
		{origin: "", wantOK: false},
	}
	for _, test := range tests {
		owner, repo, ok := OriginGitHubRepo(test.origin)
		if ok != test.wantOK || owner != test.wantOwner || repo != test.wantRepo {
			t.Errorf("OriginGitHubRepo(%q) = (%q, %q, %v), want (%q, %q, %v)",
				test.origin, owner, repo, ok, test.wantOwner, test.wantRepo, test.wantOK)
		}
	}
}

func TestSameTimestamp(t *testing.T) {
	t.Parallel()

	if !SameTimestamp("2026-01-02T12:00:00+02:00", "2026-01-02T10:00:00Z") {
		t.Fatal("SameTimestamp should match equivalent instants across timezones")
	}
	if SameTimestamp("2026-01-02T12:00:00Z", "2026-01-02T10:00:00Z") {
		t.Fatal("SameTimestamp matched different instants")
	}
}

func TestGitHubHelpersWithFakeGH(t *testing.T) {
	fakeBin := t.TempDir()
	fakeGH := filepath.Join(fakeBin, "gh")
	script := `#!/bin/sh
endpoint=""
for arg in "$@"; do
  endpoint="$arg"
done
case "$endpoint" in
  "repos/acme/app/commits/abc123/pulls")
    printf '[{"number":42,"state":"closed","merged_at":"2026-01-05T10:00:00Z","merge_commit_sha":"squash999","base":{"ref":"main"}}]'
    ;;
  "repos/acme/app/pulls?state=closed&head=acme%3Afeat%2Fretry&per_page=5")
    printf '[{"number":77,"state":"closed","merged_at":"2026-01-06T12:00:00Z","merge_commit_sha":"squash777","base":{"ref":"main"}}]'
    ;;
  "repos/acme/app/pulls/77/commits?per_page=100")
    printf '[{"sha":"rebased999","commit":{"message":"feat: retry logic\\n\\ndetails","author":{"email":"DEV@Example.com","date":"2026-01-05T10:00:00Z"}}}]'
    ;;
  *)
    printf '[]'
    ;;
esac
`
	if err := os.WriteFile(fakeGH, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))

	ctx := context.Background()
	pr, found, err := FindMergedPRForCommit(ctx, t.TempDir(), "acme", "app", "abc123", "main")
	if err != nil || !found || pr.MergeCommitSHA != "squash999" || pr.Number != 42 {
		t.Fatalf("FindMergedPRForCommit = (%#v, %v, %v)", pr, found, err)
	}

	pr2, found2, err := FindMergedPRForBranchCommit(
		ctx, t.TempDir(), "acme", "app", "feat/retry", "main",
		"dev@example.com", "2026-01-05T12:00:00+02:00", "feat: retry logic",
	)
	if err != nil || !found2 || pr2.MergeCommitSHA != "squash777" || pr2.Number != 77 {
		t.Fatalf("FindMergedPRForBranchCommit = (%#v, %v, %v)", pr2, found2, err)
	}

	_, foundWrong, err := FindMergedPRForBranchCommit(
		ctx, t.TempDir(), "acme", "app", "feat/retry", "main",
		"dev@example.com", "2026-01-05T12:00:00+02:00", "different subject",
	)
	if err != nil || foundWrong {
		t.Fatalf("mismatched subject should not match: (%v, %v)", foundWrong, err)
	}
}

func initGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	runGit(t, dir, "init", "-b", "main")
	runGit(t, dir, "config", "user.email", "dev@example.com")
	runGit(t, dir, "config", "user.name", "Dev User")
	return dir
}

func writeFile(t *testing.T, repo, relPath, contents string) {
	t.Helper()
	full := filepath.Join(repo, filepath.FromSlash(relPath))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}

func commitAll(t *testing.T, repo, message, authorDate string) string {
	t.Helper()
	runGit(t, repo, "add", "-A")
	cmd := exec.Command("git", "commit", "-m", message)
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
	out := runGit(t, repo, "rev-parse", "HEAD")
	return strings.TrimSpace(out)
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL="+os.DevNull,
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}
