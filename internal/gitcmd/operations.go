package gitcmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

const (
	operationTimeout = 15 * time.Second
	maxPatchIDBytes  = 8 * 1024 * 1024
)

type CommitInfo struct {
	SHA           string
	AuthorEmail   string
	AuthorDate    string
	CommitterDate string
	Subject       string
}

func HeadSHA(ctx context.Context, worktree string) (string, error) {
	out, err := run(ctx, "git", worktree, []string{"rev-parse", "--verify", "HEAD"}, operationTimeout)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func CurrentBranch(ctx context.Context, worktree string) (string, error) {
	out, err := run(ctx, "git", worktree, []string{"symbolic-ref", "--quiet", "--short", "HEAD"}, operationTimeout)
	if err != nil {
		var cmdErr *commandError
		if errors.As(err, &cmdErr) && cmdErr.ExitStatus == 1 {
			return "", nil
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func OriginDefaultRef(ctx context.Context, worktree string) (string, string, error) {
	out, err := run(ctx, "git", worktree, []string{"symbolic-ref", "--quiet", "refs/remotes/origin/HEAD"}, operationTimeout)
	if err != nil {
		var cmdErr *commandError
		if errors.As(err, &cmdErr) && cmdErr.ExitStatus == 1 {
			return "", "", nil
		}
		return "", "", err
	}
	ref := strings.TrimSpace(string(out))
	branch := strings.TrimPrefix(ref, "refs/remotes/origin/")
	if branch == ref {
		branch = ""
	}
	return ref, branch, nil
}

func CommitMetadata(ctx context.Context, worktree, sha string) (CommitInfo, error) {
	out, err := run(
		ctx, "git", worktree,
		[]string{"show", "--no-patch", "--format=%H%x1f%ae%x1f%aI%x1f%cI%x1f%s", sha},
		operationTimeout,
	)
	if err != nil {
		return CommitInfo{}, err
	}
	return parseCommitLine(strings.TrimRight(string(out), "\r\n"))
}

func CommitsBetween(ctx context.Context, worktree, oldRef, newRef string, limit int) ([]CommitInfo, error) {
	if limit <= 0 {
		limit = 50
	}
	revRange := newRef
	if oldRef != "" {
		revRange = oldRef + ".." + newRef
	}
	out, err := run(
		ctx, "git", worktree,
		[]string{
			"log",
			"--no-merges",
			"--max-count=" + strconv.Itoa(limit),
			"--format=%H%x1f%ae%x1f%aI%x1f%cI%x1f%s%x1e",
			revRange,
		},
		operationTimeout,
	)
	if err != nil {
		return nil, err
	}
	return parseCommitRecords(string(out))
}

func PatchID(ctx context.Context, worktree, sha string) (string, error) {
	commandCtx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()

	env := environmentWithoutRepositoryOverrides()

	diffCmd := exec.CommandContext(commandCtx, "git", "diff-tree", "-p", "--root", sha)
	diffCmd.Dir = worktree
	diffCmd.Env = env
	diffCmd.WaitDelay = commandWaitDelay
	diffStderr := &limitedBuffer{limit: maxStderrBytes}
	diffCmd.Stderr = diffStderr

	pipe, err := diffCmd.StdoutPipe()
	if err != nil {
		return "", fmt.Errorf("create diff-tree stdout pipe: %w", err)
	}

	patchCmd := exec.CommandContext(commandCtx, "git", "patch-id", "--stable")
	patchCmd.Dir = worktree
	patchCmd.Env = env
	patchCmd.WaitDelay = commandWaitDelay
	patchCmd.Stdin = pipe
	patchStdout := &limitedBuffer{limit: maxPatchIDBytes}
	patchStderr := &limitedBuffer{limit: maxStderrBytes}
	patchCmd.Stdout = patchStdout
	patchCmd.Stderr = patchStderr

	if err := diffCmd.Start(); err != nil {
		return "", &commandError{
			Operation:  "diff-tree",
			ExitStatus: -1,
			Err:        err,
		}
	}
	if err := patchCmd.Start(); err != nil {
		_ = diffCmd.Process.Kill()
		_ = diffCmd.Wait()
		return "", &commandError{
			Operation:  "patch-id",
			ExitStatus: -1,
			Err:        err,
		}
	}

	patchErr := patchCmd.Wait()
	diffErr := diffCmd.Wait()

	if diffErr != nil {
		return "", wrapPipeError(commandCtx, "diff-tree", diffErr, diffStderr)
	}
	if patchErr != nil {
		return "", wrapPipeError(commandCtx, "patch-id", patchErr, patchStderr)
	}

	fields := strings.Fields(patchStdout.buffer.String())
	if len(fields) == 0 {
		return "", nil
	}
	return fields[0], nil
}

func ChangedPaths(ctx context.Context, worktree, sha string) ([]string, error) {
	out, err := run(
		ctx, "git", worktree,
		[]string{"diff-tree", "--root", "--no-commit-id", "--name-only", "-r", "-m", "--first-parent", "-z", sha},
		operationTimeout,
	)
	if err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return []string{}, nil
	}

	parts := bytes.Split(out, []byte{0})
	seen := make(map[string]bool, len(parts))
	paths := make([]string, 0, len(parts))
	for _, raw := range parts {
		path := strings.TrimSpace(string(raw))
		if path == "" || seen[path] {
			continue
		}
		seen[path] = true
		paths = append(paths, path)
	}
	return paths, nil
}

func IsAncestor(ctx context.Context, worktree, ancestorSHA, descendantRef string) (bool, error) {
	if ancestorSHA == "" || descendantRef == "" {
		return false, nil
	}
	_, err := run(
		ctx, "git", worktree,
		[]string{"merge-base", "--is-ancestor", ancestorSHA, descendantRef},
		operationTimeout,
	)
	if err == nil {
		return true, nil
	}
	if cmdErr, ok := errors.AsType[*commandError](err); ok {
		if cmdErr.ExitStatus == 1 {
			return false, nil
		}
		if cmdErr.ExitStatus == 128 && isUnknownObjectError(cmdErr.Stderr) {
			return false, nil
		}
	}
	return false, err
}

func SameTimestamp(a, b string) bool {
	a = strings.TrimSpace(a)
	b = strings.TrimSpace(b)
	if a == "" || b == "" {
		return false
	}
	ta, errA := parseISOTimestamp(a)
	tb, errB := parseISOTimestamp(b)
	if errA == nil && errB == nil {
		return ta.Equal(tb)
	}
	return a == b
}

func parseISOTimestamp(value string) (time.Time, error) {
	if parsed, err := time.Parse(time.RFC3339Nano, value); err == nil {
		return parsed, nil
	}
	return time.Parse(time.RFC3339, value)
}

func parseCommitRecords(raw string) ([]CommitInfo, error) {
	if strings.TrimSpace(raw) == "" {
		return []CommitInfo{}, nil
	}
	var commits []CommitInfo
	for record := range strings.SplitSeq(raw, "\x1e") {
		record = strings.TrimSpace(record)
		if record == "" {
			continue
		}
		info, err := parseCommitLine(record)
		if err != nil {
			return nil, err
		}
		commits = append(commits, info)
	}
	return commits, nil
}

func parseCommitLine(line string) (CommitInfo, error) {
	parts := strings.SplitN(line, "\x1f", 5)
	if len(parts) != 5 || parts[0] == "" {
		return CommitInfo{}, fmt.Errorf("unexpected git commit format: %q", line)
	}
	return CommitInfo{
		SHA:           parts[0],
		AuthorEmail:   parts[1],
		AuthorDate:    parts[2],
		CommitterDate: parts[3],
		Subject:       parts[4],
	}, nil
}

func isUnknownObjectError(stderr string) bool {
	lower := strings.ToLower(stderr)
	return strings.Contains(lower, "not a valid object name") ||
		strings.Contains(lower, "not a valid commit name") ||
		strings.Contains(lower, "invalid object name") ||
		strings.Contains(lower, "bad object")
}

func wrapPipeError(commandCtx context.Context, operation string, err error, stderr *limitedBuffer) error {
	cause := err
	if commandCtx.Err() != nil {
		cause = commandCtx.Err()
	}
	exitStatus := -1
	var exitError *exec.ExitError
	if errors.As(err, &exitError) && commandCtx.Err() == nil {
		exitStatus = exitError.ExitCode()
	}
	return &commandError{
		Operation:  operation,
		ExitStatus: exitStatus,
		Stderr:     sanitizeStderr(stderr.buffer.Bytes(), stderr.truncated),
		Err:        cause,
	}
}
