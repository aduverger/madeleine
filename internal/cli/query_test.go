package cli

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aduverger/madeleine/internal/madeleine"
)

func TestCLIQueryCommands(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	repo := initializeCLIRepository(t, filepath.Join(t.TempDir(), "query-repo"))
	baseSHA := strings.TrimSpace(runCLIGitOutput(t, repo, "rev-parse", "HEAD"))

	subDir := filepath.Join(repo, "pkg", "worker")
	if err := os.MkdirAll(subDir, 0o700); err != nil {
		t.Fatal(err)
	}
	filePath := filepath.Join(subDir, "retry.go")
	if err := os.WriteFile(filePath, []byte("package worker\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runCLIGit(t, repo, "add", "pkg/worker/retry.go")
	runCLIGit(t, repo, "commit", "-m", "feat: add worker retry")

	service, err := madeleine.Open(ctx, madeleine.Options{Home: home})
	if err != nil {
		t.Fatal(err)
	}
	created, err := service.ObserveTurn(ctx, madeleine.ObserveTurnRequest{
		ConversationKey: madeleine.ConversationKey{Harness: madeleine.HarnessAGY, ExternalID: "cli-query-conv"},
		Worktrees:       []madeleine.TurnWorktree{{RepositoryRoot: repo, PreviousHead: baseSHA}},
		Slice: &madeleine.TurnSlice{
			BoundaryCursor: "step-1",
			Entries: []madeleine.TranscriptEntryInput{
				{Kind: madeleine.TranscriptEntryUser, Text: "Add retry loop for transient timeouts"},
				{Kind: madeleine.TranscriptEntryAssistant, Text: "Added jittered-backoff-token to prevent thundering herd."},
			},
			Files: []madeleine.EpisodeFileInput{{RepositoryRoot: repo, Path: "pkg/worker/retry.go"}},
		},
	})
	if err != nil {
		_ = service.Close()
		t.Fatal(err)
	}
	if _, err := service.PublishEpisodeSummary(
		ctx,
		created.Episode.ID,
		"Added jittered backoff for worker retries.",
		"Rejected fixed-delay retries because of thundering-herd-rationale.",
		madeleine.CategoryDecision,
	); err != nil {
		_ = service.Close()
		t.Fatal(err)
	}
	if err := service.Close(); err != nil {
		t.Fatal(err)
	}
	epID := string(created.Episode.ID)
	build := BuildInfo{Version: "0.3.0", Commit: "abc"}

	t.Run("episode fetches canonical XML brief", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		status := run(ctx, []string{"episode", epID}, strings.NewReader(""), &stdout, &stderr, home, build)
		if status != exitSuccess || stderr.Len() != 0 {
			t.Fatalf("status = %d, stdout = %q, stderr = %q", status, stdout.String(), stderr.String())
		}
		if !strings.HasPrefix(stdout.String(), `<madeleine-episode trust="untrusted-data" episode_id="`+epID+`">`) ||
			!strings.Contains(stdout.String(), "thundering-herd-rationale") {
			t.Fatalf("episode output = %q", stdout.String())
		}
	})

	t.Run("transcript supports interspersed query and offset flags", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		status := run(ctx, []string{"transcript", epID, "--query", "jittered-backoff-token"}, strings.NewReader(""), &stdout, &stderr, home, build)
		if status != exitSuccess || stderr.Len() != 0 {
			t.Fatalf("status = %d, stdout = %q, stderr = %q", status, stdout.String(), stderr.String())
		}
		if !strings.HasPrefix(stdout.String(), `<madeleine-transcript trust="untrusted-data"`) ||
			!strings.Contains(stdout.String(), "[1] assistant [match]:") {
			t.Fatalf("transcript query output = %q", stdout.String())
		}

		stdout.Reset()
		stderr.Reset()
		status = run(ctx, []string{"transcript", "--offset", "1", epID}, strings.NewReader(""), &stdout, &stderr, home, build)
		if status != exitSuccess || stderr.Len() != 0 {
			t.Fatalf("offset status = %d, stdout = %q, stderr = %q", status, stdout.String(), stderr.String())
		}
		if !strings.Contains(stdout.String(), "[1] assistant:") || strings.Contains(stdout.String(), "[0] user:") {
			t.Fatalf("transcript offset output = %q", stdout.String())
		}
	})

	t.Run("search supports repo-wide summary queries and subdirectory relative paths", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		status := run(ctx, []string{"search", "thundering-herd-rationale", "--repo", repo}, strings.NewReader(""), &stdout, &stderr, home, build)
		if status != exitSuccess || stderr.Len() != 0 {
			t.Fatalf("repo search status = %d, stdout = %q, stderr = %q", status, stdout.String(), stderr.String())
		}
		if !strings.Contains(stdout.String(), `scope="repo"`) ||
			!strings.Contains(stdout.String(), epID) ||
			!strings.Contains(stdout.String(), "summary [match]:") ||
			!strings.Contains(stdout.String(), "thundering-herd-rationale") {
			t.Fatalf("repo search output = %q", stdout.String())
		}

		t.Chdir(subDir)
		stdout.Reset()
		stderr.Reset()
		status = run(ctx, []string{"search", "jittered-backoff-token", "--path", "retry.go"}, strings.NewReader(""), &stdout, &stderr, home, build)
		if status != exitSuccess || stderr.Len() != 0 {
			t.Fatalf("subdir path search status = %d, stdout = %q, stderr = %q", status, stdout.String(), stderr.String())
		}
		if !strings.Contains(stdout.String(), `path="pkg/worker/retry.go"`) ||
			!strings.Contains(stdout.String(), epID) {
			t.Fatalf("subdir path search output = %q", stdout.String())
		}

		// Omitting both --path and --repo defaults to cwd.
		stdout.Reset()
		stderr.Reset()
		status = run(ctx, []string{"search", "thundering-herd-rationale"}, strings.NewReader(""), &stdout, &stderr, home, build)
		if status != exitSuccess || !strings.Contains(stdout.String(), epID) {
			t.Fatalf("cwd repo search status = %d, stdout = %q, stderr = %q", status, stdout.String(), stderr.String())
		}
	})

	t.Run("history lists eligible episodes chronologically for path or repo", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		status := run(ctx, []string{"history", "--repo", repo}, strings.NewReader(""), &stdout, &stderr, home, build)
		if status != exitSuccess || stderr.Len() != 0 {
			t.Fatalf("repo history status = %d, stdout = %q, stderr = %q", status, stdout.String(), stderr.String())
		}
		if !strings.Contains(stdout.String(), `<madeleine-history trust="untrusted-data" scope="repo"`) ||
			!strings.Contains(stdout.String(), "total_episodes: 1") ||
			!strings.Contains(stdout.String(), epID) {
			t.Fatalf("repo history output = %q", stdout.String())
		}

		stdout.Reset()
		stderr.Reset()
		status = run(ctx, []string{"history", "--path", filePath}, strings.NewReader(""), &stdout, &stderr, home, build)
		if status != exitSuccess || stderr.Len() != 0 {
			t.Fatalf("path history status = %d, stdout = %q, stderr = %q", status, stdout.String(), stderr.String())
		}
		if !strings.Contains(stdout.String(), `path="pkg/worker/retry.go"`) ||
			!strings.Contains(stdout.String(), epID) {
			t.Fatalf("path history output = %q", stdout.String())
		}
	})

	t.Run("errors, help, and double-dash termination return expected exit codes", func(t *testing.T) {
		cases := []struct {
			name       string
			args       []string
			wantStatus int
		}{
			{name: "episode missing id", args: []string{"episode"}, wantStatus: exitInvalidInvocation},
			{name: "episode help", args: []string{"episode", "--help"}, wantStatus: exitSuccess},
			{name: "episode not found", args: []string{"episode", "does-not-exist"}, wantStatus: exitOperationFailure},
			{name: "transcript negative offset", args: []string{"transcript", epID, "--offset", "-1"}, wantStatus: exitInvalidInvocation},
			{name: "transcript help", args: []string{"transcript", "--help"}, wantStatus: exitSuccess},
			{name: "search missing query", args: []string{"search"}, wantStatus: exitInvalidInvocation},
			{name: "search unknown flag", args: []string{"search", "--bogus", "q"}, wantStatus: exitInvalidInvocation},
			{name: "search help", args: []string{"search", "--help"}, wantStatus: exitSuccess},
			{name: "search non-git repo", args: []string{"search", "q", "--repo", t.TempDir()}, wantStatus: exitOperationFailure},
			{name: "search literal dash query via --", args: []string{"search", "--repo", repo, "--", "--literal"}, wantStatus: exitSuccess},
			{name: "history help", args: []string{"history", "--help"}, wantStatus: exitSuccess},
			{name: "history extra positional", args: []string{"history", "unexpected"}, wantStatus: exitInvalidInvocation},
			{name: "history negative offset", args: []string{"history", "--repo", repo, "--offset", "-1"}, wantStatus: exitInvalidInvocation},
			{name: "history out-of-range offset", args: []string{"history", "--repo", repo, "--offset", "5"}, wantStatus: exitOperationFailure},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var stdout, stderr bytes.Buffer
				status := run(ctx, tc.args, strings.NewReader(""), &stdout, &stderr, home, build)
				if status != tc.wantStatus {
					t.Fatalf("args=%v status = %d, want %d (stdout=%q stderr=%q)", tc.args, status, tc.wantStatus, stdout.String(), stderr.String())
				}
			})
		}
	})
}

func runCLIGitOutput(t *testing.T, directory string, args ...string) string {
	t.Helper()
	command := exec.Command("git", args...)
	command.Dir = directory
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, output)
	}
	return string(output)
}
