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
	baseContextEpisodes     = 5
	maxContextEpisodes      = 7
	reservedSalientEpisodes = 4
	reservedRecentEpisodes  = 3
	pathSearchMaxHits       = 15
	historyPageSize         = 20
)

func (s *Service) ContextForPath(ctx context.Context, request ContextRequest) (FileContext, error) {
	if strings.TrimSpace(request.Path) == "" {
		return FileContext{}, wrapError("get context for path", "", ErrInvalidState)
	}

	repo, err := s.resolveRepository(ctx, request.RepositoryRoot, request.Path)
	if err != nil {
		return FileContext{}, err
	}

	normalizedPath, err := repopath.Normalize(repo.worktreeRoot, request.Path)
	if err != nil {
		return FileContext{}, err
	}

	eligible, err := s.eligibleEpisodes(
		ctx, repo.id, repo.worktreeRoot, normalizedPath, request.ConversationKey,
	)
	if err != nil {
		return FileContext{}, wrapError("get context for path", normalizedPath, err)
	}

	summaries := selectContextEpisodes(eligible)
	hiddenCount := len(eligible) - len(summaries)

	if len(request.ExcludeEpisodeIDs) > 0 && len(summaries) > 0 {
		excluded := make(map[EpisodeID]bool, len(request.ExcludeEpisodeIDs))
		for _, id := range request.ExcludeEpisodeIDs {
			excluded[id] = true
		}
		filtered := make([]EpisodeSummary, 0, len(summaries))
		for _, ep := range summaries {
			if !excluded[ep.EpisodeID] {
				filtered = append(filtered, ep)
			}
		}
		summaries = filtered
	}
	if summaries == nil {
		summaries = []EpisodeSummary{}
	}

	return FileContext{
		Path:        normalizedPath,
		Episodes:    summaries,
		HiddenCount: hiddenCount,
	}, nil
}

func selectContextEpisodes(eligible []EpisodeSummary) []EpisodeSummary {
	if len(eligible) == 0 {
		return []EpisodeSummary{}
	}

	var (
		salient       []EpisodeSummary
		recentChanges []EpisodeSummary
		routine       []EpisodeSummary
	)
	for _, ep := range eligible {
		switch ep.Category {
		case CategoryIncident, CategoryDecision:
			salient = append(salient, ep)
		case CategoryRoutine:
			routine = append(routine, ep)
		default:
			recentChanges = append(recentChanges, ep)
		}
	}

	salientTake := min(len(salient), reservedSalientEpisodes)
	recentTake := min(len(recentChanges), reservedRecentEpisodes)

	selected := make([]EpisodeSummary, 0, min(len(eligible), maxContextEpisodes))
	selected = append(selected, salient[:salientTake]...)
	selected = append(selected, recentChanges[:recentTake]...)

	if len(selected) < maxContextEpisodes && salientTake < len(salient) {
		extra := min(len(salient)-salientTake, maxContextEpisodes-len(selected))
		selected = append(selected, salient[salientTake:salientTake+extra]...)
	}
	if len(selected) < baseContextEpisodes && recentTake < len(recentChanges) {
		extra := min(len(recentChanges)-recentTake, baseContextEpisodes-len(selected))
		selected = append(selected, recentChanges[recentTake:recentTake+extra]...)
	}
	if len(selected) < baseContextEpisodes && len(routine) > 0 {
		extra := min(len(routine), baseContextEpisodes-len(selected))
		selected = append(selected, routine[:extra]...)
	}

	sortEpisodeSummariesNewestFirst(selected)
	return selected
}

func sortEpisodeSummariesNewestFirst(episodes []EpisodeSummary) {
	sort.Slice(episodes, func(i, j int) bool {
		if !episodes[i].EndedAt.Equal(episodes[j].EndedAt) {
			return episodes[i].EndedAt.After(episodes[j].EndedAt)
		}
		return episodes[i].EpisodeID > episodes[j].EpisodeID
	})
}

func (s *Service) HistoryEpisodes(ctx context.Context, request HistoryRequest) (HistoryResult, error) {
	rawPath := strings.TrimSpace(request.Path)
	repoRoot := strings.TrimSpace(request.RepositoryRoot)
	if request.Offset < 0 || (rawPath == "" && repoRoot == "") {
		return HistoryResult{}, wrapError("list history", request.Path, ErrInvalidState)
	}

	repo, normalizedPath, repoLabel, err := s.resolveOptionalPathScope(ctx, "list history", repoRoot, rawPath)
	if err != nil {
		return HistoryResult{}, err
	}

	eligible, err := s.eligibleEpisodes(
		ctx, repo.id, repo.worktreeRoot, normalizedPath, request.ConversationKey,
	)
	if err != nil {
		return HistoryResult{}, wrapError("list history", normalizedPath, err)
	}

	total := len(eligible)
	if request.Offset > 0 && request.Offset >= total {
		return HistoryResult{}, wrapError("list history", normalizedPath, ErrInvalidState)
	}
	if total == 0 {
		return HistoryResult{
			RepositoryLabel: repoLabel,
			Path:            normalizedPath,
			Episodes:        []EpisodeSummary{},
			TotalCount:      0,
		}, nil
	}

	end := min(request.Offset+historyPageSize, total)
	var nextOffset *int
	if end < total {
		next := end
		nextOffset = &next
	}
	episodes := make([]EpisodeSummary, end-request.Offset)
	copy(episodes, eligible[request.Offset:end])

	return HistoryResult{
		RepositoryLabel: repoLabel,
		Path:            normalizedPath,
		Episodes:        episodes,
		NextOffset:      nextOffset,
		TotalCount:      total,
	}, nil
}

func (s *Service) SearchEpisodes(ctx context.Context, request SearchRequest) (SearchResult, error) {
	query := strings.TrimSpace(request.Query)
	rawPath := strings.TrimSpace(request.Path)
	repoRoot := strings.TrimSpace(request.RepositoryRoot)
	if query == "" || (rawPath == "" && repoRoot == "") {
		return SearchResult{}, wrapError("search episodes", request.Path, ErrInvalidState)
	}

	repo, normalizedPath, repoLabel, err := s.resolveOptionalPathScope(ctx, "search episodes", repoRoot, rawPath)
	if err != nil {
		return SearchResult{}, err
	}

	eligible, err := s.eligibleEpisodes(
		ctx, repo.id, repo.worktreeRoot, normalizedPath, request.ConversationKey,
	)
	if err != nil {
		return SearchResult{}, wrapError("search episodes", normalizedPath, err)
	}

	if len(eligible) == 0 {
		return SearchResult{
			RepositoryLabel: repoLabel,
			Path:            normalizedPath,
			Query:           query,
			Hits:            []SearchHit{},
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
		return SearchResult{}, wrapError("search episodes", normalizedPath, err)
	}

	hits := make([]SearchHit, 0, len(hitRecords))
	for _, rec := range hitRecords {
		entries, err := decodeTranscriptEntries(rec.Entries)
		if err != nil {
			return SearchResult{}, wrapError("search episodes", rec.EpisodeID, err)
		}
		summary := summaryByEpisodeID[rec.EpisodeID]
		hits = append(hits, SearchHit{
			EpisodeID:      summary.EpisodeID,
			EndedAt:        summary.EndedAt,
			Harness:        summary.Harness,
			Scope:          summary.Scope,
			L1:             summary.L1,
			SummarySnippet: rec.SummarySnippet,
			Entries:        entries,
		})
	}

	return SearchResult{
		RepositoryLabel: repoLabel,
		Path:            normalizedPath,
		Query:           query,
		Hits:            hits,
	}, nil
}

func (s *Service) resolveOptionalPathScope(
	ctx context.Context,
	operation, repoRoot, rawPath string,
) (resolvedRepository, string, string, error) {
	repo, err := s.resolveRepository(ctx, repoRoot, rawPath)
	if err != nil {
		return resolvedRepository{}, "", "", err
	}
	var normalizedPath string
	if rawPath != "" {
		normalizedPath, err = repopath.Normalize(repo.worktreeRoot, rawPath)
		if err != nil {
			return resolvedRepository{}, "", "", err
		}
	}
	labels, err := s.repositoryLabels(ctx, []string{repo.id})
	if err != nil {
		return resolvedRepository{}, "", "", wrapError(operation, normalizedPath, err)
	}
	return repo, normalizedPath, labels[repo.id], nil
}

func (s *Service) eligibleEpisodes(
	ctx context.Context,
	repoID, worktreeRoot, path string,
	callerKey *ConversationKey,
) ([]EpisodeSummary, error) {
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

	var (
		landedCandidates   []store.PathEpisodeCandidate
		unlandedCandidates []store.PathEpisodeCandidate
		err                error
	)
	if path != "" {
		landedCandidates, err = s.database.LandedEpisodesForPath(
			ctx, repoID, path, callerConversationID, callerCompactionEpoch,
		)
		if err != nil {
			return nil, err
		}
		unlandedCandidates, err = s.database.UnlandedCandidatesForPath(
			ctx, repoID, path, callerConversationID, callerCompactionEpoch,
		)
		if err != nil {
			return nil, err
		}
	} else {
		landedCandidates, err = s.database.LandedEpisodesForRepo(
			ctx, repoID, callerConversationID, callerCompactionEpoch,
		)
		if err != nil {
			return nil, err
		}
		unlandedCandidates, err = s.database.UnlandedCandidatesForRepo(
			ctx, repoID, callerConversationID, callerCompactionEpoch,
		)
		if err != nil {
			return nil, err
		}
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
		commitsByEpisode, err = s.database.CommitsForEpisodesInRepo(ctx, repoID, ids)
		if err != nil {
			return nil, err
		}
	}

	// Lazily resolve HEAD and cache ancestry checks ONLY when unlanded committed candidates exist.
	headSHA := ""
	headResolved := false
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

	var result []EpisodeSummary
	seen := make(map[string]bool)
	appendSummary := func(c store.PathEpisodeCandidate, scope VisibilityScope) {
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

		result = append(result, EpisodeSummary{
			EpisodeID:     EpisodeID(c.EpisodeID),
			EndedAt:       c.EndedAt,
			Harness:       Harness(c.Harness),
			SummaryStatus: SummaryStatus(c.SummaryStatus),
			Category:      normalizeStoredCategory(c.Category),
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

	sortEpisodeSummariesNewestFirst(result)
	return result, nil
}
