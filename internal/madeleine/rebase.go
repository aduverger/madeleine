package madeleine

import (
	"context"
	"strings"
	"time"

	"github.com/aduverger/madeleine/internal/gitcmd"
	"github.com/aduverger/madeleine/internal/store"
)

func (s *Service) SyncRebases(ctx context.Context, request SyncRebasesRequest) (SyncRebasesResult, error) {
	if strings.TrimSpace(request.RepositoryRoot) == "" {
		return SyncRebasesResult{}, wrapError("sync rebases", "", ErrInvalidState)
	}
	repo, err := s.ResolveRepository(ctx, request.RepositoryRoot)
	if err != nil {
		return SyncRebasesResult{}, err
	}

	headSHA, headErr := gitcmd.HeadSHA(ctx, repo.WorktreeRoot)
	if headErr != nil {
		headSHA = ""
	}
	if headSHA == "" {
		return SyncRebasesResult{RepositoryID: repo.ID}, nil
	}
	originRef, _, originErr := gitcmd.OriginDefaultRef(ctx, repo.WorktreeRoot)
	if originErr != nil {
		originRef = ""
	}
	branch, branchErr := gitcmd.CurrentBranch(ctx, repo.WorktreeRoot)
	if branchErr != nil {
		branch = ""
	}

	candidates, logErr := gitcmd.CommitsBetween(ctx, repo.WorktreeRoot, originRef, headSHA, 50)
	if logErr != nil {
		candidates = nil
	}
	if len(candidates) == 0 {
		return SyncRebasesResult{RepositoryID: repo.ID}, nil
	}

	// Read unlanded commits and optional conversation read-only before shelling out for patch IDs.
	unlanded, err := s.database.ListUnlandedCommitsForRepo(ctx, string(repo.ID))
	if err != nil {
		return SyncRebasesResult{}, wrapError("sync rebases", request.RepositoryRoot, err)
	}
	var (
		updatedCommits int
		linkedEpisodes int
		conversationID string
	)
	if request.ConversationKey != nil && validateConversationKey(*request.ConversationKey) == nil {
		conv, found, findErr := s.database.FindConversation(
			ctx, string(request.ConversationKey.Harness), request.ConversationKey.ExternalID,
		)
		if findErr != nil {
			return SyncRebasesResult{}, wrapError("sync rebases", request.RepositoryRoot, findErr)
		}
		if found {
			conversationID = conv.ID
		}
	}

	linkableSHAs := make(map[string]bool, len(request.CommitSHAs))
	for _, sha := range request.CommitSHAs {
		if trimmed := strings.TrimSpace(sha); trimmed != "" {
			linkableSHAs[trimmed] = true
		}
	}
	if len(linkableSHAs) == 0 {
		conversationID = ""
	}

	if len(unlanded) == 0 && conversationID == "" {
		return SyncRebasesResult{RepositoryID: repo.ID}, nil
	}

	patchIDBySHA := make(map[string]string, len(candidates))
	changedBySHA := make(map[string][]string)
	for _, c := range candidates {
		if patchID, patchErr := gitcmd.PatchID(ctx, repo.WorktreeRoot, c.SHA); patchErr == nil {
			patchIDBySHA[c.SHA] = patchID
		}
		if conversationID != "" && linkableSHAs[c.SHA] {
			if paths, pathErr := gitcmd.ChangedPaths(ctx, repo.WorktreeRoot, c.SHA); pathErr == nil {
				changedBySHA[c.SHA] = paths
			}
		}
	}

	now := nowUTC()
	err = s.database.WithTransaction(ctx, func(transaction *store.Tx) error {
		currentUnlanded, err := transaction.ListUnlandedCommitsForRepo(ctx, string(repo.ID))
		if err != nil {
			return err
		}

		for _, c := range candidates {
			patchID := patchIDBySHA[c.SHA]
			matched, err := updateMatchingRebasedCommits(
				ctx, transaction, currentUnlanded, c.SHA, patchID, c.AuthorEmail, c.AuthorDate, c.Subject, branch,
			)
			if err != nil {
				return err
			}
			updatedCommits += matched

			// Retroactively link Tier 1 uncommitted Episodes only for explicitly observed new commits
			// that were not rebased from an existing unlanded commit and do not predate the Episode.
			if conversationID != "" && matched == 0 && linkableSHAs[c.SHA] && len(changedBySHA[c.SHA]) > 0 {
				uncommitted, err := transaction.FindUncommittedEpisodesForPaths(
					ctx, conversationID, string(repo.ID), changedBySHA[c.SHA],
				)
				if err != nil {
					return err
				}
				commitAuthorTime, hasAuthorTime := parseCommitTime(c.AuthorDate)
				links := make([]store.EpisodeCommitRecord, 0, len(uncommitted))
				for _, ep := range uncommitted {
					if hasAuthorTime && ep.StartedAt.After(commitAuthorTime.Add(5*time.Second)) {
						continue
					}
					links = append(links, store.EpisodeCommitRecord{
						RepositoryID: string(repo.ID),
						EpisodeID:    ep.ID,
						OriginalSHA:  c.SHA,
						CurrentSHA:   c.SHA,
						PatchID:      patchID,
						AuthorEmail:  c.AuthorEmail,
						AuthorDate:   c.AuthorDate,
						Subject:      c.Subject,
						Branch:       branch,
						ObservedAt:   now,
					})
				}
				if len(links) > 0 {
					if err := transaction.InsertEpisodeCommits(ctx, links); err != nil {
						return err
					}
					linkedEpisodes += len(links)
				}
			}
		}
		return nil
	})
	if err != nil {
		return SyncRebasesResult{}, wrapError("sync rebases", request.RepositoryRoot, err)
	}

	return SyncRebasesResult{
		RepositoryID:   repo.ID,
		UpdatedCommits: updatedCommits,
		LinkedEpisodes: linkedEpisodes,
	}, nil
}

func parseCommitTime(raw string) (time.Time, bool) {
	if parsed, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return parsed, true
	}
	if parsed, err := time.Parse(time.RFC3339, raw); err == nil {
		return parsed, true
	}
	return time.Time{}, false
}

func updateMatchingRebasedCommits(
	ctx context.Context,
	transaction *store.Tx,
	unlanded []store.EpisodeCommitRecord,
	sha, patchID, authorEmail, authorDate, subject, branch string,
) (int, error) {
	matched := 0
	for i := range unlanded {
		if unlanded[i].CurrentSHA == sha {
			continue
		}
		if !commitMatchesFingerprint(unlanded[i], patchID, authorEmail, authorDate, subject) {
			continue
		}
		if err := transaction.UpdateCommitCurrentSHA(ctx, unlanded[i].ID, sha, patchID, branch); err != nil {
			return matched, err
		}
		unlanded[i].CurrentSHA = sha
		matched++
	}
	return matched, nil
}

func commitMatchesFingerprint(existing store.EpisodeCommitRecord, patchID, authorEmail, authorDate, subject string) bool {
	if patchID != "" && existing.PatchID != "" && existing.PatchID == patchID {
		return true
	}
	if authorEmail != "" && authorDate != "" && subject != "" &&
		strings.EqualFold(strings.TrimSpace(existing.AuthorEmail), strings.TrimSpace(authorEmail)) &&
		gitcmd.SameTimestamp(existing.AuthorDate, authorDate) &&
		existing.Subject == subject {
		return true
	}
	return false
}
