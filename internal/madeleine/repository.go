package madeleine

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/aduverger/madeleine/internal/gitcmd"
	"github.com/aduverger/madeleine/internal/store"
)

const (
	repositoryAliasCommonGitDir = "common_git_dir"
	repositoryAliasWorktreeRoot = "worktree_root"
	repositoryAliasOrigin       = "origin"
)

var errUnsupportedOrigin = errors.New("unsupported repository origin")

type repositoryAlias struct {
	kind  string
	value string
}

func ResolveRepository(ctx context.Context, path string) (Repository, error) {
	workingDirectory, err := repositoryWorkingDirectory(path)
	if err != nil {
		return Repository{}, wrapError("resolve repository", path, err)
	}

	rootOutput, err := runDiscovery(ctx, workingDirectory, []string{"rev-parse", "--show-toplevel"})
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return Repository{}, wrapError("resolve repository", path, err)
		}
		var commandError *gitcmd.CommandError
		if errors.As(err, &commandError) && commandError.ExitStatus >= 0 {
			return Repository{}, wrapError("resolve repository", path, errors.Join(ErrNotGitRepository, err))
		}
		return Repository{}, wrapError("resolve repository", path, err)
	}
	worktreeRoot, err := canonicalGitPath(workingDirectory, rootOutput)
	if err != nil {
		return Repository{}, wrapError("resolve worktree root", path, err)
	}

	commonOutput, err := runDiscovery(ctx, workingDirectory, []string{"rev-parse", "--git-common-dir"})
	if err != nil {
		return Repository{}, wrapError("resolve Git common directory", path, err)
	}
	gitCommonDir, err := canonicalGitPath(workingDirectory, commonOutput)
	if err != nil {
		return Repository{}, wrapError("resolve Git common directory", path, err)
	}

	origin, err := discoverOrigin(ctx, workingDirectory)
	if err != nil {
		return Repository{}, wrapError("resolve repository origin", path, err)
	}

	return Repository{WorktreeRoot: worktreeRoot, GitCommonDir: gitCommonDir, Origin: origin}, nil
}

func (s *Service) ResolveRepository(ctx context.Context, path string) (Repository, error) {
	repository, err := ResolveRepository(ctx, path)
	if err != nil {
		return Repository{}, err
	}

	if existingID, allFound, err := s.lookupRepositoryReadOnly(ctx, repository); err != nil {
		return Repository{}, wrapError("lookup repository", path, err)
	} else if allFound {
		repository.ID = existingID
		return repository, nil
	}

	if err := s.database.WithTransaction(ctx, func(transaction *store.Tx) error {
		return persistRepository(ctx, transaction, &repository)
	}); err != nil {
		return Repository{}, wrapError("persist repository", path, err)
	}
	return repository, nil
}

func (s *Service) lookupRepositoryReadOnly(ctx context.Context, repository Repository) (RepositoryID, bool, error) {
	aliases := aliasesForRepository(repository)
	var matchedID RepositoryID
	allFound := true
	for _, alias := range aliases {
		repoID, found, err := s.database.FindRepositoryIDByAlias(ctx, alias.kind, alias.value)
		if err != nil {
			return "", false, err
		}
		if !found {
			allFound = false
			continue
		}
		if matchedID != "" && matchedID != RepositoryID(repoID) {
			return "", false, fmt.Errorf("%w: repository aliases match different repositories", ErrConflict)
		}
		matchedID = RepositoryID(repoID)
	}
	return matchedID, allFound && matchedID != "", nil
}

func (s *Service) resolveReadRepository(
	ctx context.Context,
	repositoryID RepositoryID,
	repositoryRoot string,
	fallbackFilePath string,
) (RepositoryID, string, error) {
	if repositoryID != "" && repositoryRoot != "" {
		cleanRoot, err := cleanExistingDir(repositoryRoot)
		if err != nil {
			return "", "", wrapError("resolve repository", repositoryRoot, err)
		}
		return repositoryID, cleanRoot, nil
	}

	if repositoryRoot != "" {
		if cleanRoot, err := cleanExistingDir(repositoryRoot); err == nil {
			if id, found, lookupErr := s.database.FindRepositoryIDByAlias(
				ctx, repositoryAliasWorktreeRoot, cleanRoot,
			); lookupErr == nil && found {
				return RepositoryID(id), cleanRoot, nil
			}
		}
		repo, err := s.ResolveRepository(ctx, repositoryRoot)
		if err != nil {
			return "", "", err
		}
		return repo.ID, repo.WorktreeRoot, nil
	}

	if repositoryID != "" {
		aliases, err := s.database.RepositoryAliases(ctx, []string{string(repositoryID)})
		if err != nil {
			return "", "", wrapError("lookup repository", string(repositoryID), err)
		}
		for _, alias := range aliases {
			if alias.Kind == repositoryAliasWorktreeRoot {
				return repositoryID, alias.Value, nil
			}
		}
		return "", "", wrapError("lookup repository", string(repositoryID), ErrNotFound)
	}

	if fallbackFilePath != "" {
		if root, id, found := s.findRegisteredWorktreeUpward(ctx, fallbackFilePath); found {
			return id, root, nil
		}
		repo, err := s.ResolveRepository(ctx, fallbackFilePath)
		if err != nil {
			return "", "", err
		}
		return repo.ID, repo.WorktreeRoot, nil
	}

	return "", "", wrapError("resolve repository", "", ErrNotGitRepository)
}

func (s *Service) findRegisteredWorktreeUpward(ctx context.Context, filePath string) (string, RepositoryID, bool) {
	absPath, err := filepath.Abs(filePath)
	if err != nil {
		return "", "", false
	}
	dir := absPath
	if info, statErr := os.Stat(dir); statErr == nil && !info.IsDir() {
		dir = filepath.Dir(dir)
	} else if statErr != nil {
		dir = filepath.Dir(dir)
	}
	if resolved, evalErr := filepath.EvalSymlinks(dir); evalErr == nil {
		dir = resolved
	}
	dir = filepath.Clean(dir)

	for {
		if _, statErr := os.Stat(filepath.Join(dir, ".git")); statErr == nil {
			if id, found, lookupErr := s.database.FindRepositoryIDByAlias(
				ctx, repositoryAliasWorktreeRoot, dir,
			); lookupErr == nil && found {
				return dir, RepositoryID(id), true
			}
			return "", "", false
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", "", false
		}
		dir = parent
	}
}

func cleanExistingDir(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(absolute); err == nil {
		absolute = resolved
	}
	return filepath.Clean(absolute), nil
}

func (s *Service) repositoryLabels(ctx context.Context, repositoryIDs []string) (map[string]string, error) {
	labels := make(map[string]string, len(repositoryIDs))
	if len(repositoryIDs) == 0 {
		return labels, nil
	}
	aliases, err := s.database.RepositoryAliases(ctx, repositoryIDs)
	if err != nil {
		return nil, err
	}
	originByRepo := make(map[string]string, len(repositoryIDs))
	worktreeByRepo := make(map[string]string, len(repositoryIDs))
	for _, alias := range aliases {
		switch alias.Kind {
		case repositoryAliasOrigin:
			if _, exists := originByRepo[alias.RepositoryID]; !exists {
				originByRepo[alias.RepositoryID] = alias.Value
			}
		case repositoryAliasWorktreeRoot:
			if _, exists := worktreeByRepo[alias.RepositoryID]; !exists {
				worktreeByRepo[alias.RepositoryID] = alias.Value
			}
		}
	}
	for _, id := range repositoryIDs {
		switch {
		case originByRepo[id] != "":
			labels[id] = originByRepo[id]
		case worktreeByRepo[id] != "":
			labels[id] = filepath.Base(worktreeByRepo[id])
		default:
			labels[id] = id
		}
	}
	return labels, nil
}

func persistRepository(ctx context.Context, transaction *store.Tx, repository *Repository) error {
	aliases := aliasesForRepository(*repository)
	existingAliases := make(map[repositoryAlias]bool, len(aliases))
	var matchedRepositoryID RepositoryID

	for _, alias := range aliases {
		repositoryID, found, err := transaction.FindRepositoryIDByAlias(ctx, alias.kind, alias.value)
		if err != nil {
			return err
		}
		if !found {
			continue
		}
		existingAliases[alias] = true
		if matchedRepositoryID != "" && matchedRepositoryID != RepositoryID(repositoryID) {
			return fmt.Errorf("%w: repository aliases match different repositories", ErrConflict)
		}
		matchedRepositoryID = RepositoryID(repositoryID)
	}

	createdAt := nowUTC()
	if matchedRepositoryID == "" {
		repositoryID, err := newRepositoryID()
		if err != nil {
			return err
		}
		repository.ID = repositoryID
		if err := transaction.InsertRepository(ctx, store.RepositoryRecord{ID: string(repositoryID)}, createdAt); err != nil {
			return err
		}
	} else {
		repository.ID = matchedRepositoryID
	}

	for _, alias := range aliases {
		if existingAliases[alias] {
			continue
		}
		if err := transaction.InsertRepositoryAlias(
			ctx, string(repository.ID), alias.kind, alias.value, createdAt,
		); err != nil {
			return err
		}
	}
	return nil
}

func aliasesForRepository(repository Repository) []repositoryAlias {
	aliases := []repositoryAlias{
		{kind: repositoryAliasCommonGitDir, value: repository.GitCommonDir},
		{kind: repositoryAliasWorktreeRoot, value: repository.WorktreeRoot},
	}
	if repository.Origin != "" {
		aliases = append(aliases, repositoryAlias{kind: repositoryAliasOrigin, value: repository.Origin})
	}
	return aliases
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

func runDiscovery(ctx context.Context, workingDirectory string, args []string) ([]byte, error) {
	return gitcmd.Run(ctx, "git", workingDirectory, args, gitcmd.DiscoveryTimeout)
}

func discoverOrigin(ctx context.Context, workingDirectory string) (string, error) {
	output, err := runDiscovery(ctx, workingDirectory, []string{"config", "--get", "remote.origin.url"})
	if err != nil {
		var commandError *gitcmd.CommandError
		if errors.As(err, &commandError) && commandError.ExitStatus == 1 {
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
