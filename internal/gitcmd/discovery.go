package gitcmd

import (
	"context"
	"errors"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"unicode"
)

var (
	ErrNotGitRepository  = errors.New("not a Git repository")
	errUnsupportedOrigin = errors.New("unsupported repository origin")
)

type RepoIdentity struct {
	WorktreeRoot string
	GitCommonDir string
	Origin       string
}

func GitVersion(ctx context.Context) (string, error) {
	output, err := run(ctx, "git", "", []string{"--version"}, discoveryTimeout)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(output)), nil
}

func FindWorktreeRoot(targetPath string) string {
	trimmed := strings.TrimSpace(targetPath)
	if trimmed == "" {
		return ""
	}
	absPath, err := filepath.Abs(trimmed)
	if err != nil {
		return ""
	}
	dir := absPath
	if info, statErr := os.Stat(dir); statErr == nil {
		if !info.IsDir() {
			dir = filepath.Dir(dir)
		}
	} else {
		dir = filepath.Dir(dir)
	}
	if resolved, evalErr := filepath.EvalSymlinks(dir); evalErr == nil {
		dir = resolved
	}
	dir = filepath.Clean(dir)

	for {
		if _, statErr := os.Stat(filepath.Join(dir, ".git")); statErr == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

func DiscoverRepository(ctx context.Context, path string) (RepoIdentity, error) {
	workingDirectory, err := repositoryWorkingDirectory(path)
	if err != nil {
		return RepoIdentity{}, err
	}

	rootOutput, err := run(ctx, "git", workingDirectory, []string{"rev-parse", "--show-toplevel"}, discoveryTimeout)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return RepoIdentity{}, err
		}
		var cmdErr *commandError
		if errors.As(err, &cmdErr) && cmdErr.ExitStatus >= 0 {
			return RepoIdentity{}, errors.Join(ErrNotGitRepository, err)
		}
		return RepoIdentity{}, err
	}
	worktreeRoot, err := canonicalGitPath(workingDirectory, rootOutput)
	if err != nil {
		return RepoIdentity{}, err
	}

	commonOutput, err := run(ctx, "git", workingDirectory, []string{"rev-parse", "--git-common-dir"}, discoveryTimeout)
	if err != nil {
		return RepoIdentity{}, err
	}
	gitCommonDir, err := canonicalGitPath(workingDirectory, commonOutput)
	if err != nil {
		return RepoIdentity{}, err
	}

	origin, err := discoverOrigin(ctx, workingDirectory)
	if err != nil {
		return RepoIdentity{}, err
	}

	return RepoIdentity{
		WorktreeRoot: worktreeRoot,
		GitCommonDir: gitCommonDir,
		Origin:       origin,
	}, nil
}

func OriginGitHubRepo(origin string) (string, string, bool) {
	normalized := strings.TrimSpace(origin)
	if normalized == "" {
		return "", "", false
	}
	if strings.Contains(normalized, "://") || (strings.Contains(normalized, ":") && !isNormalizedOriginWithPort(normalized)) {
		var err error
		normalized, err = normalizeOrigin(normalized)
		if err != nil {
			return "", "", false
		}
	}

	host, repoPath, ok := strings.Cut(normalized, "/")
	if !ok {
		return "", "", false
	}
	if splitHost, _, splitErr := net.SplitHostPort(host); splitErr == nil {
		host = splitHost
	}
	if !strings.EqualFold(strings.TrimSpace(host), "github.com") {
		return "", "", false
	}
	repoPath = strings.Trim(repoPath, "/")
	repoPath = strings.TrimSuffix(repoPath, ".git")
	repoPath = strings.Trim(repoPath, "/")
	owner, repo, ok := strings.Cut(repoPath, "/")
	if !ok || owner == "" || repo == "" || strings.Contains(repo, "/") {
		return "", "", false
	}
	return owner, repo, true
}

func isNormalizedOriginWithPort(origin string) bool {
	hostPort, rest, ok := strings.Cut(origin, "/")
	if !ok || !strings.Contains(rest, "/") || strings.Contains(hostPort, "@") {
		return false
	}
	_, port, err := net.SplitHostPort(hostPort)
	if err != nil || port == "" {
		return false
	}
	for _, r := range port {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func repositoryWorkingDirectory(path string) (string, error) {
	if path == "" {
		return "", ErrNotGitRepository
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		resolved = filepath.Dir(resolved)
	}
	return filepath.Clean(resolved), nil
}

func canonicalGitPath(workingDirectory string, output []byte) (string, error) {
	value := strings.TrimSuffix(string(output), "\n")
	value = strings.TrimSuffix(value, "\r")
	if value == "" {
		return "", errors.New("git returned an empty path")
	}
	if !filepath.IsAbs(value) {
		value = filepath.Join(workingDirectory, value)
	}
	absolute, err := filepath.Abs(value)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", err
	}
	return filepath.Clean(resolved), nil
}

func discoverOrigin(ctx context.Context, workingDirectory string) (string, error) {
	output, err := run(ctx, "git", workingDirectory, []string{"config", "--get", "remote.origin.url"}, discoveryTimeout)
	if err != nil {
		var cmdErr *commandError
		if errors.As(err, &cmdErr) && cmdErr.ExitStatus == 1 {
			return "", nil
		}
		return "", err
	}

	normalized, err := normalizeOrigin(string(output))
	if errors.Is(err, errUnsupportedOrigin) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return normalized, nil
}

func normalizeOrigin(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("repository origin is empty")
	}
	if strings.IndexFunc(trimmed, unicode.IsControl) >= 0 {
		return "", errors.New("repository origin contains a control character")
	}

	if !strings.Contains(trimmed, "://") {
		colon := strings.IndexByte(trimmed, ':')
		slash := strings.IndexByte(trimmed, '/')
		if colon <= 0 || (slash >= 0 && slash < colon) {
			return "", errUnsupportedOrigin
		}
		hostPart := trimmed[:colon]
		if at := strings.LastIndexByte(hostPart, '@'); at >= 0 {
			hostPart = hostPart[at+1:]
		}
		return normalizedHostPath(hostPart, trimmed[colon+1:])
	}

	parsed, err := url.Parse(trimmed)
	if err != nil {
		return "", errors.New("repository origin URL is invalid")
	}
	if strings.EqualFold(parsed.Scheme, "file") {
		return "", errUnsupportedOrigin
	}
	if parsed.Scheme == "" || parsed.Host == "" {
		return "", errors.New("repository origin URL is invalid")
	}
	host := parsed.Hostname()
	if host == "" {
		return "", errors.New("repository origin host is empty")
	}
	if port := parsed.Port(); port != "" {
		host = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return normalizedHostPath(host, parsed.Path)
}

func normalizedHostPath(host, repositoryPath string) (string, error) {
	host = strings.ToLower(strings.TrimSpace(host))
	repositoryPath = strings.TrimLeft(repositoryPath, "/")
	repositoryPath = strings.TrimRight(repositoryPath, "/")
	repositoryPath = strings.TrimSuffix(repositoryPath, ".git")
	repositoryPath = strings.TrimRight(repositoryPath, "/")
	if host == "" || repositoryPath == "" {
		return "", errors.New("repository origin must contain a host and path")
	}
	if strings.IndexFunc(host+repositoryPath, unicode.IsControl) >= 0 {
		return "", errors.New("repository origin contains a control character")
	}
	return host + "/" + repositoryPath, nil
}
