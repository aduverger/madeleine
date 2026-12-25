package madeleine

import (
	"context"
	"strings"
	"time"

	"github.com/aduverger/madeleine/internal/gitcmd"
	"github.com/aduverger/madeleine/internal/store"
)

const (
	defaultReconcileBatch = 25
	maxReconcileBatch     = 100
)

func (s *Service) ReconcileRepository(ctx context.Context, repositoryRoot string, batchLimit int) (ReconcileResult, error) {
	if strings.TrimSpace(repositoryRoot) == "" {
		return ReconcileResult{}, wrapError("reconcile repository", "", ErrInvalidState)
	}

	repo, err := s.discoverAndEnsureRepository(ctx, repositoryRoot)
	if err != nil {
		return ReconcileResult{}, err
	}

	originRef, defaultBranch, originErr := gitcmd.OriginDefaultRef(ctx, repo.worktreeRoot)
	if originErr != nil {
		originRef = ""
	}
	if originRef == "" {
		return ReconcileResult{}, nil
	}

	if batchLimit <= 0 {
		batchLimit = defaultReconcileBatch
	}
	if batchLimit > maxReconcileBatch {
		batchLimit = maxReconcileBatch
	}

	commits, err := s.database.ListUnlandedCommitsBatch(ctx, repo.id, batchLimit)
	if err != nil {
		return ReconcileResult{}, wrapError("reconcile repository", repositoryRoot, err)
	}
	if len(commits) == 0 {
		return ReconcileResult{}, nil
	}

	owner, ghRepo, isGitHub := gitcmd.OriginGitHubRepo(repo.origin)
	changedPathsCache := make(map[string][]string)
	ancestorCache := make(map[string]bool)
	isAncestorCached := func(sha string) bool {
		if sha == "" {
			return false
		}
		if res, ok := ancestorCache[sha]; ok {
			return res
		}
		res, ancErr := gitcmd.IsAncestor(ctx, repo.worktreeRoot, sha, originRef)
		if ancErr != nil {
			return false
		}
		ancestorCache[sha] = res
		return res
	}

	checked := 0
	landed := 0
	var (
		landedSHAs     []string
		seenLandedSHAs = make(map[string]bool)
	)
	now := nowUTC()

	for _, commit := range commits {
		checked++
		landedSHA := findLandedSHA(
			ctx, repo.worktreeRoot, defaultBranch,
			owner, ghRepo, isGitHub, commit, isAncestorCached,
		)

		if landedSHA != "" {
			changedPaths, cached := changedPathsCache[landedSHA]
			if !cached {
				var diffErr error
				changedPaths, diffErr = gitcmd.ChangedPaths(ctx, repo.worktreeRoot, landedSHA)
				if diffErr != nil {
					// Fail open: keep unlanded and retry on next reconciliation.
					_ = s.markCommitChecked(ctx, commit.ID, now)
					continue
				}
				changedPathsCache[landedSHA] = changedPaths
			}

			if err := s.database.WithTransaction(ctx, func(transaction *store.Tx) error {
				return transaction.MarkCommitLanded(
					ctx, commit.ID, commit.EpisodeID, commit.RepositoryID,
					landedSHA, changedPaths, now,
				)
			}); err != nil {
				return ReconcileResult{}, wrapError("reconcile repository", repositoryRoot, err)
			}
			landed++
			if !seenLandedSHAs[landedSHA] {
				seenLandedSHAs[landedSHA] = true
				landedSHAs = append(landedSHAs, landedSHA)
			}
			continue
		}

		if err := s.markCommitChecked(ctx, commit.ID, now); err != nil {
			return ReconcileResult{}, wrapError("reconcile repository", repositoryRoot, err)
		}
	}

	for _, landedSHA := range landedSHAs {
		if err := s.database.WithTransaction(ctx, func(transaction *store.Tx) error {
			foldedID, idErr := newEpisodeID()
			if idErr != nil {
				return idErr
			}
			_, foldErr := transaction.FoldLandedEpisodes(ctx, repo.id, landedSHA, string(foldedID))
			return foldErr
		}); err != nil {
			return ReconcileResult{}, wrapError("reconcile repository", repositoryRoot, err)
		}
	}

	return ReconcileResult{
		Checked: checked,
		Landed:  landed,
	}, nil
}

func (s *Service) markCommitChecked(ctx context.Context, commitID int64, nowAt time.Time) error {
	return s.database.WithTransaction(ctx, func(transaction *store.Tx) error {
		return transaction.MarkCommitChecked(ctx, commitID, nowAt)
	})
}

func findLandedSHA(
	ctx context.Context,
	worktree, defaultBranch string,
	owner, ghRepo string,
	isGitHub bool,
	commit store.EpisodeCommitRecord,
	isAncestor func(string) bool,
) string {
	// Step 1: Direct ancestry on origin/HEAD (fast-forward or merge commit).
	if isAncestor(commit.CurrentSHA) {
		return commit.CurrentSHA
	}
	if commit.OriginalSHA != commit.CurrentSHA && isAncestor(commit.OriginalSHA) {
		return commit.OriginalSHA
	}

	if !isGitHub {
		return ""
	}

	// Step 2: GitHub squash/rebase merge via commit -> PR lookup.
	if pr, found, err := gitcmd.FindMergedPRForCommit(
		ctx, worktree, owner, ghRepo, commit.CurrentSHA, defaultBranch,
	); err == nil && found && isAncestor(pr.MergeCommitSHA) {
		return pr.MergeCommitSHA
	}

	// Step 3: External rebase + force-push + squash-merge fallback via branch PR commits.
	if commit.Branch != "" && commit.Branch != defaultBranch {
		if pr, found, err := gitcmd.FindMergedPRForBranchCommit(
			ctx, worktree, owner, ghRepo, commit.Branch, defaultBranch,
			commit.AuthorEmail, commit.AuthorDate, commit.Subject,
		); err == nil && found && isAncestor(pr.MergeCommitSHA) {
			return pr.MergeCommitSHA
		}
	}

	return ""
}
