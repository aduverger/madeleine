package madeleine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestRebasePatchIDAndGitHubSquashMerge(t *testing.T) {
	ctx := context.Background()
	repo := newTestGitRepository(t, "https://github.com/acme/rebase-clean.git")
	writeRepoFile(t, repo, "main.go", "package main\n")
	writeRepoFile(t, repo, "feat.go", "package main\n")
	baseSHA := commitRepo(t, repo, "base", "2026-01-01T10:00:00Z")
	setOriginHead(t, repo, "main", baseSHA)

	// Feature branch edit + commit.
	git(t, repo, "checkout", "-b", "feat/clean-rebase")
	writeRepoFile(t, repo, "feat.go", "package main\nfunc Feature() int { return 1 }\n")
	origSHA := commitRepo(t, repo, "feat: add feature", "2026-01-02T10:00:00Z")

	service, err := Open(ctx, Options{Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()

	conv := ConversationKey{Harness: HarnessPi, ExternalID: "conv-rebase"}
	created, err := service.ObserveTurn(ctx, ObserveTurnRequest{
		ConversationKey: conv,
		Worktrees:       []TurnWorktree{{RepositoryRoot: repo, PreviousHead: baseSHA}},
		Slice: &TurnSlice{
			BoundaryCursor: "c1",
			Entries:        sampleEntries("Implemented Feature() with deterministic return."),
			Files:          []EpisodeFileInput{{RepositoryRoot: repo, Path: "feat.go"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Advance origin/main with unrelated commit and rebase cleanly onto origin/main.
	git(t, repo, "checkout", "main")
	writeRepoFile(t, repo, "main.go", "package main\n// main updated\n")
	newMainSHA := commitRepo(t, repo, "chore: update main", "2026-01-03T10:00:00Z")
	setOriginHead(t, repo, "main", newMainSHA)

	git(t, repo, "checkout", "feat/clean-rebase")
	git(t, repo, "rebase", "origin/main")
	rebasedSHA := gitOutput(t, repo, "rev-parse", "HEAD")
	if rebasedSHA == origSHA {
		t.Fatal("rebase did not change commit SHA")
	}

	syncRes, err := service.ObserveTurn(ctx, ObserveTurnRequest{
		ConversationKey: conv,
		Worktrees:       []TurnWorktree{{RepositoryRoot: repo, PreviousHead: origSHA}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if syncRes.RebasedCommits != 1 || syncRes.Created {
		t.Fatalf("ObserveTurn rebase = %#v, want RebasedCommits=1 Created=false", syncRes)
	}

	// Verify no duplicate Episode was created and Tier 2 visibility is preserved!
	status, err := service.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if status.PendingEpisodes != 1 || status.PublishedEpisodes != 0 {
		t.Fatalf("status after rebase = %#v, want 1 episode total", status)
	}
	ctxBranch, err := service.ContextForPath(ctx, ContextRequest{RepositoryRoot: repo, Path: "feat.go"})
	if err != nil {
		t.Fatal(err)
	}
	if len(ctxBranch.Episodes) != 1 || ctxBranch.Episodes[0].EpisodeID != created.Episode.ID || ctxBranch.Episodes[0].Scope != ScopeBranch {
		t.Fatalf("Tier 2 after rebase = %#v", ctxBranch)
	}

	// Simulate GitHub squash-and-merge onto origin/main.
	git(t, repo, "checkout", "main")
	writeRepoFile(t, repo, "feat.go", "package main\nfunc Feature() int { return 1 }\n")
	squashSHA := commitRepo(t, repo, "feat: add feature (#10)", "2026-01-04T10:00:00Z")
	setOriginHead(t, repo, "main", squashSHA)

	installFakeGH(t, fmt.Sprintf(`#!/bin/sh
endpoint=""
for arg in "$@"; do endpoint="$arg"; done
case "$endpoint" in
  "repos/acme/rebase-clean/commits/%s/pulls")
    printf '[{"number":10,"state":"closed","merged_at":"2026-01-04T10:00:00Z","merge_commit_sha":"%s","base":{"ref":"main"}}]'
    ;;
  *)
    printf '[]'
    ;;
esac
`, rebasedSHA, squashSHA))

	rec, err := service.ReconcileRepository(ctx, repo, 0)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Landed != 1 {
		t.Fatalf("ReconcileRepository = %#v, want Landed=1", rec)
	}

	ctxMain, err := service.ContextForPath(ctx, ContextRequest{RepositoryRoot: repo, Path: "feat.go"})
	if err != nil {
		t.Fatal(err)
	}
	if len(ctxMain.Episodes) != 1 || ctxMain.Episodes[0].Scope != ScopeLanded {
		t.Fatalf("Tier 3 after squash merge = %#v", ctxMain)
	}
}

func TestConflictResolvedRebaseAndAmendWithNewEdits(t *testing.T) {
	ctx := context.Background()
	repo := newTestGitRepository(t, "https://github.com/acme/rebase-conflict.git")
	writeRepoFile(t, repo, "shared.txt", "line1\nline2\n")
	baseSHA := commitRepo(t, repo, "base", "2026-01-01T10:00:00Z")
	setOriginHead(t, repo, "main", baseSHA)

	git(t, repo, "checkout", "-b", "feat/conflict")
	writeRepoFile(t, repo, "shared.txt", "line1-feat\nline2\n")
	origSHA := commitRepo(t, repo, "feat: update shared line", "2026-01-02T10:00:00Z")

	service, err := Open(ctx, Options{Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()

	conv := ConversationKey{Harness: HarnessPi, ExternalID: "conv-conflict"}
	ep1, err := service.ObserveTurn(ctx, ObserveTurnRequest{
		ConversationKey: conv,
		Worktrees:       []TurnWorktree{{RepositoryRoot: repo, PreviousHead: baseSHA}},
		Slice: &TurnSlice{
			BoundaryCursor: "ep-1",
			Entries:        sampleEntries("Changed line1 on feature branch."),
			Files:          []EpisodeFileInput{{RepositoryRoot: repo, Path: "shared.txt"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Conflicting edit on main.
	git(t, repo, "checkout", "main")
	writeRepoFile(t, repo, "shared.txt", "line1-main\nline2\n")
	mainSHA := commitRepo(t, repo, "main: update shared line", "2026-01-03T10:00:00Z")
	setOriginHead(t, repo, "main", mainSHA)

	// Rebase with conflict resolution (changes patch-id, preserves author_email + author_date + subject).
	git(t, repo, "checkout", "feat/conflict")
	git(t, repo, "reset", "--hard", "origin/main")
	writeRepoFile(t, repo, "shared.txt", "line1-main+feat\nline2\n")
	resolvedSHA := commitRepo(t, repo, "feat: update shared line", "2026-01-02T10:00:00Z")

	syncRes, err := service.ObserveTurn(ctx, ObserveTurnRequest{
		ConversationKey: conv,
		Worktrees:       []TurnWorktree{{RepositoryRoot: repo, PreviousHead: origSHA}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if syncRes.RebasedCommits != 1 {
		t.Fatalf("ObserveTurn conflict-resolved = %#v, want RebasedCommits=1", syncRes)
	}

	// In-session git commit --amend adding extra.txt: must link BOTH ep1 and ep2 to amendedSHA!
	writeRepoFile(t, repo, "extra.txt", "added during amend\n")
	git(t, repo, "add", "extra.txt")
	git(t, repo, "commit", "--amend", "--no-edit")
	amendedSHA := gitOutput(t, repo, "rev-parse", "HEAD")
	if amendedSHA == resolvedSHA {
		t.Fatal("amend did not change SHA")
	}

	ep2, err := service.ObserveTurn(ctx, ObserveTurnRequest{
		ConversationKey: conv,
		Worktrees:       []TurnWorktree{{RepositoryRoot: repo, PreviousHead: resolvedSHA}},
		Slice: &TurnSlice{
			BoundaryCursor: "ep-2",
			Entries:        sampleEntries("Added extra.txt in amended commit."),
			Files:          []EpisodeFileInput{{RepositoryRoot: repo, Path: "extra.txt"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if ep2.RebasedCommits != 1 {
		t.Fatalf("RebasedCommits on amend = %d, want 1", ep2.RebasedCommits)
	}

	// Both ep1 (shared.txt) and ep2 (extra.txt) should now point to amendedSHA and be visible on branch.
	d1, err := service.GetEpisode(ctx, ep1.Episode.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(d1.Commits) != 1 || d1.Commits[0].CurrentSHA != amendedSHA {
		t.Fatalf("ep1 commit = %#v, want CurrentSHA=%s", d1.Commits, amendedSHA)
	}

	ctxShared, err := service.ContextForPath(ctx, ContextRequest{RepositoryRoot: repo, Path: "shared.txt"})
	if err != nil {
		t.Fatal(err)
	}
	ctxExtra, err := service.ContextForPath(ctx, ContextRequest{RepositoryRoot: repo, Path: "extra.txt"})
	if err != nil {
		t.Fatal(err)
	}
	if len(ctxShared.Episodes) != 1 || ctxShared.Episodes[0].EpisodeID != ep1.Episode.ID ||
		len(ctxExtra.Episodes) != 1 || ctxExtra.Episodes[0].EpisodeID != ep2.Episode.ID {
		t.Fatalf("ctxShared = %#v, ctxExtra = %#v", ctxShared, ctxExtra)
	}

	// Direct fast-forward landing on origin/main lands both episodes.
	setOriginHead(t, repo, "main", amendedSHA)
	rec, err := service.ReconcileRepository(ctx, repo, 0)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Landed != 2 {
		t.Fatalf("rec = %#v, want Landed=2", rec)
	}
}

func TestExternalRebaseBranchFallbackReusedBranchAndRevertedFile(t *testing.T) {
	ctx := context.Background()
	repo := newTestGitRepository(t, "https://github.com/acme/ext-rebase.git")
	writeRepoFile(t, repo, "kept.go", "package main\n")
	writeRepoFile(t, repo, "reverted.go", "package main\n")
	baseSHA := commitRepo(t, repo, "base", "2026-01-01T10:00:00Z")
	setOriginHead(t, repo, "main", baseSHA)

	// Episode on feat/work edits kept.go and reverted.go; never runs rebase sync after external rebase.
	git(t, repo, "checkout", "-b", "feat/work")
	writeRepoFile(t, repo, "kept.go", "package main\nfunc Kept() {}\n")
	writeRepoFile(t, repo, "reverted.go", "package main\nfunc Temp() {}\n")
	origSHA := commitRepo(t, repo, "feat: initial work", "2026-01-02T10:00:00Z")

	service, err := Open(ctx, Options{Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()

	epKept, err := service.ObserveTurn(ctx, ObserveTurnRequest{
		ConversationKey: ConversationKey{Harness: HarnessAGY, ExternalID: "conv-ext"},
		Worktrees:       []TurnWorktree{{RepositoryRoot: repo, PreviousHead: baseSHA}},
		Slice: &TurnSlice{
			BoundaryCursor: "ep-kept",
			Entries:        sampleEntries("Edited kept.go and reverted.go."),
			Files: []EpisodeFileInput{
				{RepositoryRoot: repo, Path: "kept.go"},
				{RepositoryRoot: repo, Path: "reverted.go"},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Second Episode on a reused branch name with DIFFERENT author/subject that must NOT false-positive.
	git(t, repo, "checkout", "-b", "feat/reused", baseSHA)
	writeRepoFile(t, repo, "other.go", "package main\nfunc Other() {}\n")
	commitRepo(t, repo, "feat: unrelated old work", "2026-01-02T11:00:00Z")
	epReused, err := service.ObserveTurn(ctx, ObserveTurnRequest{
		ConversationKey: ConversationKey{Harness: HarnessAGY, ExternalID: "conv-reused"},
		Worktrees:       []TurnWorktree{{RepositoryRoot: repo, PreviousHead: baseSHA}},
		Slice: &TurnSlice{
			BoundaryCursor: "ep-reused",
			Entries:        sampleEntries("Edited other.go on reused branch."),
			Files:          []EpisodeFileInput{{RepositoryRoot: repo, Path: "other.go"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Simulate squash merge on origin/main that ONLY changed kept.go (reverted.go was reverted before merge!).
	git(t, repo, "checkout", "main")
	writeRepoFile(t, repo, "kept.go", "package main\nfunc Kept() {}\n")
	squashSHA := commitRepo(t, repo, "feat: initial work (#55)", "2026-01-05T10:00:00Z")
	setOriginHead(t, repo, "main", squashSHA)

	installFakeGH(t, fmt.Sprintf(`#!/bin/sh
endpoint=""
for arg in "$@"; do endpoint="$arg"; done
case "$endpoint" in
  "repos/acme/ext-rebase/commits/%s/pulls")
    printf '[]'
    ;;
  "repos/acme/ext-rebase/pulls?state=closed&head=acme%%3Afeat%%2Fwork&per_page=5")
    printf '[{"number":55,"state":"closed","merged_at":"2026-01-05T10:00:00Z","merge_commit_sha":"%s","base":{"ref":"main"}}]'
    ;;
  "repos/acme/ext-rebase/pulls/55/commits?per_page=100")
    printf '[{"sha":"forcepushed999","commit":{"message":"feat: initial work","author":{"email":"dev@example.com","date":"2026-01-02T10:00:00Z"}}}]'
    ;;
  "repos/acme/ext-rebase/pulls?state=closed&head=acme%%3Afeat%%2Freused&per_page=5")
    printf '[{"number":99,"state":"closed","merged_at":"2026-01-05T10:00:00Z","merge_commit_sha":"%s","base":{"ref":"main"}}]'
    ;;
  "repos/acme/ext-rebase/pulls/99/commits?per_page=100")
    printf '[{"sha":"somebodyelse","commit":{"message":"feat: completely different PR","author":{"email":"other@example.com","date":"2026-01-04T10:00:00Z"}}}]'
    ;;
  *)
    printf '[]'
    ;;
esac
`, origSHA, squashSHA, squashSHA))

	rec, err := service.ReconcileRepository(ctx, repo, 0)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Checked != 2 || rec.Landed != 1 {
		t.Fatalf("rec = %#v, want Checked=2 Landed=1", rec)
	}

	// Verify kept.go landed (visible on main), reverted.go stayed landed=0 (hidden on main),
	// and reused branch episode did NOT false-positive!
	ctxKept, err := service.ContextForPath(ctx, ContextRequest{RepositoryRoot: repo, Path: "kept.go"})
	if err != nil {
		t.Fatal(err)
	}
	ctxReverted, err := service.ContextForPath(ctx, ContextRequest{RepositoryRoot: repo, Path: "reverted.go"})
	if err != nil {
		t.Fatal(err)
	}
	ctxOther, err := service.ContextForPath(ctx, ContextRequest{RepositoryRoot: repo, Path: "other.go"})
	if err != nil {
		t.Fatal(err)
	}
	if len(ctxKept.Episodes) != 1 || ctxKept.Episodes[0].EpisodeID != epKept.Episode.ID || ctxKept.Episodes[0].Scope != ScopeLanded {
		t.Fatalf("kept.go episodes = %#v", ctxKept.Episodes)
	}
	if len(ctxReverted.Episodes) != 0 {
		t.Fatalf("reverted.go must stay landed=0, got %#v", ctxReverted.Episodes)
	}
	if len(ctxOther.Episodes) != 0 {
		t.Fatalf("reused branch %s must NOT false-positive, got %#v", epReused.Episode.ID, ctxOther.Episodes)
	}
}

func TestReconcileFailsOpenSilently(t *testing.T) {
	ctx := context.Background()

	t.Run("missing origin HEAD", func(t *testing.T) {
		repo := newTestGitRepository(t, "https://github.com/acme/no-origin-head.git")
		writeRepoFile(t, repo, "base.go", "package base\n")
		base := commitRepo(t, repo, "base", "2026-01-01T10:00:00Z")
		writeRepoFile(t, repo, "a.go", "package a\n")
		commitRepo(t, repo, "feat: a", "2026-01-02T10:00:00Z")

		service, err := Open(ctx, Options{Home: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		defer service.Close()

		if _, err := service.ObserveTurn(ctx, ObserveTurnRequest{
			ConversationKey: ConversationKey{Harness: HarnessPi, ExternalID: "c1"},
			Worktrees:       []TurnWorktree{{RepositoryRoot: repo, PreviousHead: base}},
			Slice: &TurnSlice{
				BoundaryCursor: "b1",
				Entries:        sampleEntries("work"),
				Files:          []EpisodeFileInput{{RepositoryRoot: repo, Path: "a.go"}},
			},
		}); err != nil {
			t.Fatal(err)
		}

		res, err := service.ReconcileRepository(ctx, repo, 0)
		if err != nil || res.Landed != 0 {
			t.Fatalf("missing origin/HEAD reconcile = (%#v, %v)", res, err)
		}
	})

	t.Run("non-GitHub origin", func(t *testing.T) {
		repo := newTestGitRepository(t, "https://gitlab.com/acme/repo.git")
		writeRepoFile(t, repo, "a.go", "package a\n")
		base := commitRepo(t, repo, "base", "2026-01-01T10:00:00Z")
		setOriginHead(t, repo, "main", base)
		git(t, repo, "checkout", "-b", "feat/x")
		writeRepoFile(t, repo, "a.go", "package a // x\n")
		commitRepo(t, repo, "feat: x", "2026-01-02T10:00:00Z")

		service, err := Open(ctx, Options{Home: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		defer service.Close()

		if _, err := service.ObserveTurn(ctx, ObserveTurnRequest{
			ConversationKey: ConversationKey{Harness: HarnessPi, ExternalID: "c2"},
			Worktrees:       []TurnWorktree{{RepositoryRoot: repo, PreviousHead: base}},
			Slice: &TurnSlice{
				BoundaryCursor: "b2",
				Entries:        sampleEntries("work"),
				Files:          []EpisodeFileInput{{RepositoryRoot: repo, Path: "a.go"}},
			},
		}); err != nil {
			t.Fatal(err)
		}

		res, err := service.ReconcileRepository(ctx, repo, 0)
		if err != nil || res.Checked != 1 || res.Landed != 0 {
			t.Fatalf("non-GitHub reconcile = (%#v, %v)", res, err)
		}
	})

	t.Run("gh auth failure fails open", func(t *testing.T) {
		repo := newTestGitRepository(t, "https://github.com/acme/auth-fail.git")
		writeRepoFile(t, repo, "a.go", "package a\n")
		base := commitRepo(t, repo, "base", "2026-01-01T10:00:00Z")
		setOriginHead(t, repo, "main", base)
		git(t, repo, "checkout", "-b", "feat/y")
		writeRepoFile(t, repo, "a.go", "package a // y\n")
		commitRepo(t, repo, "feat: y", "2026-01-02T10:00:00Z")

		service, err := Open(ctx, Options{Home: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		defer service.Close()

		if _, err := service.ObserveTurn(ctx, ObserveTurnRequest{
			ConversationKey: ConversationKey{Harness: HarnessPi, ExternalID: "c3"},
			Worktrees:       []TurnWorktree{{RepositoryRoot: repo, PreviousHead: base}},
			Slice: &TurnSlice{
				BoundaryCursor: "b3",
				Entries:        sampleEntries("work"),
				Files:          []EpisodeFileInput{{RepositoryRoot: repo, Path: "a.go"}},
			},
		}); err != nil {
			t.Fatal(err)
		}

		installFakeGH(t, "#!/bin/sh\necho 'HTTP 401: Bad credentials' >&2\nexit 1\n")
		res, err := service.ReconcileRepository(ctx, repo, 0)
		if err != nil || res.Checked != 1 || res.Landed != 0 {
			t.Fatalf("gh auth failure reconcile = (%#v, %v)", res, err)
		}
	})

	t.Run("missing gh fails open", func(t *testing.T) {
		repo := newTestGitRepository(t, "https://github.com/acme/missing-gh.git")
		writeRepoFile(t, repo, "a.go", "package a\n")
		base := commitRepo(t, repo, "base", "2026-01-01T10:00:00Z")
		setOriginHead(t, repo, "main", base)
		git(t, repo, "checkout", "-b", "feat/z")
		writeRepoFile(t, repo, "a.go", "package a // z\n")
		commitRepo(t, repo, "feat: z", "2026-01-02T10:00:00Z")

		service, err := Open(ctx, Options{Home: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		defer service.Close()

		if _, err := service.ObserveTurn(ctx, ObserveTurnRequest{
			ConversationKey: ConversationKey{Harness: HarnessPi, ExternalID: "c4"},
			Worktrees:       []TurnWorktree{{RepositoryRoot: repo, PreviousHead: base}},
			Slice: &TurnSlice{
				BoundaryCursor: "b4",
				Entries:        sampleEntries("work"),
				Files:          []EpisodeFileInput{{RepositoryRoot: repo, Path: "a.go"}},
			},
		}); err != nil {
			t.Fatal(err)
		}

		// Provide only git on PATH (no gh).
		gitBin, err := exec.LookPath("git")
		if err != nil {
			t.Fatal(err)
		}
		onlyGitDir := t.TempDir()
		if err := os.Symlink(gitBin, filepath.Join(onlyGitDir, "git")); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", onlyGitDir)

		res, err := service.ReconcileRepository(ctx, repo, 0)
		if err != nil || res.Checked != 1 || res.Landed != 0 {
			t.Fatalf("missing gh reconcile = (%#v, %v)", res, err)
		}
	})
}

func installFakeGH(t *testing.T, script string) {
	t.Helper()
	fakeBin := t.TempDir()
	fakeGH := filepath.Join(fakeBin, "gh")
	if err := os.WriteFile(fakeGH, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestObserveTurnDoesNotLinkUncommittedEpisodeToHistoricalOrRebasedCommits(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	repo := newTestGitRepository(t, "")
	writeRepoFile(t, repo, "a.go", "package a // base\n")
	writeRepoFile(t, repo, "main.go", "package main\n")
	baseSHA := commitRepo(t, repo, "base", "2026-01-01T10:00:00Z")
	setOriginHead(t, repo, "main", baseSHA)

	// Earlier commit C0 on feature branch modifies a.go and belongs to Episode E1.
	git(t, repo, "checkout", "-b", "feat/safe-tier1")
	writeRepoFile(t, repo, "a.go", "package a // c0\n")
	c0SHA := commitRepo(t, repo, "feat: c0 on a.go", "2026-01-02T10:00:00Z")

	service, err := Open(ctx, Options{Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()

	conv := ConversationKey{Harness: HarnessPi, ExternalID: "conv-safe"}
	if _, err := service.ObserveTurn(ctx, ObserveTurnRequest{
		ConversationKey: conv,
		Worktrees:       []TurnWorktree{{RepositoryRoot: repo, PreviousHead: baseSHA}},
		Slice: &TurnSlice{
			BoundaryCursor: "ep-1",
			StartedAt:      time.Date(2026, 1, 2, 9, 55, 0, 0, time.UTC),
			EndedAt:        time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC),
			Entries:        sampleEntries("Committed C0."),
			Files:          []EpisodeFileInput{{RepositoryRoot: repo, Path: "a.go"}},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Uncommitted Tier 1 Episode E2 later edits a.go (e.g., compacted before committing).
	ep2, err := service.RecordCheckpoint(ctx, RecordCheckpointRequest{
		ConversationKey: conv,
		Slice: &TurnSlice{
			BoundaryCursor: "ep-2",
			StartedAt:      time.Date(2026, 1, 2, 11, 0, 0, 0, time.UTC),
			EndedAt:        time.Date(2026, 1, 2, 11, 5, 0, 0, time.UTC),
			Entries:        sampleEntries("Uncommitted Tier 1 draft on a.go."),
			Files:          []EpisodeFileInput{{RepositoryRoot: repo, Path: "a.go"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Advance origin/main and rebase C0 -> C0' (while E2's edits remain uncommitted).
	git(t, repo, "checkout", "main")
	writeRepoFile(t, repo, "main.go", "package main // advance\n")
	newMain := commitRepo(t, repo, "chore: main advance", "2026-01-03T10:00:00Z")
	setOriginHead(t, repo, "main", newMain)

	git(t, repo, "checkout", "feat/safe-tier1")
	git(t, repo, "rebase", "origin/main")
	rebasedC0 := gitOutput(t, repo, "rev-parse", "HEAD")

	// ObserveTurn after rebase must update E1's commit SHA and MUST NOT link uncommitted E2!
	syncRebaseRes, err := service.ObserveTurn(ctx, ObserveTurnRequest{
		ConversationKey: conv,
		Worktrees:       []TurnWorktree{{RepositoryRoot: repo, PreviousHead: c0SHA}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if syncRebaseRes.RebasedCommits != 1 || syncRebaseRes.LinkedEpisodes != 0 {
		t.Fatalf("rebase sync = %#v, want RebasedCommits=1 LinkedEpisodes=0", syncRebaseRes)
	}
	detailBeforeCommit, err := service.GetEpisode(ctx, ep2.Episode.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(detailBeforeCommit.Commits) != 0 {
		t.Fatalf("uncommitted E2 was wrongly linked during rebase: %#v", detailBeforeCommit.Commits)
	}

	// Now user actually commits E2's edits on a.go -> ObserveTurn links E2!
	writeRepoFile(t, repo, "a.go", "package a // e2 committed\n")
	newCommitSHA := commitRepo(t, repo, "feat: commit e2 draft", "2026-01-04T10:00:00Z")
	syncCommitRes, err := service.ObserveTurn(ctx, ObserveTurnRequest{
		ConversationKey: conv,
		Worktrees:       []TurnWorktree{{RepositoryRoot: repo, PreviousHead: rebasedC0}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if syncCommitRes.LinkedEpisodes != 1 {
		t.Fatalf("commit sync = %#v, want LinkedEpisodes=1", syncCommitRes)
	}
	detailAfterCommit, err := service.GetEpisode(ctx, ep2.Episode.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(detailAfterCommit.Commits) != 1 || detailAfterCommit.Commits[0].CurrentSHA != newCommitSHA {
		t.Fatalf("E2 commits after genuine commit = %#v, want %s", detailAfterCommit.Commits, newCommitSHA)
	}
}

func TestObserveTurnLinksTier1EpisodeOnDefaultBranchAfterCommitAndPush(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	repo := newTestGitRepository(t, "")
	writeRepoFile(t, repo, "a.go", "package a // base\n")
	baseSHA := commitRepo(t, repo, "base", "2026-01-01T10:00:00Z")
	setOriginHead(t, repo, "main", baseSHA)

	service, err := Open(ctx, Options{Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()

	conv := ConversationKey{Harness: HarnessPi, ExternalID: "conv-direct-main"}
	ep, err := service.RecordCheckpoint(ctx, RecordCheckpointRequest{
		ConversationKey: conv,
		Slice: &TurnSlice{
			BoundaryCursor: "ep-main-1",
			StartedAt:      time.Date(2026, 1, 2, 9, 50, 0, 0, time.UTC),
			EndedAt:        time.Date(2026, 1, 2, 9, 55, 0, 0, time.UTC),
			Entries:        sampleEntries("Edited a.go before compacting on main."),
			Files:          []EpisodeFileInput{{RepositoryRoot: repo, Path: "a.go"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Commit and push directly to origin/main (origin/HEAD == HEAD) before commit-only ObserveTurn.
	writeRepoFile(t, repo, "a.go", "package a // committed on main\n")
	pushedSHA := commitRepo(t, repo, "feat: commit direct on main", "2026-01-02T10:00:00Z")
	setOriginHead(t, repo, "main", pushedSHA)

	syncRes, err := service.ObserveTurn(ctx, ObserveTurnRequest{
		ConversationKey: conv,
		Worktrees:       []TurnWorktree{{RepositoryRoot: repo, PreviousHead: baseSHA}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if syncRes.LinkedEpisodes != 1 {
		t.Fatalf("ObserveTurn after commit+push on main = %#v, want LinkedEpisodes=1", syncRes)
	}

	rec, err := service.ReconcileRepository(ctx, repo, 0)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Landed != 1 {
		t.Fatalf("ReconcileRepository = %#v, want Landed=1", rec)
	}

	ctxMain, err := service.ContextForPath(ctx, ContextRequest{RepositoryRoot: repo, Path: "a.go"})
	if err != nil {
		t.Fatal(err)
	}
	if len(ctxMain.Episodes) != 1 || ctxMain.Episodes[0].EpisodeID != ep.Episode.ID || ctxMain.Episodes[0].Scope != ScopeLanded {
		t.Fatalf("ContextForPath after landing = %#v", ctxMain.Episodes)
	}
}

func TestReconcileFoldsSquashedPREpisodesAndKeepsNonSquashedCommitsSeparate(t *testing.T) {
	ctx := context.Background()
	repo := newTestGitRepository(t, "https://github.com/acme/fold-pr.git")
	writeRepoFile(t, repo, "base.go", "package base\n")
	baseSHA := commitRepo(t, repo, "base", "2026-01-01T10:00:00Z")
	setOriginHead(t, repo, "main", baseSHA)

	service, err := Open(ctx, Options{Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()

	conv := ConversationKey{Harness: HarnessAGY, ExternalID: "conv-ship"}

	// PR A: 3 commits on a feature branch (feat + simplify + test) that will be squash-merged into 1 commit.
	git(t, repo, "checkout", "-b", "feat/squashed-pr")
	writeRepoFile(t, repo, "feature.go", "package base\nfunc V() int { return 1 }\n")
	writeRepoFile(t, repo, "temp.go", "package base\n")
	sha1 := commitRepo(t, repo, "feat: add feature", "2026-01-02T10:00:00Z")
	ep1, err := service.ObserveTurn(ctx, ObserveTurnRequest{
		ConversationKey: conv,
		Worktrees:       []TurnWorktree{{RepositoryRoot: repo, PreviousHead: baseSHA}},
		Slice: &TurnSlice{
			BoundaryCursor: "step:10",
			StartedAt:      time.Date(2026, 1, 2, 9, 50, 0, 0, time.UTC),
			EndedAt:        time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC),
			Entries:        sampleEntries("Added feature for primary-feature-reason."),
			Files: []EpisodeFileInput{
				{RepositoryRoot: repo, Path: "feature.go"},
				{RepositoryRoot: repo, Path: "temp.go"},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.PublishEpisodeSummary(ctx, ep1.Episode.ID, "Added feature for primary reason.", "L2_FEAT: primary-feature-reason.", CategoryDecision); err != nil {
		t.Fatal(err)
	}

	writeRepoFile(t, repo, "feature.go", "package base\nfunc V() int { return 2 }\n")
	if err := os.Remove(filepath.Join(repo, "temp.go")); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "add", "-A")
	git(t, repo, "commit", "-m", "refactor: simplify feature", "--date", "2026-01-02T11:00:00Z")
	sha2 := gitOutput(t, repo, "rev-parse", "HEAD")
	ep2, err := service.ObserveTurn(ctx, ObserveTurnRequest{
		ConversationKey: conv,
		Worktrees:       []TurnWorktree{{RepositoryRoot: repo, PreviousHead: sha1}},
		Slice: &TurnSlice{
			BoundaryCursor: "step:20",
			StartedAt:      time.Date(2026, 1, 2, 10, 50, 0, 0, time.UTC),
			EndedAt:        time.Date(2026, 1, 2, 11, 0, 0, 0, time.UTC),
			Entries:        sampleEntries("Simplified feature and removed temp.go."),
			Files:          []EpisodeFileInput{{RepositoryRoot: repo, Path: "feature.go"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.PublishEpisodeSummary(ctx, ep2.Episode.ID, "Simplified feature.", "L2_SIMPLIFY: removed temp helper.", CategoryRoutine); err != nil {
		t.Fatal(err)
	}

	writeRepoFile(t, repo, "feature_test.go", "package base\n")
	sha3 := commitRepo(t, repo, "test: add feature test", "2026-01-02T12:00:00Z")
	ep3, err := service.ObserveTurn(ctx, ObserveTurnRequest{
		ConversationKey: conv,
		Worktrees:       []TurnWorktree{{RepositoryRoot: repo, PreviousHead: sha2}},
		Slice: &TurnSlice{
			BoundaryCursor: "step:30",
			StartedAt:      time.Date(2026, 1, 2, 11, 50, 0, 0, time.UTC),
			EndedAt:        time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC),
			Entries:        sampleEntries("Added feature test coverage."),
			Files:          []EpisodeFileInput{{RepositoryRoot: repo, Path: "feature_test.go"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.PublishEpisodeSummary(ctx, ep3.Episode.ID, "Added feature tests.", "L2_TEST: verified edge cases.", CategoryRoutine); err != nil {
		t.Fatal(err)
	}

	// Squash-merge PR A onto main (only feature.go and feature_test.go survive, not temp.go).
	git(t, repo, "checkout", "main")
	writeRepoFile(t, repo, "feature.go", "package base\nfunc V() int { return 2 }\n")
	writeRepoFile(t, repo, "feature_test.go", "package base\n")
	squashSHA := commitRepo(t, repo, "feat: add feature (#43)", "2026-01-03T10:00:00Z")

	// PR B: 2 non-squashed commits landed directly on main (distinct landed SHAs -> must stay 2 separate Episodes).
	writeRepoFile(t, repo, "nonsquash.go", "package base\nconst A = 1\n")
	ns1 := commitRepo(t, repo, "feat: non-squash 1", "2026-01-03T11:00:00Z")
	epNS1, err := service.ObserveTurn(ctx, ObserveTurnRequest{
		ConversationKey: ConversationKey{Harness: HarnessAGY, ExternalID: "conv-ns"},
		Worktrees:       []TurnWorktree{{RepositoryRoot: repo, PreviousHead: squashSHA}},
		Slice: &TurnSlice{
			BoundaryCursor: "ns:1",
			StartedAt:      time.Date(2026, 1, 3, 10, 50, 0, 0, time.UTC),
			EndedAt:        time.Date(2026, 1, 3, 11, 0, 0, 0, time.UTC),
			Entries:        sampleEntries("Non-squash commit 1."),
			Files:          []EpisodeFileInput{{RepositoryRoot: repo, Path: "nonsquash.go"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	writeRepoFile(t, repo, "nonsquash.go", "package base\nconst A = 2\n")
	ns2 := commitRepo(t, repo, "feat: non-squash 2", "2026-01-03T12:00:00Z")
	epNS2, err := service.ObserveTurn(ctx, ObserveTurnRequest{
		ConversationKey: ConversationKey{Harness: HarnessAGY, ExternalID: "conv-ns"},
		Worktrees:       []TurnWorktree{{RepositoryRoot: repo, PreviousHead: ns1}},
		Slice: &TurnSlice{
			BoundaryCursor: "ns:2",
			StartedAt:      time.Date(2026, 1, 3, 11, 50, 0, 0, time.UTC),
			EndedAt:        time.Date(2026, 1, 3, 12, 0, 0, 0, time.UTC),
			Entries:        sampleEntries("Non-squash commit 2."),
			Files:          []EpisodeFileInput{{RepositoryRoot: repo, Path: "nonsquash.go"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	setOriginHead(t, repo, "main", ns2)

	installFakeGH(t, fmt.Sprintf(`#!/bin/sh
endpoint=""
for arg in "$@"; do endpoint="$arg"; done
case "$endpoint" in
  "repos/acme/fold-pr/commits/%s/pulls"|"repos/acme/fold-pr/commits/%s/pulls"|"repos/acme/fold-pr/commits/%s/pulls")
    printf '[{"number":43,"state":"closed","merged_at":"2026-01-03T10:00:00Z","merge_commit_sha":"%s","base":{"ref":"main"}}]'
    ;;
  *)
    printf '[]'
    ;;
esac
`, sha1, sha2, sha3, squashSHA))

	rec, err := service.ReconcileRepository(ctx, repo, 0)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Landed != 5 {
		t.Fatalf("rec = %#v, want Landed=5", rec)
	}

	// PR A's 3 commits folded into 1 landed Episode with a fresh ID, earliest L1, all 3 L2s, and both surviving files.
	ctxFeature, err := service.ContextForPath(ctx, ContextRequest{RepositoryRoot: repo, Path: "feature.go"})
	if err != nil {
		t.Fatal(err)
	}
	ctxTest, err := service.ContextForPath(ctx, ContextRequest{RepositoryRoot: repo, Path: "feature_test.go"})
	if err != nil {
		t.Fatal(err)
	}
	ctxReverted, err := service.ContextForPath(ctx, ContextRequest{RepositoryRoot: repo, Path: "temp.go"})
	if err != nil {
		t.Fatal(err)
	}
	if len(ctxFeature.Episodes) != 1 ||
		ctxFeature.Episodes[0].EpisodeID == ep1.Episode.ID ||
		ctxFeature.Episodes[0].EpisodeID == ep2.Episode.ID ||
		ctxFeature.Episodes[0].EpisodeID == ep3.Episode.ID ||
		ctxFeature.Episodes[0].L1 != "Added feature for primary reason." {
		t.Fatalf("feature.go context = %#v, want 1 freshly-minted folded episode with feat L1", ctxFeature.Episodes)
	}
	foldedID := ctxFeature.Episodes[0].EpisodeID
	if len(ctxTest.Episodes) != 1 || ctxTest.Episodes[0].EpisodeID != foldedID {
		t.Fatalf("feature_test.go context = %#v, want same folded episode %s", ctxTest.Episodes, foldedID)
	}
	if len(ctxReverted.Episodes) != 0 {
		t.Fatalf("temp.go must stay unlanded, got %#v", ctxReverted.Episodes)
	}

	// Pre-fold episode IDs are gone, so an in-flight PublishEpisodeSummary for a pre-fold ID fails cleanly
	// with ErrNotFound instead of overwriting the folded Episode's L1/L2.
	if _, err := service.PublishEpisodeSummary(ctx, ep3.Episode.ID, "Stale single-commit L1.", "Stale single-commit L2.", CategoryChange); !errors.Is(err, ErrNotFound) {
		t.Fatalf("stale PublishEpisodeSummary(ep3) error = %v, want ErrNotFound", err)
	}
	folded, err := service.GetEpisode(ctx, foldedID)
	if err != nil {
		t.Fatal(err)
	}
	if folded.SummaryStatus != SummaryStatusPending ||
		folded.Category != CategoryDecision ||
		folded.L2 != "L2_FEAT: primary-feature-reason.\n\n---\n\nL2_SIMPLIFY: removed temp helper.\n\n---\n\nL2_TEST: verified edge cases." ||
		folded.EntryCount != 12 {
		t.Fatalf("folded episode = %#v", folded)
	}

	// Resumed conversation keeps the latest boundary_cursor ("step:30").
	boundaries, err := service.ListConversationBoundaries(ctx, conv)
	if err != nil || len(boundaries) != 1 || boundaries[0] != "step:30" {
		t.Fatalf("boundaries = %v (%v), want [step:30]", boundaries, err)
	}

	// Unified re-summarization publishes cleanly onto the fresh folded ID.
	if _, err := service.PublishEpisodeSummary(ctx, foldedID, "Unified PR #43 L1.", "Unified PR #43 L2.", CategoryDecision); err != nil {
		t.Fatal(err)
	}

	// PR B's 2 non-squashed commits remain 2 separate landed Episodes!
	ctxNonSquash, err := service.ContextForPath(ctx, ContextRequest{RepositoryRoot: repo, Path: "nonsquash.go"})
	if err != nil {
		t.Fatal(err)
	}
	if len(ctxNonSquash.Episodes) != 2 ||
		ctxNonSquash.Episodes[0].EpisodeID != epNS2.Episode.ID ||
		ctxNonSquash.Episodes[1].EpisodeID != epNS1.Episode.ID {
		t.Fatalf("non-squashed episodes = %#v, want 2 separate episodes [%s, %s]", ctxNonSquash.Episodes, epNS2.Episode.ID, epNS1.Episode.ID)
	}
}
