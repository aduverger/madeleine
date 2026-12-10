package gitcmd

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNormalizeOrigin(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		origin  string
		want    string
		wantErr error
	}{
		{name: "HTTPS", origin: "https://github.com/aduverger/madeleine.git", want: "github.com/aduverger/madeleine"},
		{name: "SSH URL", origin: "ssh://git@github.com/aduverger/madeleine.git", want: "github.com/aduverger/madeleine"},
		{name: "SCP", origin: "git@github.com:aduverger/madeleine.git", want: "github.com/aduverger/madeleine"},
		{name: "mixed host case", origin: "HTTPS://GitHub.COM/Owner/Repo.git", want: "github.com/Owner/Repo"},
		{name: "trailing slash", origin: "https://github.com/Owner/Repo/", want: "github.com/Owner/Repo"},
		{name: "no git suffix", origin: "git@github.com:Owner/Repo", want: "github.com/Owner/Repo"},
		{name: "credentials removed", origin: "https://user:secret@GitHub.com/Owner/Repo.git", want: "github.com/Owner/Repo"},
		{name: "port preserved", origin: "ssh://git@Git.Example.com:2222/Owner/Repo.git", want: "git.example.com:2222/Owner/Repo"},
		{name: "local path unsupported", origin: "../another/repo.git", wantErr: errUnsupportedOrigin},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			got, err := normalizeOrigin(test.origin)
			if test.wantErr != nil {
				if !errors.Is(err, test.wantErr) {
					t.Fatalf("error = %v, want %v", err, test.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("normalize origin: %v", err)
			}
			if got != test.want {
				t.Fatalf("origin = %q, want %q", got, test.want)
			}
		})
	}
}

func TestGitVersion(t *testing.T) {
	t.Parallel()

	version, err := GitVersion(context.Background())
	if err != nil {
		t.Fatalf("GitVersion: %v", err)
	}
	if !strings.Contains(strings.ToLower(version), "git version") {
		t.Fatalf("GitVersion = %q, want git version string", version)
	}
}

func TestFindWorktreeRootAndDiscoverRepository(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	repo := initGitRepo(t)
	nested := filepath.Join(repo, "sub", "dir")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	nestedFile := filepath.Join(nested, "file.go")
	if err := os.WriteFile(nestedFile, []byte("package sub\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	resolvedRepo, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	resolvedRepo = filepath.Clean(resolvedRepo)

	if got := FindWorktreeRoot(nestedFile); got != resolvedRepo {
		t.Fatalf("FindWorktreeRoot(file) = %q, want %q", got, resolvedRepo)
	}
	if got := FindWorktreeRoot(filepath.Join(nested, "uncreated.go")); got != resolvedRepo {
		t.Fatalf("FindWorktreeRoot(missing file) = %q, want %q", got, resolvedRepo)
	}
	if got := FindWorktreeRoot(t.TempDir()); got != "" {
		t.Fatalf("FindWorktreeRoot(outside) = %q, want empty", got)
	}

	runGit(t, repo, "remote", "add", "origin", "git@GitHub.COM:Owner/Repo.git")
	identity, err := DiscoverRepository(ctx, nestedFile)
	if err != nil {
		t.Fatalf("DiscoverRepository: %v", err)
	}
	if identity.WorktreeRoot != resolvedRepo || identity.Origin != "github.com/Owner/Repo" {
		t.Fatalf("identity = %#v", identity)
	}

	if _, err := DiscoverRepository(ctx, t.TempDir()); !errors.Is(err, ErrNotGitRepository) {
		t.Fatalf("DiscoverRepository(outside) err = %v, want ErrNotGitRepository", err)
	}
}
