package madeleine

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/aduverger/madeleine/internal/gitcmd"
	"github.com/aduverger/madeleine/internal/repopath"
	"github.com/aduverger/madeleine/internal/store"
)

const commitAuthorSkewTolerance = 5 * time.Second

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
}

type boundaryEpisodeInput struct {
	key            ConversationKey
	boundaryCursor string
	startedAt      time.Time
	endedAt        time.Time
	now            time.Time
	entries        []store.EpisodeEntryRecord
	files          []preparedFile
}

type observedWorktree struct {
	repo    resolvedRepository
	newHead string
	fresh   []gitcmd.CommitInfo
}

func (s *Service) ObserveTurn(ctx context.Context, request ObserveTurnRequest) (ObserveTurnResult, error) {
	if err := validateConversationKey(request.ConversationKey); err != nil {
		return ObserveTurnResult{}, wrapError("observe turn", request.ConversationKey.ExternalID, err)
	}
	if request.Slice != nil {
		if err := validateTurnSlice(*request.Slice); err != nil {
			return ObserveTurnResult{}, wrapError("observe turn", request.Slice.BoundaryCursor, err)
		}
	}

	currentHeadByWorktree := make(map[string]string, len(request.Worktrees))
	seenRoots := make(map[string]bool, len(request.Worktrees))
	var (
		observed          []observedWorktree
		totalFreshCommits int
	)

	for _, wt := range request.Worktrees {
		wtRoot := strings.TrimSpace(wt.RepositoryRoot)
		if wtRoot == "" || seenRoots[wtRoot] {
			continue
		}
		seenRoots[wtRoot] = true

		repo, err := s.resolveRepository(ctx, wtRoot, "")
		if err != nil {
			return ObserveTurnResult{}, err
		}
		newHead, headErr := gitcmd.HeadSHA(ctx, repo.worktreeRoot)
		if headErr != nil || newHead == "" {
			continue
		}
		currentHeadByWorktree[wtRoot] = newHead

		prevHead := strings.TrimSpace(wt.PreviousHead)
		if prevHead == "" || prevHead == newHead {
			continue
		}

		commits, logErr := gitcmd.CommitsBetween(ctx, repo.worktreeRoot, prevHead, newHead, 50)
		if logErr != nil {
			commits = nil
		}
		fresh := filterFreshCommits(commits, request.TurnStartedAt)
		totalFreshCommits += len(fresh)
		observed = append(observed, observedWorktree{
			repo:    repo,
			newHead: newHead,
			fresh:   fresh,
		})
	}

	if len(observed) == 0 {
		return ObserveTurnResult{CurrentHeadByWorktree: currentHeadByWorktree}, nil
	}

	if request.Slice != nil && totalFreshCommits > 0 {
		return s.observeTurnCreateEpisode(ctx, request, observed, currentHeadByWorktree)
	}
	return s.observeTurnSyncRebases(ctx, request, observed, currentHeadByWorktree)
}

func (s *Service) RecordCheckpoint(ctx context.Context, request RecordCheckpointRequest) (RecordCheckpointResult, error) {
	if err := validateConversationKey(request.ConversationKey); err != nil {
		return RecordCheckpointResult{}, wrapError("record checkpoint", request.ConversationKey.ExternalID, err)
	}

	var (
		entryRecords []store.EpisodeEntryRecord
		files        []preparedFile
		startedAt    time.Time
		endedAt      time.Time
	)
	now := nowUTC()
	if request.Slice != nil {
		if err := validateTurnSlice(*request.Slice); err != nil {
			return RecordCheckpointResult{}, wrapError("record checkpoint", request.Slice.BoundaryCursor, err)
		}
		var err error
		entryRecords, err = encodeTranscriptEntries(request.Slice.Entries, nil)
		if err != nil {
			return RecordCheckpointResult{}, wrapError("record checkpoint", request.Slice.BoundaryCursor, err)
		}
		files, err = s.prepareEpisodeFiles(ctx, request.Slice.Files)
		if err != nil {
			return RecordCheckpointResult{}, wrapError("record checkpoint", request.Slice.BoundaryCursor, err)
		}
		startedAt, endedAt = normalizeSliceTimes(request.Slice.StartedAt, request.Slice.EndedAt, now)
	}

	var (
		conversationRecord store.ConversationRecord
		episodeRecord      store.EpisodeRecord
		hasEpisode         bool
		created            bool
	)

	err := s.database.WithTransaction(ctx, func(transaction *store.Tx) error {
		if request.Slice != nil {
			var err error
			episodeRecord, created, err = findOrCreateBoundaryEpisode(ctx, transaction, boundaryEpisodeInput{
				key:            request.ConversationKey,
				boundaryCursor: request.Slice.BoundaryCursor,
				startedAt:      startedAt,
				endedAt:        endedAt,
				now:            now,
				entries:        entryRecords,
				files:          files,
			}, nil)
			if err != nil {
				return err
			}
			hasEpisode = true
		}

		convID, err := newConversationID()
		if err != nil {
			return err
		}
		conversationRecord, err = transaction.BumpCompactionEpoch(
			ctx, string(convID), string(request.ConversationKey.Harness),
			request.ConversationKey.ExternalID, now,
		)
		return err
	})
	if err != nil {
		return RecordCheckpointResult{}, wrapError("record checkpoint", request.ConversationKey.ExternalID, err)
	}

	result := RecordCheckpointResult{
		Conversation: conversationFromRecord(conversationRecord),
		Created:      created,
	}
	if hasEpisode {
		labels, err := s.labelsForEpisode(ctx, episodeRecord)
		if err != nil {
			return RecordCheckpointResult{}, wrapError("record checkpoint", request.ConversationKey.ExternalID, err)
		}
		ep := episodeFromRecord(episodeRecord, labels)
		result.Episode = &ep
	}
	return result, nil
}

func (s *Service) observeTurnCreateEpisode(
	ctx context.Context,
	request ObserveTurnRequest,
	observed []observedWorktree,
	currentHeadByWorktree map[string]string,
) (ObserveTurnResult, error) {
	slice := *request.Slice
	files, err := s.prepareEpisodeFiles(ctx, slice.Files)
	if err != nil {
		return ObserveTurnResult{}, wrapError("observe turn", slice.BoundaryCursor, err)
	}
	commits := prepareObservedCommits(ctx, observed)
	entryRecords, err := encodeTranscriptEntries(slice.Entries, commits)
	if err != nil {
		return ObserveTurnResult{}, wrapError("observe turn", slice.BoundaryCursor, err)
	}

	var rebasePlans []preparedRebaseSync
	for _, ow := range observed {
		if len(ow.fresh) > 0 {
			continue
		}
		plan, planErr := s.prepareRebaseSync(ctx, ow.repo, ow.newHead, nil, "")
		if planErr != nil {
			return ObserveTurnResult{}, wrapError("observe turn", slice.BoundaryCursor, planErr)
		}
		if plan != nil {
			rebasePlans = append(rebasePlans, *plan)
		}
	}

	now := nowUTC()
	startedAt, endedAt := normalizeSliceTimes(slice.StartedAt, slice.EndedAt, now)

	var (
		episodeRecord  store.EpisodeRecord
		created        bool
		rebasedCommits int
		linkedEpisodes int
	)

	err = s.database.WithTransaction(ctx, func(transaction *store.Tx) error {
		var saveErr error
		episodeRecord, created, saveErr = findOrCreateBoundaryEpisode(ctx, transaction, boundaryEpisodeInput{
			key:            request.ConversationKey,
			boundaryCursor: slice.BoundaryCursor,
			startedAt:      startedAt,
			endedAt:        endedAt,
			now:            now,
			entries:        entryRecords,
			files:          files,
		}, func(conversation store.ConversationRecord, episodeID string) ([]store.EpisodeCommitRecord, error) {
			records, rebased, linked, err := attachObservedCommitsInTx(ctx, transaction, conversation.ID, episodeID, commits, now)
			rebasedCommits += rebased
			linkedEpisodes += linked
			return records, err
		})
		if saveErr != nil || !created {
			return saveErr
		}

		for _, plan := range rebasePlans {
			updated, linked, syncErr := applyRebaseSync(ctx, transaction, plan, now)
			if syncErr != nil {
				return syncErr
			}
			rebasedCommits += updated
			linkedEpisodes += linked
		}
		return nil
	})
	if err != nil {
		return ObserveTurnResult{}, wrapError("observe turn", slice.BoundaryCursor, err)
	}

	labels, err := s.labelsForEpisode(ctx, episodeRecord)
	if err != nil {
		return ObserveTurnResult{}, wrapError("observe turn", slice.BoundaryCursor, err)
	}
	ep := episodeFromRecord(episodeRecord, labels)
	return ObserveTurnResult{
		Episode:               &ep,
		Created:               created,
		RebasedCommits:        rebasedCommits,
		LinkedEpisodes:        linkedEpisodes,
		CurrentHeadByWorktree: currentHeadByWorktree,
	}, nil
}

func (s *Service) observeTurnSyncRebases(
	ctx context.Context,
	request ObserveTurnRequest,
	observed []observedWorktree,
	currentHeadByWorktree map[string]string,
) (ObserveTurnResult, error) {
	conversationID := ""
	conv, found, err := s.database.FindConversation(
		ctx, string(request.ConversationKey.Harness), request.ConversationKey.ExternalID,
	)
	if err != nil {
		return ObserveTurnResult{}, wrapError("observe turn", request.ConversationKey.ExternalID, err)
	}
	if found {
		conversationID = conv.ID
	}

	var plans []preparedRebaseSync
	for _, ow := range observed {
		plan, planErr := s.prepareRebaseSync(ctx, ow.repo, ow.newHead, ow.fresh, conversationID)
		if planErr != nil {
			return ObserveTurnResult{}, wrapError("observe turn", ow.repo.worktreeRoot, planErr)
		}
		if plan != nil {
			plans = append(plans, *plan)
		}
	}
	if len(plans) == 0 {
		return ObserveTurnResult{CurrentHeadByWorktree: currentHeadByWorktree}, nil
	}

	now := nowUTC()
	var (
		rebasedCommits int
		linkedEpisodes int
	)
	if err := s.database.WithTransaction(ctx, func(transaction *store.Tx) error {
		for _, plan := range plans {
			updated, linked, syncErr := applyRebaseSync(ctx, transaction, plan, now)
			if syncErr != nil {
				return syncErr
			}
			rebasedCommits += updated
			linkedEpisodes += linked
		}
		return nil
	}); err != nil {
		return ObserveTurnResult{}, wrapError("observe turn", request.ConversationKey.ExternalID, err)
	}

	return ObserveTurnResult{
		RebasedCommits:        rebasedCommits,
		LinkedEpisodes:        linkedEpisodes,
		CurrentHeadByWorktree: currentHeadByWorktree,
	}, nil
}

func findOrCreateBoundaryEpisode(
	ctx context.Context,
	transaction *store.Tx,
	input boundaryEpisodeInput,
	buildCommits func(conversation store.ConversationRecord, episodeID string) ([]store.EpisodeCommitRecord, error),
) (store.EpisodeRecord, bool, error) {
	convID, err := newConversationID()
	if err != nil {
		return store.EpisodeRecord{}, false, err
	}
	conversation, err := transaction.UpsertConversation(
		ctx, string(convID), string(input.key.Harness), input.key.ExternalID, input.now,
	)
	if err != nil {
		return store.EpisodeRecord{}, false, err
	}

	existing, found, err := transaction.FindEpisodeByBoundary(ctx, conversation.ID, input.boundaryCursor)
	if err != nil {
		return store.EpisodeRecord{}, false, err
	}
	if found {
		return existing, false, nil
	}

	episodeID, err := newEpisodeID()
	if err != nil {
		return store.EpisodeRecord{}, false, err
	}
	record := store.EpisodeRecord{
		ID:              string(episodeID),
		ConversationID:  conversation.ID,
		Harness:         string(input.key.Harness),
		BoundaryCursor:  input.boundaryCursor,
		CompactionEpoch: conversation.CompactionEpoch,
		SummaryStatus:   string(SummaryStatusPending),
		StartedAt:       input.startedAt,
		EndedAt:         input.endedAt,
		CreatedAt:       input.now,
		EntryCount:      len(input.entries),
	}

	fileRecords := makeEpisodeFileRecords(record.ID, input.files)
	var commitRecords []store.EpisodeCommitRecord
	if buildCommits != nil {
		commitRecords, err = buildCommits(conversation, record.ID)
		if err != nil {
			return store.EpisodeRecord{}, false, err
		}
	}
	if err := transaction.SaveEpisode(ctx, record, input.entries, fileRecords, commitRecords); err != nil {
		return store.EpisodeRecord{}, false, err
	}
	record.Files = fileRecords
	record.Commits = filterCommitsForEpisode(commitRecords, record.ID)
	return record, true, nil
}

func attachObservedCommitsInTx(
	ctx context.Context,
	transaction *store.Tx,
	conversationID, episodeID string,
	commits []preparedCommit,
	now time.Time,
) ([]store.EpisodeCommitRecord, int, int, error) {
	commitRecords := make([]store.EpisodeCommitRecord, 0, len(commits))
	unlandedByRepo := make(map[string][]store.EpisodeCommitRecord)
	var (
		rebasedCommits int
		linkedEpisodes int
	)
	for _, c := range commits {
		unlanded, loaded := unlandedByRepo[c.repositoryID]
		if !loaded {
			var listErr error
			unlanded, listErr = transaction.ListUnlandedCommitsForRepo(ctx, c.repositoryID)
			if listErr != nil {
				return nil, 0, 0, listErr
			}
			unlandedByRepo[c.repositoryID] = unlanded
		}

		matched, err := updateMatchingRebasedCommits(
			ctx, transaction, unlanded, c.sha, c.patchID, c.authorEmail, c.authorDate, c.subject, c.branch,
		)
		if err != nil {
			return nil, 0, 0, err
		}
		rebasedCommits += matched

		commitRecords = append(commitRecords, store.EpisodeCommitRecord{
			RepositoryID: c.repositoryID,
			EpisodeID:    episodeID,
			OriginalSHA:  c.sha,
			CurrentSHA:   c.sha,
			PatchID:      c.patchID,
			AuthorEmail:  c.authorEmail,
			AuthorDate:   c.authorDate,
			Subject:      c.subject,
			Branch:       c.branch,
			ObservedAt:   now,
		})

		if matched == 0 {
			links, err := buildUncommittedLinks(ctx, transaction, conversationID, episodeID, c, now)
			if err != nil {
				return nil, 0, 0, err
			}
			commitRecords = append(commitRecords, links...)
			linkedEpisodes += len(links)
		}
	}
	return commitRecords, rebasedCommits, linkedEpisodes, nil
}

func validateTurnSlice(slice TurnSlice) error {
	if strings.TrimSpace(slice.BoundaryCursor) == "" {
		return fmt.Errorf("%w: boundary_cursor is required", ErrInvalidState)
	}
	if len(slice.Entries) == 0 {
		return fmt.Errorf("%w: entries must not be empty", ErrInvalidState)
	}
	for _, entry := range slice.Entries {
		if err := validateTranscriptEntryInput(entry); err != nil {
			return err
		}
	}
	if len(slice.Files) == 0 {
		return fmt.Errorf("%w: files must not be empty", ErrInvalidState)
	}
	for _, file := range slice.Files {
		if strings.TrimSpace(file.RepositoryRoot) == "" || strings.TrimSpace(file.Path) == "" {
			return fmt.Errorf("%w: file requires repository_root and path", ErrInvalidState)
		}
	}
	return nil
}

func (s *Service) prepareEpisodeFiles(ctx context.Context, inputs []EpisodeFileInput) ([]preparedFile, error) {
	type fileKey struct {
		repoID string
		path   string
	}
	seen := make(map[fileKey]bool, len(inputs))
	files := make([]preparedFile, 0, len(inputs))
	for _, input := range inputs {
		repo, err := s.resolveRepository(ctx, input.RepositoryRoot, "")
		if err != nil {
			return nil, err
		}
		normalized, err := repopath.Normalize(repo.worktreeRoot, input.Path)
		if err != nil {
			return nil, err
		}
		key := fileKey{repoID: repo.id, path: normalized}
		if seen[key] {
			continue
		}
		seen[key] = true
		files = append(files, preparedFile{
			repositoryID: repo.id,
			path:         normalized,
		})
	}
	return files, nil
}

func prepareObservedCommits(ctx context.Context, observed []observedWorktree) []preparedCommit {
	type commitKey struct {
		repoID string
		sha    string
	}
	seen := make(map[commitKey]bool)
	var commits []preparedCommit
	for _, ow := range observed {
		if len(ow.fresh) == 0 {
			continue
		}
		branch, _ := gitcmd.CurrentBranch(ctx, ow.repo.worktreeRoot)
		for _, c := range ow.fresh {
			key := commitKey{repoID: ow.repo.id, sha: c.SHA}
			if seen[key] {
				continue
			}
			seen[key] = true

			patchID, err := gitcmd.PatchID(ctx, ow.repo.worktreeRoot, c.SHA)
			if err != nil {
				patchID = ""
			}
			changedPaths, err := gitcmd.ChangedPaths(ctx, ow.repo.worktreeRoot, c.SHA)
			if err != nil {
				changedPaths = nil
			}
			commits = append(commits, preparedCommit{
				repositoryID: ow.repo.id,
				sha:          c.SHA,
				patchID:      patchID,
				authorEmail:  c.AuthorEmail,
				authorDate:   c.AuthorDate,
				subject:      c.Subject,
				branch:       branch,
				changedPaths: changedPaths,
			})
		}
	}
	return commits
}

func filterFreshCommits(commits []gitcmd.CommitInfo, turnStart time.Time) []gitcmd.CommitInfo {
	if turnStart.IsZero() {
		return commits
	}
	cutoff := turnStart.UTC().Add(-commitAuthorSkewTolerance)
	fresh := make([]gitcmd.CommitInfo, 0, len(commits))
	for _, c := range commits {
		authorTime, hasAuthor := parseCommitTime(c.AuthorDate)
		committerTime, hasCommitter := parseCommitTime(c.CommitterDate)
		if (!hasAuthor && !hasCommitter) ||
			(hasAuthor && !authorTime.Before(cutoff)) ||
			(hasCommitter && !committerTime.Before(cutoff)) {
			fresh = append(fresh, c)
		}
	}
	return fresh
}

func normalizeSliceTimes(started, ended, now time.Time) (time.Time, time.Time) {
	s := started.UTC()
	if s.IsZero() {
		s = now
	}
	e := ended.UTC()
	if e.IsZero() {
		e = now
	}
	if e.Before(s) {
		e = s
	}
	return s, e
}

func makeEpisodeFileRecords(episodeID string, files []preparedFile) []store.EpisodeFileRecord {
	records := make([]store.EpisodeFileRecord, len(files))
	for i, f := range files {
		records[i] = store.EpisodeFileRecord{
			EpisodeID:    episodeID,
			RepositoryID: f.repositoryID,
			Path:         f.path,
		}
	}
	return records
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
