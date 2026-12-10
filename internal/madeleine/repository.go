package madeleine

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/aduverger/madeleine/internal/gitcmd"
	"github.com/aduverger/madeleine/internal/store"
)

const (
	repositoryAliasCommonGitDir = "common_git_dir"
	repositoryAliasWorktreeRoot = "worktree_root"
	repositoryAliasOrigin       = "origin"
)

type resolvedRepository struct {
	id           string
	worktreeRoot string
	origin       string
}

func (s *Service) resolveRepository(
	ctx context.Context,
	repositoryRoot string,
	fallbackPath string,
) (resolvedRepository, error) {
	target := strings.TrimSpace(repositoryRoot)
	if target != "" {
		if cleanRoot, err := cleanExistingDir(target); err == nil {
			if id, ok := s.lookupCachedRepoID(cleanRoot); ok {
				return resolvedRepository{id: id, worktreeRoot: cleanRoot}, nil
			}
			if id, found, lookupErr := s.database.FindRepositoryIDByAlias(
				ctx, repositoryAliasWorktreeRoot, cleanRoot,
			); lookupErr == nil && found {
				s.cacheRepoID(cleanRoot, id)
				return resolvedRepository{id: id, worktreeRoot: cleanRoot}, nil
			}
		}
		return s.discoverAndEnsureRepository(ctx, target)
	}

	fallback := strings.TrimSpace(fallbackPath)
	if fallback == "" {
		return resolvedRepository{}, wrapError("resolve repository", "", ErrNotGitRepository)
	}
	if root := gitcmd.FindWorktreeRoot(fallback); root != "" {
		if id, ok := s.lookupCachedRepoID(root); ok {
			return resolvedRepository{id: id, worktreeRoot: root}, nil
		}
		if id, found, lookupErr := s.database.FindRepositoryIDByAlias(
			ctx, repositoryAliasWorktreeRoot, root,
		); lookupErr == nil && found {
			s.cacheRepoID(root, id)
			return resolvedRepository{id: id, worktreeRoot: root}, nil
		}
	}
	return s.discoverAndEnsureRepository(ctx, fallback)
}

func (s *Service) discoverAndEnsureRepository(ctx context.Context, path string) (resolvedRepository, error) {
	identity, err := gitcmd.DiscoverRepository(ctx, path)
	if err != nil {
		return resolvedRepository{}, wrapError("resolve repository", path, err)
	}

	aliases := aliasesForIdentity(identity)
	if existingID, allFound, err := s.lookupRepositoryReadOnly(ctx, aliases); err != nil {
		return resolvedRepository{}, wrapError("lookup repository", path, err)
	} else if allFound {
		s.cacheRepoID(identity.WorktreeRoot, existingID)
		return resolvedRepository{
			id:           existingID,
			worktreeRoot: identity.WorktreeRoot,
			origin:       identity.Origin,
		}, nil
	}

	var repoID string
	if err := s.database.WithTransaction(ctx, func(transaction *store.Tx) error {
		newID, err := newRepositoryID()
		if err != nil {
			return err
		}
		id, err := transaction.EnsureRepository(ctx, newID, aliases, nowUTC())
		if err != nil {
			return err
		}
		repoID = id
		return nil
	}); err != nil {
		return resolvedRepository{}, wrapError("persist repository", path, err)
	}

	s.cacheRepoID(identity.WorktreeRoot, repoID)
	return resolvedRepository{
		id:           repoID,
		worktreeRoot: identity.WorktreeRoot,
		origin:       identity.Origin,
	}, nil
}

func (s *Service) lookupCachedRepoID(worktreeRoot string) (string, bool) {
	s.repoCacheMu.RLock()
	id, ok := s.repoIDByRoot[worktreeRoot]
	s.repoCacheMu.RUnlock()
	return id, ok
}

func (s *Service) cacheRepoID(worktreeRoot, repoID string) {
	if worktreeRoot == "" || repoID == "" {
		return
	}
	s.repoCacheMu.Lock()
	s.repoIDByRoot[worktreeRoot] = repoID
	s.repoCacheMu.Unlock()
}

func (s *Service) lookupRepositoryReadOnly(ctx context.Context, aliases []store.RepositoryAlias) (string, bool, error) {
	var matchedID string
	allFound := true
	for _, alias := range aliases {
		repoID, found, err := s.database.FindRepositoryIDByAlias(ctx, alias.Kind, alias.Value)
		if err != nil {
			return "", false, err
		}
		if !found {
			allFound = false
			continue
		}
		if matchedID != "" && matchedID != repoID {
			return "", false, fmt.Errorf("%w: repository aliases match different repositories", ErrConflict)
		}
		matchedID = repoID
	}
	return matchedID, allFound && matchedID != "", nil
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

func aliasesForIdentity(identity gitcmd.RepoIdentity) []store.RepositoryAlias {
	aliases := []store.RepositoryAlias{
		{Kind: repositoryAliasCommonGitDir, Value: identity.GitCommonDir},
		{Kind: repositoryAliasWorktreeRoot, Value: identity.WorktreeRoot},
	}
	if identity.Origin != "" {
		aliases = append(aliases, store.RepositoryAlias{Kind: repositoryAliasOrigin, Value: identity.Origin})
	}
	return aliases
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
