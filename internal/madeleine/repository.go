package madeleine

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/aduverger/madeleine/internal/gitcmd"
	"github.com/aduverger/madeleine/internal/store"
)

const (
	repositoryAliasCommonGitDir = "common_git_dir"
	repositoryAliasWorktreeRoot = "worktree_root"
	repositoryAliasOrigin       = "origin"
)

type repositoryAlias struct {
	kind  string
	value string
}

func ResolveRepository(ctx context.Context, path string) (Repository, error) {
	identity, err := gitcmd.DiscoverRepository(ctx, path)
	if err != nil {
		return Repository{}, wrapError("resolve repository", path, err)
	}
	return Repository{
		WorktreeRoot: identity.WorktreeRoot,
		GitCommonDir: identity.GitCommonDir,
		Origin:       identity.Origin,
	}, nil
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
	root := gitcmd.FindWorktreeRoot(filePath)
	if root == "" {
		return "", "", false
	}
	id, found, err := s.database.FindRepositoryIDByAlias(ctx, repositoryAliasWorktreeRoot, root)
	if err != nil || !found {
		return "", "", false
	}
	return root, RepositoryID(id), true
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
