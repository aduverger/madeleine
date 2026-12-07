package repopath

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestNormalizeRepositoryPath(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	tests := []struct {
		name    string
		input   string
		want    string
		wantErr bool
	}{
		{name: "relative", input: "src/main.go", want: "src/main.go"},
		{name: "nested cleaned", input: "src/generated/../main.go", want: "src/main.go"},
		{name: "absolute", input: filepath.Join(root, "Docs", "Plan.md"), want: "Docs/Plan.md"},
		{name: "case preserving", input: "MiXeD/File.Go", want: "MiXeD/File.Go"},
		{name: "dot-dot prefixed name", input: "..generated/schema.json", want: "..generated/schema.json"},
		{name: "empty", input: "", wantErr: true},
		{name: "root dot", input: ".", wantErr: true},
		{name: "absolute root", input: root, wantErr: true},
		{name: "relative outside", input: "../outside.go", wantErr: true},
		{name: "absolute outside", input: filepath.Join(filepath.Dir(root), "outside.go"), wantErr: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			got, err := Normalize(root, test.input)
			if test.wantErr {
				if !errors.Is(err, ErrOutsideRepository) {
					t.Fatalf("error = %v, want ErrOutsideRepository", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("normalize path: %v", err)
			}
			if got != test.want {
				t.Fatalf("path = %q, want %q", got, test.want)
			}
		})
	}
}

func TestNormalizeRepositoryPathPreservesSymlinkIdentity(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink permissions vary on Windows")
	}
	t.Parallel()

	root := t.TempDir()
	external := t.TempDir()
	if err := os.WriteFile(filepath.Join(external, "secret.txt"), []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(external, filepath.Join(root, "linked")); err != nil {
		t.Fatal(err)
	}

	got, err := Normalize(root, filepath.Join(root, "linked", "secret.txt"))
	if err != nil {
		t.Fatalf("normalize symlink path: %v", err)
	}
	if got != "linked/secret.txt" {
		t.Fatalf("path = %q, want lexical symlink path", got)
	}
}

func TestNormalizeRepositoryPathHandlesSymlinkedAncestor(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink permissions vary on Windows")
	}
	t.Parallel()

	realParent := t.TempDir()
	realRoot := filepath.Join(realParent, "repo")
	if err := os.MkdirAll(filepath.Join(realRoot, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realRoot, "src", "main.go"), []byte("package main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	external := t.TempDir()
	if err := os.Symlink(external, filepath.Join(realRoot, "linked")); err != nil {
		t.Fatal(err)
	}

	symlinkParent := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(realParent, symlinkParent); err != nil {
		t.Fatal(err)
	}

	// Canonical root paired with un-realpathed absolute file path (macOS /var -> /private/var shape).
	got, err := Normalize(realRoot, filepath.Join(symlinkParent, "repo", "src", "main.go"))
	if err != nil || got != "src/main.go" {
		t.Fatalf("Normalize(symlinked ancestor) = (%q, %v), want src/main.go", got, err)
	}

	// Non-existent nested file under symlinked ancestor still normalizes.
	gotNew, err := Normalize(realRoot, filepath.Join(symlinkParent, "repo", "newdir", "new.go"))
	if err != nil || gotNew != "newdir/new.go" {
		t.Fatalf("Normalize(non-existent under symlinked ancestor) = (%q, %v), want newdir/new.go", gotNew, err)
	}

	// In-repo symlink identity is still preserved under a symlinked ancestor.
	gotLinked, err := Normalize(realRoot, filepath.Join(symlinkParent, "repo", "linked", "secret.txt"))
	if err != nil || gotLinked != "linked/secret.txt" {
		t.Fatalf("Normalize(in-repo symlink under symlinked ancestor) = (%q, %v), want linked/secret.txt", gotLinked, err)
	}

	// Sibling path outside repo through the same symlinked ancestor is rejected.
	if _, err := Normalize(realRoot, filepath.Join(symlinkParent, "other", "file.go")); !errors.Is(err, ErrOutsideRepository) {
		t.Fatalf("outside path error = %v, want ErrOutsideRepository", err)
	}
}
