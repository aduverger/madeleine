package gitcmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

const (
	githubTimeout    = 5 * time.Second
	maxGitHubBytes   = 2 * 1024 * 1024
	maxClosedPRCheck = 5
)

type MergedPR struct {
	Number         int
	MergeCommitSHA string
	BaseRef        string
	MergedAt       string
}

type githubPRPayload struct {
	Number         int    `json:"number"`
	State          string `json:"state"`
	MergedAt       string `json:"merged_at"`
	MergeCommitSHA string `json:"merge_commit_sha"`
	Base           struct {
		Ref string `json:"ref"`
	} `json:"base"`
}

type githubPRCommitPayload struct {
	SHA    string `json:"sha"`
	Commit struct {
		Message string `json:"message"`
		Author  struct {
			Email string `json:"email"`
			Date  string `json:"date"`
		} `json:"author"`
	} `json:"commit"`
}

func FindMergedPRForCommit(
	ctx context.Context,
	worktree, owner, repo, sha, defaultBranch string,
) (MergedPR, bool, error) {
	endpoint := fmt.Sprintf("repos/%s/%s/commits/%s/pulls", owner, repo, sha)
	out, err := runGitHubAPI(ctx, worktree, endpoint)
	if err != nil {
		return MergedPR{}, false, err
	}

	var pulls []githubPRPayload
	if err := json.Unmarshal(out, &pulls); err != nil {
		return MergedPR{}, false, fmt.Errorf("decode GitHub commit pulls response: %w", err)
	}
	for _, pr := range pulls {
		if pr.MergedAt == "" || pr.MergeCommitSHA == "" {
			continue
		}
		if defaultBranch != "" && pr.Base.Ref != defaultBranch {
			continue
		}
		return MergedPR{
			Number:         pr.Number,
			MergeCommitSHA: pr.MergeCommitSHA,
			BaseRef:        pr.Base.Ref,
			MergedAt:       pr.MergedAt,
		}, true, nil
	}
	return MergedPR{}, false, nil
}

func FindMergedPRForBranchCommit(
	ctx context.Context,
	worktree, owner, repo, branch, defaultBranch, authorEmail, authorDate, subject string,
) (MergedPR, bool, error) {
	if branch == "" || authorEmail == "" || authorDate == "" || subject == "" {
		return MergedPR{}, false, nil
	}
	headQuery := url.QueryEscape(owner + ":" + branch)
	endpoint := fmt.Sprintf(
		"repos/%s/%s/pulls?state=closed&head=%s&per_page=%d",
		owner, repo, headQuery, maxClosedPRCheck,
	)
	out, err := runGitHubAPI(ctx, worktree, endpoint)
	if err != nil {
		return MergedPR{}, false, err
	}

	var pulls []githubPRPayload
	if err := json.Unmarshal(out, &pulls); err != nil {
		return MergedPR{}, false, fmt.Errorf("decode GitHub branch pulls response: %w", err)
	}

	commitAuthorTime, hasCommitTime := parseTimeOK(authorDate)
	for i, pr := range pulls {
		if i >= maxClosedPRCheck {
			break
		}
		if pr.MergedAt == "" || pr.MergeCommitSHA == "" {
			continue
		}
		if defaultBranch != "" && pr.Base.Ref != defaultBranch {
			continue
		}
		if hasCommitTime {
			if mergedTime, ok := parseTimeOK(pr.MergedAt); ok && mergedTime.Before(commitAuthorTime) {
				continue
			}
		}

		matched, err := prContainsCommitFingerprint(
			ctx, worktree, owner, repo, pr.Number, authorEmail, authorDate, subject,
		)
		if err != nil {
			continue
		}
		if matched {
			return MergedPR{
				Number:         pr.Number,
				MergeCommitSHA: pr.MergeCommitSHA,
				BaseRef:        pr.Base.Ref,
				MergedAt:       pr.MergedAt,
			}, true, nil
		}
	}
	return MergedPR{}, false, nil
}

func prContainsCommitFingerprint(
	ctx context.Context,
	worktree, owner, repo string,
	prNumber int,
	authorEmail, authorDate, subject string,
) (bool, error) {
	endpoint := fmt.Sprintf("repos/%s/%s/pulls/%s/commits?per_page=100", owner, repo, strconv.Itoa(prNumber))
	out, err := runGitHubAPI(ctx, worktree, endpoint)
	if err != nil {
		return false, err
	}

	var commits []githubPRCommitPayload
	if err := json.Unmarshal(out, &commits); err != nil {
		return false, fmt.Errorf("decode GitHub PR commits response: %w", err)
	}
	for _, c := range commits {
		commitSubject, _, _ := strings.Cut(strings.ReplaceAll(c.Commit.Message, "\r\n", "\n"), "\n")
		if strings.EqualFold(strings.TrimSpace(c.Commit.Author.Email), strings.TrimSpace(authorEmail)) &&
			SameTimestamp(c.Commit.Author.Date, authorDate) &&
			commitSubject == subject {
			return true, nil
		}
	}
	return false, nil
}

func runGitHubAPI(ctx context.Context, worktree, endpoint string) ([]byte, error) {
	commandCtx, cancel := context.WithTimeout(ctx, githubTimeout)
	defer cancel()

	command := exec.CommandContext(
		commandCtx,
		"gh",
		"api",
		"--method", "GET",
		"-H", "Accept: application/vnd.github+json",
		endpoint,
	)
	if worktree != "" {
		command.Dir = worktree
	}
	command.WaitDelay = commandWaitDelay

	stdout := &limitedBuffer{limit: maxGitHubBytes}
	stderr := &limitedBuffer{limit: maxStderrBytes}
	command.Stdout = stdout
	command.Stderr = stderr

	if err := command.Run(); err != nil {
		cause := err
		if commandCtx.Err() != nil {
			cause = commandCtx.Err()
		}
		exitStatus := -1
		var exitError *exec.ExitError
		if errors.As(err, &exitError) && commandCtx.Err() == nil {
			exitStatus = exitError.ExitCode()
		}
		return nil, &commandError{
			Operation:  "gh-api",
			ExitStatus: exitStatus,
			Stderr:     sanitizeStderr(stderr.buffer.Bytes(), stderr.truncated),
			Err:        cause,
		}
	}
	if stdout.truncated {
		return nil, errors.New("GitHub API response exceeded size limit")
	}
	return stdout.buffer.Bytes(), nil
}

func parseTimeOK(value string) (time.Time, bool) {
	parsed, err := parseISOTimestamp(value)
	return parsed, err == nil
}
