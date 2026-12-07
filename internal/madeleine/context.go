package madeleine

import (
	"context"
	"sort"
	"strings"

	"github.com/aduverger/madeleine/internal/gitcmd"
	"github.com/aduverger/madeleine/internal/repopath"
	"github.com/aduverger/madeleine/internal/store"
)

const (
	maxEpisodesPerPath  = 5
	pathSearchMaxHits   = 15
	searchEligibleLimit = 0
)

func (s *Service) ContextForPaths(ctx context.Context, request ContextRequest) ([]FileContext, error) {
	firstPath := ""
	if len(request.Paths) > 0 {
		firstPath = request.Paths[0]
	}
	repoID, worktreeRoot, err := s.resolveReadRepository(
		ctx, request.RepositoryID, request.RepositoryRoot, firstPath,
	)
	if err != nil {
		return nil, err
	}

	contexts, indexByPath, err := normalizeContextPaths(worktreeRoot, request.Paths)
	if err != nil {
		return nil, err
	}
	if len(contexts) == 0 {
		return contexts, nil
	}

	paths := make([]string, len(contexts))
	for i, fc := range contexts {
		paths[i] = fc.Path
	}

	eligibleByPath, err := s.eligibleEpisodesForPaths(
		ctx, repoID, worktreeRoot, paths, request.ConversationKey, request.HeadSHA, maxEpisodesPerPath,
	)
	if err != nil {
		return nil, wrapError("get context for paths", worktreeRoot, err)
	}

	for path, summaries := range eligibleByPath {
		idx, exists := indexByPath[path]
		if !exists {
			continue
		}
		contexts[idx].Episodes = summaries
	}
	return contexts, nil
}

func (s *Service) SearchPath(ctx context.Context, request SearchPathRequest) (SearchPathResult, error) {
	query := strings.TrimSpace(request.Query)
	if strings.TrimSpace(request.Path) == "" || query == "" {
		return SearchPathResult{}, wrapError("search path", request.Path, ErrInvalidState)
	}

	repoID, worktreeRoot, err := s.resolveReadRepository(
		ctx, request.RepositoryID, request.RepositoryRoot, request.Path,
	)
	if err != nil {
		return SearchPathResult{}, err
	}

	normalizedPath, err := repopath.Normalize(worktreeRoot, request.Path)
	if err != nil {
		return SearchPathResult{}, err
	}

	eligibleByPath, err := s.eligibleEpisodesForPaths(
		ctx, repoID, worktreeRoot, []string{normalizedPath},
		request.ConversationKey, request.HeadSHA, searchEligibleLimit,
	)
	if err != nil {
		return SearchPathResult{}, wrapError("search path", normalizedPath, err)
	}

	eligible := eligibleByPath[normalizedPath]
	if len(eligible) == 0 {
		return SearchPathResult{
			RepositoryID: repoID,
			Path:         normalizedPath,
			Query:        query,
			Hits:         []SearchHit{},
		}, nil
	}

	summaryByEpisodeID := make(map[string]EpisodeSummary, len(eligible))
	episodeIDs := make([]string, len(eligible))
	for i, ep := range eligible {
		id := string(ep.EpisodeID)
		episodeIDs[i] = id
		summaryByEpisodeID[id] = ep
	}

	hitRecords, err := s.database.SearchEligibleEpisodesFTS(ctx, episodeIDs, query, pathSearchMaxHits)
	if err != nil {
		return SearchPathResult{}, wrapError("search path", normalizedPath, err)
	}

	hits := make([]SearchHit, 0, len(hitRecords))
	for _, rec := range hitRecords {
		entries, err := decodeTranscriptEntries(rec.Entries)
		if err != nil {
			return SearchPathResult{}, wrapError("search path", rec.EpisodeID, err)
		}
		summary := summaryByEpisodeID[rec.EpisodeID]
		hits = append(hits, SearchHit{
			EpisodeID: summary.EpisodeID,
			EndedAt:   summary.EndedAt,
			Harness:   summary.Harness,
			Scope:     summary.Scope,
			L1:        summary.L1,
			Entries:   entries,
		})
	}

	return SearchPathResult{
		RepositoryID: repoID,
		Path:         normalizedPath,
		Query:        query,
		Hits:         hits,
	}, nil
}

func (s *Service) eligibleEpisodesForPaths(
	ctx context.Context,
	repoID RepositoryID,
	worktreeRoot string,
	paths []string,
	callerKey *ConversationKey,
	callerHeadSHA string,
	limitPerPath int,
) (map[string][]EpisodeSummary, error) {
	var (
		callerConversationID  string
		callerCompactionEpoch int
	)
	if callerKey != nil && validateConversationKey(*callerKey) == nil {
		conv, found, err := s.database.FindConversation(
			ctx, string(callerKey.Harness), callerKey.ExternalID,
		)
		if err != nil {
			return nil, err
		}
		if found {
			callerConversationID = conv.ID
			callerCompactionEpoch = conv.CompactionEpoch
		}
	}

	landedCandidates, err := s.database.LandedEpisodesForPaths(
		ctx, string(repoID), paths, callerConversationID, callerCompactionEpoch, limitPerPath,
	)
	if err != nil {
		return nil, err
	}

	unlandedCandidates, err := s.database.UnlandedCandidatesForPaths(
		ctx, string(repoID), paths, callerConversationID, callerCompactionEpoch,
	)
	if err != nil {
		return nil, err
	}

	// Only load episode_commits if there are unlanded candidates or pending landed candidates
	// needing commit-subject fallback.
	needCommitsSet := make(map[string]bool)
	for _, c := range unlandedCandidates {
		needCommitsSet[c.EpisodeID] = true
	}
	for _, c := range landedCandidates {
		if SummaryStatus(c.SummaryStatus) == SummaryStatusPending {
			needCommitsSet[c.EpisodeID] = true
		}
	}

	var commitsByEpisode map[string][]store.EpisodeCommitRecord
	if len(needCommitsSet) > 0 {
		ids := make([]string, 0, len(needCommitsSet))
		for id := range needCommitsSet {
			ids = append(ids, id)
		}
		commitsByEpisode, err = s.database.CommitsForEpisodesInRepo(ctx, string(repoID), ids)
		if err != nil {
			return nil, err
		}
	}

	// Lazily resolve HEAD and cache ancestry checks ONLY when unlanded committed candidates exist.
	headSHA := strings.TrimSpace(callerHeadSHA)
	headResolved := headSHA != ""
	ancestorCache := make(map[string]bool)
	isBranchAncestor := func(commits []store.EpisodeCommitRecord) bool {
		if len(commits) == 0 {
			return false
		}
		if !headResolved {
			headResolved = true
			if resolvedHead, headErr := gitcmd.HeadSHA(ctx, worktreeRoot); headErr == nil {
				headSHA = resolvedHead
			}
		}
		if headSHA == "" {
			return false
		}
		for _, commit := range commits {
			if cached, ok := ancestorCache[commit.CurrentSHA]; ok {
				if cached {
					return true
				}
				continue
			}
			isAnc, ancErr := gitcmd.IsAncestor(ctx, worktreeRoot, commit.CurrentSHA, headSHA)
			if ancErr != nil {
				isAnc = false
			}
			ancestorCache[commit.CurrentSHA] = isAnc
			if isAnc {
				return true
			}
		}
		return false
	}

	resultByPath := make(map[string][]EpisodeSummary, len(paths))
	seenByPath := make(map[string]map[string]bool, len(paths))
	appendSummary := func(c store.PathEpisodeCandidate, scope VisibilityScope) {
		seen, exists := seenByPath[c.Path]
		if !exists {
			seen = make(map[string]bool)
			seenByPath[c.Path] = seen
		}
		if seen[c.EpisodeID] {
			return
		}
		seen[c.EpisodeID] = true

		l1 := ""
		if c.L1 != nil {
			l1 = *c.L1
		}
		if SummaryStatus(c.SummaryStatus) == SummaryStatusPending && l1 == "" {
			l1 = pendingL1Fallback(commitsByEpisode[c.EpisodeID])
		}

		resultByPath[c.Path] = append(resultByPath[c.Path], EpisodeSummary{
			EpisodeID:     EpisodeID(c.EpisodeID),
			EndedAt:       c.EndedAt,
			Harness:       Harness(c.Harness),
			SummaryStatus: SummaryStatus(c.SummaryStatus),
			Scope:         scope,
			L1:            l1,
		})
	}

	// Tier 3: Landed on default branch (pure SQLite).
	for _, c := range landedCandidates {
		appendSummary(c, ScopeLanded)
	}

	// Tier 2 (branch-local) and Tier 1 (session-live).
	for _, c := range unlandedCandidates {
		commits := commitsByEpisode[c.EpisodeID]
		if len(commits) > 0 {
			if isBranchAncestor(commits) {
				appendSummary(c, ScopeBranch)
			}
			continue
		}
		if callerConversationID != "" && c.ConversationID == callerConversationID {
			appendSummary(c, ScopeSession)
		}
	}

	for path, list := range resultByPath {
		sort.Slice(list, func(i, j int) bool {
			if !list[i].EndedAt.Equal(list[j].EndedAt) {
				return list[i].EndedAt.After(list[j].EndedAt)
			}
			return list[i].EpisodeID > list[j].EpisodeID
		})
		if limitPerPath > 0 && len(list) > limitPerPath {
			list = list[:limitPerPath]
		}
		resultByPath[path] = list
	}
	return resultByPath, nil
}

func normalizeContextPaths(worktreeRoot string, requestedPaths []string) ([]FileContext, map[string]int, error) {
	contexts := make([]FileContext, 0, len(requestedPaths))
	contextIndexByPath := make(map[string]int, len(requestedPaths))
	for _, requestedPath := range requestedPaths {
		path, err := repopath.Normalize(worktreeRoot, requestedPath)
		if err != nil {
			return nil, nil, err
		}
		if _, exists := contextIndexByPath[path]; exists {
			continue
		}
		contextIndexByPath[path] = len(contexts)
		contexts = append(contexts, FileContext{Path: path, Episodes: []EpisodeSummary{}})
	}
	return contexts, contextIndexByPath, nil
}
