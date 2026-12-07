package madeleine

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aduverger/madeleine/internal/gitcmd"
	"github.com/aduverger/madeleine/internal/repopath"
	"github.com/aduverger/madeleine/internal/store"
)

const (
	maxL1Characters            = 400
	maxMutationErrorCharacters = 1_000
	defaultPendingLimit        = 20
	maxPendingLimit            = 100
	transcriptPageSize         = 50
	transcriptPageMaxJSONBytes = 8 * 1024 * 1024
	transcriptFTSMaxMatches    = 20
	pendingFallbackNoCommits   = "(summary pending)"
)

type preparedCommit struct {
	repositoryID string
	sha          string
	patchID      string
	authorEmail  string
	authorDate   string
	subject      string
	branch       string
	changedPaths []string
}

type preparedFile struct {
	repositoryID string
	path         string
	baseSHA      string
}

func (s *Service) CreateEpisode(ctx context.Context, request CreateEpisodeRequest) (CreateEpisodeResult, error) {
	if err := validateCreateEpisodeRequest(request); err != nil {
		return CreateEpisodeResult{}, wrapError("create Episode", request.BoundaryCursor, err)
	}

	entryRecords, err := encodeTranscriptEntries(request.Entries)
	if err != nil {
		return CreateEpisodeResult{}, wrapError("create Episode", request.BoundaryCursor, err)
	}

	reposByInputRoot := make(map[string]Repository)
	resolveCached := func(root string) (Repository, error) {
		if repo, exists := reposByInputRoot[root]; exists {
			return repo, nil
		}
		repo, resolveErr := s.ResolveRepository(ctx, root)
		if resolveErr != nil {
			return Repository{}, resolveErr
		}
		reposByInputRoot[root] = repo
		return repo, nil
	}

	files, err := prepareEpisodeFiles(request.Files, resolveCached)
	if err != nil {
		return CreateEpisodeResult{}, wrapError("create Episode", request.BoundaryCursor, err)
	}
	commits, err := prepareEpisodeCommits(ctx, request.Commits, resolveCached)
	if err != nil {
		return CreateEpisodeResult{}, wrapError("create Episode", request.BoundaryCursor, err)
	}

	now := nowUTC()
	startedAt := request.StartedAt.UTC()
	if startedAt.IsZero() {
		startedAt = now
	}
	endedAt := request.EndedAt.UTC()
	if endedAt.IsZero() {
		endedAt = now
	}
	if endedAt.Before(startedAt) {
		endedAt = startedAt
	}

	var (
		episodeRecord  store.EpisodeRecord
		created        bool
		rebasedCommits int
		linkedEpisodes int
	)

	err = s.database.WithTransaction(ctx, func(transaction *store.Tx) error {
		convID, err := newConversationID()
		if err != nil {
			return err
		}
		conversation, err := transaction.UpsertConversation(
			ctx, string(convID), string(request.ConversationKey.Harness),
			request.ConversationKey.ExternalID, now,
		)
		if err != nil {
			return err
		}

		existing, found, err := transaction.FindEpisodeByBoundary(ctx, conversation.ID, request.BoundaryCursor)
		if err != nil {
			return err
		}
		if found {
			episodeRecord = existing
			created = false
			return nil
		}

		compactionEpoch := conversation.CompactionEpoch
		if request.CompactionEpoch != nil {
			compactionEpoch = *request.CompactionEpoch
		}

		episodeID, err := newEpisodeID()
		if err != nil {
			return err
		}

		episodeRecord = store.EpisodeRecord{
			ID:              string(episodeID),
			ConversationID:  conversation.ID,
			Harness:         string(request.ConversationKey.Harness),
			ExternalID:      request.ConversationKey.ExternalID,
			BoundaryCursor:  request.BoundaryCursor,
			CompactionEpoch: compactionEpoch,
			SummaryStatus:   string(SummaryStatusPending),
			StartedAt:       startedAt,
			EndedAt:         endedAt,
			CreatedAt:       now,
			EntryCount:      len(entryRecords),
		}

		if err := transaction.InsertEpisode(ctx, episodeRecord); err != nil {
			return err
		}
		if err := transaction.InsertEpisodeEntries(ctx, episodeRecord.ID, entryRecords); err != nil {
			return err
		}

		fileRecords := make([]store.EpisodeFileRecord, len(files))
		for i, f := range files {
			fileRecords[i] = store.EpisodeFileRecord{
				EpisodeID:    episodeRecord.ID,
				RepositoryID: f.repositoryID,
				Path:         f.path,
				BaseSHA:      f.baseSHA,
			}
		}
		if err := transaction.InsertEpisodeFiles(ctx, fileRecords); err != nil {
			return err
		}

		commitRecords := make([]store.EpisodeCommitRecord, 0, len(commits))
		unlandedByRepo := make(map[string][]store.EpisodeCommitRecord)
		for _, c := range commits {
			unlanded, loaded := unlandedByRepo[c.repositoryID]
			if !loaded {
				var listErr error
				unlanded, listErr = transaction.ListUnlandedCommitsForRepo(ctx, c.repositoryID)
				if listErr != nil {
					return listErr
				}
				unlandedByRepo[c.repositoryID] = unlanded
			}

			matched, err := updateMatchingRebasedCommits(
				ctx, transaction, unlanded, c.sha, c.patchID, c.authorEmail, c.authorDate, c.subject, c.branch,
			)
			if err != nil {
				return err
			}
			rebasedCommits += matched

			commitRecords = append(commitRecords, store.EpisodeCommitRecord{
				RepositoryID: c.repositoryID,
				EpisodeID:    episodeRecord.ID,
				OriginalSHA:  c.sha,
				CurrentSHA:   c.sha,
				PatchID:      c.patchID,
				AuthorEmail:  c.authorEmail,
				AuthorDate:   c.authorDate,
				Subject:      c.subject,
				Branch:       c.branch,
				ObservedAt:   now,
			})

			uncommitted, err := transaction.FindUncommittedEpisodesForPaths(
				ctx, conversation.ID, c.repositoryID, c.changedPaths,
			)
			if err != nil {
				return err
			}
			for _, priorEpisode := range uncommitted {
				if priorEpisode.ID == episodeRecord.ID {
					continue
				}
				commitRecords = append(commitRecords, store.EpisodeCommitRecord{
					RepositoryID: c.repositoryID,
					EpisodeID:    priorEpisode.ID,
					OriginalSHA:  c.sha,
					CurrentSHA:   c.sha,
					PatchID:      c.patchID,
					AuthorEmail:  c.authorEmail,
					AuthorDate:   c.authorDate,
					Subject:      c.subject,
					Branch:       c.branch,
					ObservedAt:   now,
				})
				linkedEpisodes++
			}
		}

		if err := transaction.InsertEpisodeCommits(ctx, commitRecords); err != nil {
			return err
		}

		episodeRecord.Files = fileRecords
		episodeRecord.Commits = filterCommitsForEpisode(commitRecords, episodeRecord.ID)
		created = true
		return nil
	})
	if err != nil {
		return CreateEpisodeResult{}, wrapError("create Episode", request.BoundaryCursor, err)
	}

	labels, err := s.labelsForEpisode(ctx, episodeRecord)
	if err != nil {
		return CreateEpisodeResult{}, wrapError("create Episode", request.BoundaryCursor, err)
	}
	return CreateEpisodeResult{
		Episode:        episodeFromRecord(episodeRecord, labels),
		Created:        created,
		RebasedCommits: rebasedCommits,
		LinkedEpisodes: linkedEpisodes,
	}, nil
}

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

func (s *Service) ListPendingEpisodes(ctx context.Context, request ListPendingRequest) ([]PendingEpisode, error) {
	limit := request.Limit
	if limit <= 0 {
		limit = defaultPendingLimit
	}
	if limit > maxPendingLimit {
		limit = maxPendingLimit
	}

	records, err := s.database.ListPendingEpisodes(ctx, limit)
	if err != nil {
		return nil, wrapError("list pending Episodes", "", err)
	}

	repoIDSet := make(map[string]bool)
	for _, rec := range records {
		for _, f := range rec.Episode.Files {
			repoIDSet[f.RepositoryID] = true
		}
		for _, c := range rec.Episode.Commits {
			repoIDSet[c.RepositoryID] = true
		}
	}
	repoIDs := make([]string, 0, len(repoIDSet))
	for id := range repoIDSet {
		repoIDs = append(repoIDs, id)
	}
	labels, err := s.repositoryLabels(ctx, repoIDs)
	if err != nil {
		return nil, wrapError("list pending Episodes", "", err)
	}

	result := make([]PendingEpisode, len(records))
	for i, rec := range records {
		entries, err := decodeTranscriptEntries(rec.Entries)
		if err != nil {
			return nil, wrapError("list pending Episodes", rec.Episode.ID, err)
		}
		result[i] = PendingEpisode{
			Episode: episodeFromRecord(rec.Episode, labels),
			Entries: entries,
		}
	}
	return result, nil
}

func (s *Service) PublishEpisodeSummary(ctx context.Context, request PublishEpisodeRequest) (Episode, error) {
	if strings.TrimSpace(string(request.EpisodeID)) == "" {
		return Episode{}, wrapError("publish Episode summary", "", ErrInvalidState)
	}
	l1, l2, err := validateEpisodeSummaries(request.L1, request.L2)
	if err != nil {
		return Episode{}, wrapError("publish Episode summary", string(request.EpisodeID), err)
	}

	var updatedRecord store.EpisodeRecord
	err = s.database.WithTransaction(ctx, func(transaction *store.Tx) error {
		existing, found, err := transaction.GetEpisodeByID(ctx, string(request.EpisodeID))
		if err != nil {
			return err
		}
		if !found {
			return ErrNotFound
		}

		if SummaryStatus(existing.SummaryStatus) == SummaryStatusPublished {
			existingL1 := ""
			if existing.L1 != nil {
				existingL1 = *existing.L1
			}
			existingL2 := ""
			if existing.L2 != nil {
				existingL2 = *existing.L2
			}
			if existingL1 == l1 && existingL2 == l2 {
				updatedRecord = existing
				return nil
			}
			return fmt.Errorf("%w: Episode was already published with different summaries", ErrConflict)
		}

		now := nowUTC()
		published, err := transaction.PublishEpisodeSummary(ctx, string(request.EpisodeID), l1, l2, now)
		if err != nil {
			return err
		}
		if !published {
			return fmt.Errorf("%w: Episode state changed during publication", ErrConflict)
		}

		existing.SummaryStatus = string(SummaryStatusPublished)
		existing.L1 = &l1
		existing.L2 = &l2
		existing.PublishedAt = &now
		updatedRecord = existing
		return nil
	})
	if err != nil {
		return Episode{}, wrapError("publish Episode summary", string(request.EpisodeID), err)
	}

	labels, err := s.labelsForEpisode(ctx, updatedRecord)
	if err != nil {
		return Episode{}, wrapError("publish Episode summary", string(request.EpisodeID), err)
	}
	return episodeFromRecord(updatedRecord, labels), nil
}

func (s *Service) GetEpisode(ctx context.Context, request EpisodeRequest) (EpisodeDetail, error) {
	if strings.TrimSpace(string(request.EpisodeID)) == "" {
		return EpisodeDetail{}, wrapError("get Episode", "", ErrInvalidState)
	}
	record, found, err := s.database.GetEpisodeDetail(ctx, string(request.EpisodeID))
	if err != nil {
		return EpisodeDetail{}, wrapError("get Episode", string(request.EpisodeID), err)
	}
	if !found {
		return EpisodeDetail{}, wrapError("get Episode", string(request.EpisodeID), ErrNotFound)
	}
	labels, err := s.labelsForEpisode(ctx, record)
	if err != nil {
		return EpisodeDetail{}, wrapError("get Episode", string(request.EpisodeID), err)
	}
	ep := episodeFromRecord(record, labels)
	l1 := ep.L1
	if ep.SummaryStatus == SummaryStatusPending && l1 == "" {
		l1 = pendingL1Fallback(record.Commits)
	}
	return EpisodeDetail{
		EpisodeID:       ep.ID,
		ConversationID:  ep.ConversationID,
		ConversationKey: ep.ConversationKey,
		Harness:         ep.Harness,
		SummaryStatus:   ep.SummaryStatus,
		L1:              l1,
		L2:              ep.L2,
		Files:           ep.Files,
		Commits:         ep.Commits,
		EntryCount:      ep.EntryCount,
		StartedAt:       ep.StartedAt,
		EndedAt:         ep.EndedAt,
	}, nil
}

func (s *Service) GetTranscript(ctx context.Context, request TranscriptRequest) (TranscriptView, error) {
	if strings.TrimSpace(string(request.EpisodeID)) == "" || request.Offset < 0 {
		return TranscriptView{}, wrapError("get Transcript", string(request.EpisodeID), ErrInvalidState)
	}
	episode, found, err := s.database.GetEpisodeDetail(ctx, string(request.EpisodeID))
	if err != nil {
		return TranscriptView{}, wrapError("get Transcript", string(request.EpisodeID), err)
	}
	if !found {
		return TranscriptView{}, wrapError("get Transcript", string(request.EpisodeID), ErrNotFound)
	}

	query := strings.TrimSpace(request.Query)
	if query != "" {
		records, err := s.database.SearchEpisodeEntriesFTS(ctx, episode.ID, query, transcriptFTSMaxMatches)
		if err != nil {
			return TranscriptView{}, wrapError("get Transcript", string(request.EpisodeID), err)
		}
		entries, err := decodeTranscriptEntries(records)
		if err != nil {
			return TranscriptView{}, wrapError("get Transcript", string(request.EpisodeID), err)
		}
		return TranscriptView{
			EpisodeID:  request.EpisodeID,
			Query:      query,
			Entries:    entries,
			TotalCount: episode.EntryCount,
		}, nil
	}

	records, err := s.database.PageEpisodeEntries(ctx, episode.ID, request.Offset, transcriptPageSize+1)
	if err != nil {
		return TranscriptView{}, wrapError("get Transcript", string(request.EpisodeID), err)
	}
	if request.Offset > 0 && len(records) == 0 {
		return TranscriptView{}, wrapError("get Transcript", string(request.EpisodeID), ErrInvalidState)
	}

	var nextRecordOffset *int
	if len(records) > transcriptPageSize {
		nextOffset := records[transcriptPageSize].Position
		nextRecordOffset = &nextOffset
		records = records[:transcriptPageSize]
	}

	entries, err := decodeTranscriptEntries(records)
	if err != nil {
		return TranscriptView{}, wrapError("get Transcript", string(request.EpisodeID), err)
	}
	visibleCount, err := boundedTranscriptEntryCount(entries)
	if err != nil {
		return TranscriptView{}, wrapError("get Transcript", string(request.EpisodeID), err)
	}

	view := TranscriptView{
		EpisodeID:  request.EpisodeID,
		TotalCount: episode.EntryCount,
	}
	if visibleCount < len(entries) {
		nextOffset := records[visibleCount].Position
		view.NextOffset = &nextOffset
		view.Entries = entries[:visibleCount]
	} else {
		view.NextOffset = nextRecordOffset
		view.Entries = entries
	}
	return view, nil
}

func validateCreateEpisodeRequest(request CreateEpisodeRequest) error {
	if err := validateConversationKey(request.ConversationKey); err != nil {
		return err
	}
	if strings.TrimSpace(request.BoundaryCursor) == "" {
		return fmt.Errorf("%w: boundary_cursor is required", ErrInvalidState)
	}
	if request.CompactionEpoch != nil && *request.CompactionEpoch < 0 {
		return fmt.Errorf("%w: compaction_epoch must be non-negative", ErrInvalidState)
	}
	if len(request.Entries) == 0 {
		return fmt.Errorf("%w: entries must not be empty", ErrInvalidState)
	}
	for _, entry := range request.Entries {
		if err := validateTranscriptEntry(entry); err != nil {
			return err
		}
	}
	if len(request.Files) == 0 {
		return fmt.Errorf("%w: files must not be empty", ErrInvalidState)
	}
	for _, file := range request.Files {
		if strings.TrimSpace(file.RepositoryRoot) == "" || strings.TrimSpace(file.Path) == "" {
			return fmt.Errorf("%w: file requires repository_root and path", ErrInvalidState)
		}
	}
	for _, commit := range request.Commits {
		if strings.TrimSpace(commit.RepositoryRoot) == "" || strings.TrimSpace(commit.SHA) == "" {
			return fmt.Errorf("%w: commit requires repository_root and sha", ErrInvalidState)
		}
	}
	return nil
}

func validateEpisodeSummaries(l1, l2 string) (string, string, error) {
	l1 = strings.TrimSpace(l1)
	l2 = strings.TrimSpace(l2)
	if l1 == "" || l2 == "" {
		return "", "", fmt.Errorf("%w: Episode summaries must not be empty", ErrInvalidState)
	}
	if utf8.RuneCountInString(l1) > maxL1Characters {
		return "", "", fmt.Errorf("%w: Episode L1 exceeds %d Unicode characters", ErrInvalidState, maxL1Characters)
	}
	return l1, l2, nil
}

func validateTranscriptEntry(entry TranscriptEntry) error {
	switch entry.Kind {
	case TranscriptEntryUser, TranscriptEntryAssistant, TranscriptEntryBranchSummary:
		if strings.TrimSpace(entry.Text) == "" ||
			entry.Operation != "" || entry.Path != "" || entry.Status != "" || entry.Error != "" || entry.CommitSHA != "" {
			return fmt.Errorf("%w: invalid %s Transcript entry", ErrInvalidState, entry.Kind)
		}
	case TranscriptEntryMutation:
		validOperation := entry.Operation == "edit" || entry.Operation == "write"
		validStatus := entry.Status == "success" || entry.Status == "failure"
		validError := entry.Status == "failure" || entry.Error == ""
		if !validOperation || strings.TrimSpace(entry.Path) == "" || !validStatus || !validError || entry.Text != "" || entry.CommitSHA != "" {
			return fmt.Errorf("%w: invalid mutation Transcript entry", ErrInvalidState)
		}
		if utf8.RuneCountInString(entry.Error) > maxMutationErrorCharacters {
			return fmt.Errorf("%w: mutation error exceeds %d Unicode characters", ErrInvalidState, maxMutationErrorCharacters)
		}
	case TranscriptEntryCommit:
		if strings.TrimSpace(entry.CommitSHA) == "" && strings.TrimSpace(entry.Text) == "" {
			return fmt.Errorf("%w: invalid commit Transcript entry", ErrInvalidState)
		}
		if entry.Operation != "" || entry.Status != "" || entry.Error != "" {
			return fmt.Errorf("%w: invalid commit Transcript entry", ErrInvalidState)
		}
	default:
		return fmt.Errorf("%w: unsupported Transcript entry kind %q", ErrInvalidState, entry.Kind)
	}
	return nil
}

type entryMeta struct {
	Operation string `json:"operation,omitempty"`
	Path      string `json:"path,omitempty"`
	Status    string `json:"status,omitempty"`
	Error     string `json:"error,omitempty"`
	CommitSHA string `json:"commit_sha,omitempty"`
}

func encodeTranscriptEntries(entries []TranscriptEntry) ([]store.EpisodeEntryRecord, error) {
	records := make([]store.EpisodeEntryRecord, len(entries))
	for position, entry := range entries {
		var (
			text string
			meta entryMeta
		)
		switch entry.Kind {
		case TranscriptEntryUser, TranscriptEntryAssistant, TranscriptEntryBranchSummary:
			text = entry.Text
		case TranscriptEntryMutation:
			meta = entryMeta{
				Operation: entry.Operation,
				Path:      entry.Path,
				Status:    entry.Status,
				Error:     entry.Error,
			}
			parts := []string{entry.Operation, entry.Path, entry.Status}
			if entry.Error != "" {
				parts = append(parts, entry.Error)
			}
			text = strings.Join(parts, " ")
		case TranscriptEntryCommit:
			meta = entryMeta{
				CommitSHA: entry.CommitSHA,
				Path:      entry.Path,
			}
			text = entry.Text
		}

		metaJSON := "{}"
		if meta != (entryMeta{}) {
			encoded, err := json.Marshal(meta)
			if err != nil {
				return nil, err
			}
			metaJSON = string(encoded)
		}

		records[position] = store.EpisodeEntryRecord{
			Position: position,
			Kind:     string(entry.Kind),
			Text:     text,
			MetaJSON: metaJSON,
		}
	}
	return records, nil
}

func decodeTranscriptEntries(records []store.EpisodeEntryRecord) ([]TranscriptEntry, error) {
	entries := make([]TranscriptEntry, len(records))
	for i, record := range records {
		var meta entryMeta
		if record.MetaJSON != "" && record.MetaJSON != "{}" {
			if err := json.Unmarshal([]byte(record.MetaJSON), &meta); err != nil {
				return nil, err
			}
		}
		entry := TranscriptEntry{
			Position:  record.Position,
			Kind:      TranscriptEntryKind(record.Kind),
			Operation: meta.Operation,
			Path:      meta.Path,
			Status:    meta.Status,
			Error:     meta.Error,
			CommitSHA: meta.CommitSHA,
			Matched:   record.Matched,
		}
		if entry.Kind != TranscriptEntryMutation {
			entry.Text = record.Text
		}
		if err := validateTranscriptEntry(entry); err != nil {
			return nil, err
		}
		entries[i] = entry
	}
	return entries, nil
}

func boundedTranscriptEntryCount(entries []TranscriptEntry) (int, error) {
	totalBytes := 2
	for index, entry := range entries {
		encoded, err := json.Marshal(entry)
		if err != nil {
			return 0, err
		}
		separatorBytes := 0
		if index > 0 {
			separatorBytes = 1
		}
		if index > 0 && totalBytes+separatorBytes+len(encoded) > transcriptPageMaxJSONBytes {
			return index, nil
		}
		totalBytes += separatorBytes + len(encoded)
	}
	return len(entries), nil
}

func prepareEpisodeFiles(
	inputs []EpisodeFileInput,
	resolve func(string) (Repository, error),
) ([]preparedFile, error) {
	type fileKey struct {
		repoID string
		path   string
	}
	seen := make(map[fileKey]bool, len(inputs))
	files := make([]preparedFile, 0, len(inputs))
	for _, input := range inputs {
		repo, err := resolve(input.RepositoryRoot)
		if err != nil {
			return nil, err
		}
		normalized, err := repopath.Normalize(repo.WorktreeRoot, input.Path)
		if err != nil {
			return nil, err
		}
		key := fileKey{repoID: string(repo.ID), path: normalized}
		if seen[key] {
			continue
		}
		seen[key] = true
		files = append(files, preparedFile{
			repositoryID: string(repo.ID),
			path:         normalized,
			baseSHA:      strings.TrimSpace(input.BaseSHA),
		})
	}
	return files, nil
}

func prepareEpisodeCommits(
	ctx context.Context,
	inputs []EpisodeCommitInput,
	resolve func(string) (Repository, error),
) ([]preparedCommit, error) {
	type commitKey struct {
		repoID string
		sha    string
	}
	seen := make(map[commitKey]bool, len(inputs))
	commits := make([]preparedCommit, 0, len(inputs))
	for _, input := range inputs {
		repo, err := resolve(input.RepositoryRoot)
		if err != nil {
			return nil, err
		}
		meta, err := gitcmd.CommitMetadata(ctx, repo.WorktreeRoot, strings.TrimSpace(input.SHA))
		if err != nil {
			return nil, fmt.Errorf("%w: commit %q not found in repository", ErrInvalidState, input.SHA)
		}
		key := commitKey{repoID: string(repo.ID), sha: meta.SHA}
		if seen[key] {
			continue
		}
		seen[key] = true

		patchID, err := gitcmd.PatchID(ctx, repo.WorktreeRoot, meta.SHA)
		if err != nil {
			patchID = ""
		}
		branch := strings.TrimSpace(input.Branch)
		if branch == "" {
			if currentBranch, branchErr := gitcmd.CurrentBranch(ctx, repo.WorktreeRoot); branchErr == nil {
				branch = currentBranch
			}
		}
		changedPaths, err := gitcmd.ChangedPaths(ctx, repo.WorktreeRoot, meta.SHA)
		if err != nil {
			changedPaths = nil
		}

		commits = append(commits, preparedCommit{
			repositoryID: string(repo.ID),
			sha:          meta.SHA,
			patchID:      patchID,
			authorEmail:  meta.AuthorEmail,
			authorDate:   meta.AuthorDate,
			subject:      meta.Subject,
			branch:       branch,
			changedPaths: changedPaths,
		})
	}
	return commits, nil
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

func filterCommitsForEpisode(commits []store.EpisodeCommitRecord, episodeID string) []store.EpisodeCommitRecord {
	var filtered []store.EpisodeCommitRecord
	for _, c := range commits {
		if c.EpisodeID == episodeID {
			filtered = append(filtered, c)
		}
	}
	return filtered
}

func (s *Service) labelsForEpisode(ctx context.Context, record store.EpisodeRecord) (map[string]string, error) {
	seen := make(map[string]bool)
	for _, f := range record.Files {
		seen[f.RepositoryID] = true
	}
	for _, c := range record.Commits {
		seen[c.RepositoryID] = true
	}
	ids := make([]string, 0, len(seen))
	for id := range seen {
		ids = append(ids, id)
	}
	return s.repositoryLabels(ctx, ids)
}

func episodeFromRecord(record store.EpisodeRecord, labels map[string]string) Episode {
	files := make([]EpisodeFileDetail, len(record.Files))
	for i, f := range record.Files {
		files[i] = EpisodeFileDetail{
			RepositoryID:    RepositoryID(f.RepositoryID),
			RepositoryLabel: labels[f.RepositoryID],
			Path:            f.Path,
			BaseSHA:         f.BaseSHA,
			Landed:          f.Landed,
		}
	}
	commits := make([]EpisodeCommitDetail, len(record.Commits))
	for i, c := range record.Commits {
		landedSHA := ""
		if c.LandedSHA != nil {
			landedSHA = *c.LandedSHA
		}
		commits[i] = EpisodeCommitDetail{
			RepositoryID:    RepositoryID(c.RepositoryID),
			RepositoryLabel: labels[c.RepositoryID],
			OriginalSHA:     c.OriginalSHA,
			CurrentSHA:      c.CurrentSHA,
			Subject:         c.Subject,
			Branch:          c.Branch,
			LandedSHA:       landedSHA,
		}
	}
	l1 := ""
	if record.L1 != nil {
		l1 = *record.L1
	}
	l2 := ""
	if record.L2 != nil {
		l2 = *record.L2
	}
	return Episode{
		ID:             EpisodeID(record.ID),
		ConversationID: ConversationID(record.ConversationID),
		ConversationKey: ConversationKey{
			Harness:    Harness(record.Harness),
			ExternalID: record.ExternalID,
		},
		Harness:         Harness(record.Harness),
		BoundaryCursor:  record.BoundaryCursor,
		CompactionEpoch: record.CompactionEpoch,
		SummaryStatus:   SummaryStatus(record.SummaryStatus),
		L1:              l1,
		L2:              l2,
		Files:           files,
		Commits:         commits,
		EntryCount:      record.EntryCount,
		StartedAt:       record.StartedAt,
		EndedAt:         record.EndedAt,
		CreatedAt:       record.CreatedAt,
		PublishedAt:     record.PublishedAt,
	}
}

func pendingL1Fallback(commits []store.EpisodeCommitRecord) string {
	seen := make(map[string]bool)
	var subjects []string
	for _, c := range commits {
		subj := strings.TrimSpace(c.Subject)
		if subj == "" || seen[subj] {
			continue
		}
		seen[subj] = true
		subjects = append(subjects, subj)
	}
	if len(subjects) == 0 {
		return pendingFallbackNoCommits
	}
	combined := strings.Join(subjects, "; ")
	runes := []rune(combined)
	if len(runes) > maxL1Characters {
		return string(runes[:maxL1Characters-1]) + "…"
	}
	return combined
}
