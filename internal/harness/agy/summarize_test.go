package agy

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/aduverger/madeleine/internal/madeleine"
)

func TestRunSummarizeDrainsQueueOldestFirstAndCleansConversations(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	repo := initTestGitRepo(t)
	writeTestFile(t, filepath.Join(repo, "init.txt"), "init\n")
	baseSHA := gitCommitAll(t, repo, "init")
	fileA := filepath.Join(repo, "a.go")
	fileB := filepath.Join(repo, "b.go")
	writeTestFile(t, fileA, "package main\n")
	sha1 := gitCommitAll(t, repo, "first change")
	writeTestFile(t, fileB, "package main\n")
	gitCommitAll(t, repo, "second change")

	service, err := madeleine.Open(ctx, madeleine.Options{Home: home})
	if err != nil {
		t.Fatalf("open service: %v", err)
	}
	ep1, err := service.ObserveTurn(ctx, madeleine.ObserveTurnRequest{
		ConversationKey: madeleine.ConversationKey{Harness: madeleine.HarnessAGY, ExternalID: "conv-sum"},
		Worktrees:       []madeleine.TurnWorktree{{RepositoryRoot: repo, PreviousHead: baseSHA}},
		Slice: &madeleine.TurnSlice{
			BoundaryCursor: "step:1",
			StartedAt:      time.Now().UTC().Add(-2 * time.Minute),
			EndedAt:        time.Now().UTC().Add(-time.Minute),
			Entries:        []madeleine.TranscriptEntryInput{{Kind: madeleine.TranscriptEntryUser, Text: "FIRST_EPISODE_MARKER"}},
			Files:          []madeleine.EpisodeFileInput{{RepositoryRoot: repo, Path: fileA}},
		},
	})
	if err != nil {
		t.Fatalf("create ep1: %v", err)
	}
	ep2, err := service.ObserveTurn(ctx, madeleine.ObserveTurnRequest{
		ConversationKey: madeleine.ConversationKey{Harness: madeleine.HarnessAGY, ExternalID: "conv-sum"},
		Worktrees:       []madeleine.TurnWorktree{{RepositoryRoot: repo, PreviousHead: sha1}},
		Slice: &madeleine.TurnSlice{
			BoundaryCursor: "step:2",
			StartedAt:      time.Now().UTC().Add(-time.Minute),
			EndedAt:        time.Now().UTC(),
			Entries:        []madeleine.TranscriptEntryInput{{Kind: madeleine.TranscriptEntryUser, Text: "SECOND_EPISODE_MARKER"}},
			Files:          []madeleine.EpisodeFileInput{{RepositoryRoot: repo, Path: fileB}},
		},
	})
	if err != nil {
		t.Fatalf("create ep2: %v", err)
	}
	_ = service.Close()

	logFile := filepath.Join(t.TempDir(), "fake-agy.log")
	fakeAGY := writeFakeAGY(t, `#!/bin/sh
echo "ENV=$MADELEINE_SUMMARIZING ARGS=$*" >> "`+logFile+`"
if [ "$1" = "conversations" ]; then
  exit 0
fi
case "$*" in
  *FIRST_EPISODE_MARKER*)
    printf '%s\n' '{"conversation_id":"ephemeral-1","status":"SUCCESS","structured_output":{"l1":"First why summary.","l2":"First detailed brief.","category":"incident"}}'
    ;;
  *SECOND_EPISODE_MARKER*)
    printf '%s\n' '{"conversation_id":"ephemeral-2","status":"SUCCESS","response":"{\"l1\":\"Second why summary.\",\"l2\":\"Second detailed brief.\",\"category\":\"routine\"}"}'
    ;;
  *)
    exit 1
    ;;
esac
`)

	t.Setenv("MADELEINE_SUMMARY_MODEL", "custom-hydrogen-test")

	res, err := RunSummarize(ctx, SummarizeOptions{
		Home:    home,
		Binary:  fakeAGY,
		Timeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("RunSummarize failed: %v", err)
	}
	if res.Attempted != 2 || res.Published != 2 || res.Failed != 0 || res.SkippedBusy {
		t.Fatalf("unexpected SummarizeResult: %+v", res)
	}

	service, err = madeleine.Open(ctx, madeleine.Options{Home: home})
	if err != nil {
		t.Fatalf("reopen service: %v", err)
	}
	defer service.Close()

	got1, err := service.GetEpisode(ctx, ep1.Episode.ID)
	if err != nil || got1.SummaryStatus != madeleine.SummaryStatusPublished || got1.L1 != "First why summary." || got1.Category != madeleine.CategoryIncident {
		t.Fatalf("unexpected ep1: %+v (err=%v)", got1, err)
	}
	got2, err := service.GetEpisode(ctx, ep2.Episode.ID)
	if err != nil || got2.SummaryStatus != madeleine.SummaryStatusPublished || got2.L1 != "Second why summary." || got2.Category != madeleine.CategoryRoutine {
		t.Fatalf("unexpected ep2: %+v (err=%v)", got2, err)
	}

	logBytes, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("read fake agy log: %v", err)
	}
	logText := string(logBytes)
	if !strings.Contains(logText, "ENV=1") {
		t.Fatalf("expected MADELEINE_SUMMARIZING=1 in env, log:\n%s", logText)
	}
	if !strings.Contains(logText, "--model custom-hydrogen-test --effort low --output-format json") {
		t.Fatalf("unexpected CLI args, log:\n%s", logText)
	}
	firstIdx := strings.Index(logText, "FIRST_EPISODE_MARKER")
	secondIdx := strings.Index(logText, "SECOND_EPISODE_MARKER")
	if firstIdx < 0 || secondIdx < 0 || firstIdx > secondIdx {
		t.Fatalf("expected oldest-first ordering, log:\n%s", logText)
	}
	if !strings.Contains(logText, "conversations clean --yes ephemeral-1") || !strings.Contains(logText, "conversations clean --yes ephemeral-2") {
		t.Fatalf("expected ephemeral conversation cleanup, log:\n%s", logText)
	}
}

func TestRunSummarizeSingleInstanceLockSkipsWhenBusy(t *testing.T) {
	home := t.TempDir()
	lockPath := filepath.Join(home, "summarize.lock")
	lockFile, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatalf("open lock: %v", err)
	}
	defer lockFile.Close()
	if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("acquire test lock: %v", err)
	}
	defer func() {
		_ = syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN)
	}()

	res, err := RunSummarize(context.Background(), SummarizeOptions{
		Home:   home,
		Binary: "nonexistent-binary-must-not-run",
	})
	if err != nil {
		t.Fatalf("expected clean exit when lock is busy, got err: %v", err)
	}
	if !res.SkippedBusy || res.Attempted != 0 {
		t.Fatalf("unexpected result when lock busy: %+v", res)
	}
}

func TestRunSummarizeFailureLeavesEpisodePending(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	repo := initTestGitRepo(t)
	writeTestFile(t, filepath.Join(repo, "init.txt"), "init\n")
	baseSHA := gitCommitAll(t, repo, "init")
	filePath := filepath.Join(repo, "x.go")
	writeTestFile(t, filePath, "package main\n")
	gitCommitAll(t, repo, "add x")

	service, err := madeleine.Open(ctx, madeleine.Options{Home: home})
	if err != nil {
		t.Fatalf("open service: %v", err)
	}
	ep, err := service.ObserveTurn(ctx, madeleine.ObserveTurnRequest{
		ConversationKey: madeleine.ConversationKey{Harness: madeleine.HarnessAGY, ExternalID: "conv-fail"},
		Worktrees:       []madeleine.TurnWorktree{{RepositoryRoot: repo, PreviousHead: baseSHA}},
		Slice: &madeleine.TurnSlice{
			BoundaryCursor: "step:1",
			StartedAt:      time.Now().UTC(),
			EndedAt:        time.Now().UTC(),
			Entries:        []madeleine.TranscriptEntryInput{{Kind: madeleine.TranscriptEntryUser, Text: "Add x"}},
			Files:          []madeleine.EpisodeFileInput{{RepositoryRoot: repo, Path: filePath}},
		},
	})
	if err != nil {
		t.Fatalf("create episode: %v", err)
	}
	_ = service.Close()

	cases := []struct {
		name    string
		script  string
		timeout time.Duration
	}{
		{
			name:    "non-zero exit",
			script:  "#!/bin/sh\nexit 1\n",
			timeout: 5 * time.Second,
		},
		{
			name:    "invalid JSON",
			script:  "#!/bin/sh\necho 'not json'\n",
			timeout: 5 * time.Second,
		},
		{
			name:    "oversized L1",
			script:  "#!/bin/sh\nprintf '%s\\n' '{\"status\":\"SUCCESS\",\"structured_output\":{\"l1\":\"" + strings.Repeat("a", 401) + "\",\"l2\":\"ok\",\"category\":\"change\"}}'\n",
			timeout: 5 * time.Second,
		},
		{
			name:    "timeout",
			script:  "#!/bin/sh\nsleep 2\n",
			timeout: 100 * time.Millisecond,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fakeAGY := writeFakeAGY(t, tc.script)
			res, err := RunSummarize(ctx, SummarizeOptions{
				Home:        home,
				Binary:      fakeAGY,
				Timeout:     tc.timeout,
				SkipCleanup: true,
			})
			if err != nil {
				t.Fatalf("RunSummarize should fail open, got err: %v", err)
			}
			if res.Attempted != 1 || res.Published != 0 || res.Failed != 1 {
				t.Fatalf("unexpected result: %+v", res)
			}

			svc, err := madeleine.Open(ctx, madeleine.Options{Home: home})
			if err != nil {
				t.Fatalf("open service: %v", err)
			}
			got, err := svc.GetEpisode(ctx, ep.Episode.ID)
			_ = svc.Close()
			if err != nil || got.SummaryStatus != madeleine.SummaryStatusPending {
				t.Fatalf("episode should stay pending, got %+v (err=%v)", got, err)
			}
		})
	}
}

func TestRunSummarizeDrainsNewlyArrivedEpisodeBeforeRelease(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	repo := initTestGitRepo(t)
	writeTestFile(t, filepath.Join(repo, "init.txt"), "init\n")
	baseSHA := gitCommitAll(t, repo, "init")
	fileA := filepath.Join(repo, "first.go")
	fileB := filepath.Join(repo, "second.go")
	writeTestFile(t, fileA, "package main\n")
	sha1 := gitCommitAll(t, repo, "first")
	writeTestFile(t, fileB, "package main\n")
	gitCommitAll(t, repo, "second")

	service, err := madeleine.Open(ctx, madeleine.Options{Home: home})
	if err != nil {
		t.Fatalf("open service: %v", err)
	}
	ep1, err := service.ObserveTurn(ctx, madeleine.ObserveTurnRequest{
		ConversationKey: madeleine.ConversationKey{Harness: madeleine.HarnessAGY, ExternalID: "conv-recheck"},
		Worktrees:       []madeleine.TurnWorktree{{RepositoryRoot: repo, PreviousHead: baseSHA}},
		Slice: &madeleine.TurnSlice{
			BoundaryCursor: "step:1",
			StartedAt:      time.Now().UTC().Add(-time.Minute),
			EndedAt:        time.Now().UTC(),
			Entries:        []madeleine.TranscriptEntryInput{{Kind: madeleine.TranscriptEntryUser, Text: "FIRST_ARRIVAL"}},
			Files:          []madeleine.EpisodeFileInput{{RepositoryRoot: repo, Path: fileA}},
		},
	})
	if err != nil {
		t.Fatalf("create ep1: %v", err)
	}
	_ = service.Close()

	// Use a FIFO/flag to insert a second pending Episode while ep1 is being summarized.
	triggerDir := t.TempDir()
	startedFlag := filepath.Join(triggerDir, "started")
	releaseFlag := filepath.Join(triggerDir, "release")
	fakeAGY := writeFakeAGY(t, `#!/bin/sh
case "$*" in
  *FIRST_ARRIVAL*)
    : > "`+startedFlag+`"
    while [ ! -f "`+releaseFlag+`" ]; do sleep 0.02; done
    printf '%s\n' '{"status":"SUCCESS","structured_output":{"l1":"First arrived.","l2":"Brief 1.","category":"decision"}}'
    ;;
  *SECOND_ARRIVAL*)
    printf '%s\n' '{"status":"SUCCESS","structured_output":{"l1":"Second arrived.","l2":"Brief 2.","category":"change"}}'
    ;;
  *)
    exit 1
    ;;
esac
`)

	var ep2ID madeleine.EpisodeID
	done := make(chan error, 1)
	go func() {
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if _, statErr := os.Stat(startedFlag); statErr == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		svc, openErr := madeleine.Open(ctx, madeleine.Options{Home: home})
		if openErr != nil {
			done <- openErr
			return
		}
		created, createErr := svc.ObserveTurn(ctx, madeleine.ObserveTurnRequest{
			ConversationKey: madeleine.ConversationKey{Harness: madeleine.HarnessAGY, ExternalID: "conv-recheck"},
			Worktrees:       []madeleine.TurnWorktree{{RepositoryRoot: repo, PreviousHead: sha1}},
			Slice: &madeleine.TurnSlice{
				BoundaryCursor: "step:2",
				StartedAt:      time.Now().UTC(),
				EndedAt:        time.Now().UTC(),
				Entries:        []madeleine.TranscriptEntryInput{{Kind: madeleine.TranscriptEntryUser, Text: "SECOND_ARRIVAL"}},
				Files:          []madeleine.EpisodeFileInput{{RepositoryRoot: repo, Path: fileB}},
			},
		})
		_ = svc.Close()
		if createErr == nil {
			ep2ID = created.Episode.ID
		}
		_ = os.WriteFile(releaseFlag, []byte("ok"), 0o600)
		done <- createErr
	}()

	res, err := RunSummarize(ctx, SummarizeOptions{
		Home:        home,
		Binary:      fakeAGY,
		Timeout:     5 * time.Second,
		SkipCleanup: true,
	})
	if bgErr := <-done; bgErr != nil {
		t.Fatalf("background episode insert failed: %v", bgErr)
	}
	if err != nil {
		t.Fatalf("RunSummarize failed: %v", err)
	}
	if res.Attempted != 2 || res.Published != 2 || res.Failed != 0 {
		t.Fatalf("expected both episodes drained in one run, got %+v", res)
	}

	svc, err := madeleine.Open(ctx, madeleine.Options{Home: home})
	if err != nil {
		t.Fatalf("reopen service: %v", err)
	}
	defer svc.Close()
	for _, id := range []madeleine.EpisodeID{ep1.Episode.ID, ep2ID} {
		got, err := svc.GetEpisode(ctx, id)
		if err != nil || got.SummaryStatus != madeleine.SummaryStatusPublished {
			t.Fatalf("episode %s status = %q (err=%v), want published", id, got.SummaryStatus, err)
		}
	}
}

func writeFakeAGY(t *testing.T, script string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "agy")
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatalf("write fake agy: %v", err)
	}
	return path
}
