package madeleine

import (
	"context"
	"strings"
	"time"

	"github.com/aduverger/madeleine/internal/gitcmd"
	"github.com/aduverger/madeleine/internal/store"
)

type preparedRebaseSync struct {
	repositoryID   string
	conversationID string
	candidates     []preparedCommit
	linkableSHAs   map[string]bool
}

func (s *Service) prepareRebaseSync(
	ctx context.Context,
	repo resolvedRepository,
	headSHA string,
	fresh []gitcmd.CommitInfo,
	conversationID string,
) (*preparedRebaseSync, error) {
	if headSHA == "" {
		return nil, nil
	}
	originRef, _, originErr := gitcmd.OriginDefaultRef(ctx, repo.worktreeRoot)
	if originErr != nil {
		originRef = ""
	}
	branch, branchErr := gitcmd.CurrentBranch(ctx, repo.worktreeRoot)
	if branchErr != nil {
		branch = ""
	}

	candidates, logErr := gitcmd.CommitsBetween(ctx, repo.worktreeRoot, originRef, headSHA, 50)
	if logErr != nil {
		candidates = nil
	}
	freshSHAs := make(map[string]bool, len(fresh))
	seen := make(map[string]bool, len(candidates)+len(fresh))
	for _, c := range candidates {
		seen[c.SHA] = true
	}
	for _, c := range fresh {
		freshSHAs[c.SHA] = true
		if !seen[c.SHA] {
			seen[c.SHA] = true
			candidates = append(candidates, c)
		}
	}
	if len(candidates) == 0 {
		return nil, nil
	}

	// Read unlanded commits read-only before shelling out for patch IDs.
	unlanded, err := s.database.ListUnlandedCommitsForRepo(ctx, repo.id)
	if err != nil {
		return nil, err
	}
	if len(freshSHAs) == 0 {
		conversationID = ""
	}
	if len(unlanded) == 0 && conversationID == "" {
		return nil, nil
	}

	prepared := make([]preparedCommit, len(candidates))
	for i, c := range candidates {
		patchID, _ := gitcmd.PatchID(ctx, repo.worktreeRoot, c.SHA)
		var changedPaths []string
		if conversationID != "" && freshSHAs[c.SHA] {
			changedPaths, _ = gitcmd.ChangedPaths(ctx, repo.worktreeRoot, c.SHA)
		}
		prepared[i] = preparedCommit{
			repositoryID: repo.id,
			sha:          c.SHA,
			patchID:      patchID,
			authorEmail:  c.AuthorEmail,
			authorDate:   c.AuthorDate,
			subject:      c.Subject,
			branch:       branch,
			changedPaths: changedPaths,
		}
	}

	return &preparedRebaseSync{
		repositoryID:   repo.id,
		conversationID: conversationID,
		candidates:     prepared,
		linkableSHAs:   freshSHAs,
	}, nil
}

func applyRebaseSync(
	ctx context.Context,
	transaction *store.Tx,
	plan preparedRebaseSync,
	now time.Time,
) (int, int, error) {
	currentUnlanded, err := transaction.ListUnlandedCommitsForRepo(ctx, plan.repositoryID)
	if err != nil {
		return 0, 0, err
	}

	var (
		updatedCommits int
		linkedEpisodes int
	)
	for _, c := range plan.candidates {
		matched, err := updateMatchingRebasedCommits(
			ctx, transaction, currentUnlanded, c.sha, c.patchID, c.authorEmail, c.authorDate, c.subject, c.branch,
		)
		if err != nil {
			return updatedCommits, linkedEpisodes, err
		}
		updatedCommits += matched

		if plan.conversationID != "" && matched == 0 && plan.linkableSHAs[c.sha] {
			links, err := buildUncommittedLinks(ctx, transaction, plan.conversationID, "", c, now)
			if err != nil {
				return updatedCommits, linkedEpisodes, err
			}
			if len(links) > 0 {
				if err := transaction.InsertEpisodeCommits(ctx, links); err != nil {
					return updatedCommits, linkedEpisodes, err
				}
				linkedEpisodes += len(links)
			}
		}
	}
	return updatedCommits, linkedEpisodes, nil
}

func buildUncommittedLinks(
	ctx context.Context,
	transaction *store.Tx,
	conversationID, skipEpisodeID string,
	c preparedCommit,
	now time.Time,
) ([]store.EpisodeCommitRecord, error) {
	if len(c.changedPaths) == 0 {
		return nil, nil
	}
	uncommitted, err := transaction.FindUncommittedEpisodesForPaths(
		ctx, conversationID, c.repositoryID, c.changedPaths,
	)
	if err != nil {
		return nil, err
	}
	commitAuthorTime, hasAuthorTime := parseCommitTime(c.authorDate)
	links := make([]store.EpisodeCommitRecord, 0, len(uncommitted))
	for _, ep := range uncommitted {
		if ep.ID == skipEpisodeID {
			continue
		}
		if hasAuthorTime && ep.StartedAt.After(commitAuthorTime.Add(commitAuthorSkewTolerance)) {
			continue
		}
		links = append(links, store.EpisodeCommitRecord{
			RepositoryID: c.repositoryID,
			EpisodeID:    ep.ID,
			OriginalSHA:  c.sha,
			CurrentSHA:   c.sha,
			PatchID:      c.patchID,
			AuthorEmail:  c.authorEmail,
			AuthorDate:   c.authorDate,
			Subject:      c.subject,
			Branch:       c.branch,
			ObservedAt:   now,
		})
	}
	return links, nil
}

func parseCommitTime(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	if parsed, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return parsed.UTC(), true
	}
	if parsed, err := time.Parse(time.RFC3339, raw); err == nil {
		return parsed.UTC(), true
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
