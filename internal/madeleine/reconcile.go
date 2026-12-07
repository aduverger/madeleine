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

func (s *Service) ReconcileRepository(ctx context.Context, request ReconcileRepositoryRequest) (ReconcileResult, error) {
	if strings.TrimSpace(request.RepositoryRoot) == "" {
		return ReconcileResult{}, wrapError("reconcile repository", "", ErrInvalidState)
	}

	repo, err := s.ResolveRepository(ctx, request.RepositoryRoot)
	if err != nil {
		return ReconcileResult{}, err
	}

	originRef, defaultBranch, originErr := gitcmd.OriginDefaultRef(ctx, repo.WorktreeRoot)
	if originErr != nil {
		originRef = ""
	}
	if originRef == "" {
		return ReconcileResult{RepositoryID: repo.ID}, nil
	}

	batchLimit := request.BatchLimit
	if batchLimit <= 0 {
		batchLimit = defaultReconcileBatch
	}
	if batchLimit > maxReconcileBatch {
		batchLimit = maxReconcileBatch
	}

	commits, err := s.database.ListUnlandedCommitsBatch(ctx, string(repo.ID), batchLimit)
	if err != nil {
		return ReconcileResult{}, wrapError("reconcile repository", request.RepositoryRoot, err)
	}
	if len(commits) == 0 {
		return ReconcileResult{RepositoryID: repo.ID}, nil
	}

	owner, ghRepo, isGitHub := gitcmd.OriginGitHubRepo(repo.Origin)
	changedPathsCache := make(map[string][]string)
	ancestorCache := make(map[string]bool)
	isAncestorCached := func(sha string) bool {
		if sha == "" {
			return false
		}
		if res, ok := ancestorCache[sha]; ok {
			return res
		}
		res, ancErr := gitcmd.IsAncestor(ctx, repo.WorktreeRoot, sha, originRef)
		if ancErr != nil {
			return false
		}
		ancestorCache[sha] = res
		return res
	}

	checked := 0
	landed := 0
	now := nowUTC()

	for _, commit := range commits {
		checked++
		landedSHA := findLandedSHA(
			ctx, repo.WorktreeRoot, defaultBranch,
			owner, ghRepo, isGitHub, commit, isAncestorCached,
		)

		if landedSHA != "" {
			changedPaths, cached := changedPathsCache[landedSHA]
			if !cached {
				var diffErr error
				changedPaths, diffErr = gitcmd.ChangedPaths(ctx, repo.WorktreeRoot, landedSHA)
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
				return ReconcileResult{}, wrapError("reconcile repository", request.RepositoryRoot, err)
			}
			landed++
			continue
		}

		if err := s.markCommitChecked(ctx, commit.ID, now); err != nil {
			return ReconcileResult{}, wrapError("reconcile repository", request.RepositoryRoot, err)
		}
	}

	return ReconcileResult{
		RepositoryID: repo.ID,
		Checked:      checked,
		Landed:       landed,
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
