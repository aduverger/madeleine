package madeleine

import (
	"context"
	"fmt"
	"strings"

	"github.com/aduverger/madeleine/internal/gitcmd"
	"github.com/aduverger/madeleine/internal/repopath"
	"github.com/aduverger/madeleine/internal/store"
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
		repoID, worktreeRoot, resolveErr := s.resolveReadRepository(ctx, "", root, "")
		if resolveErr != nil {
			return Repository{}, resolveErr
		}
		repo := Repository{ID: repoID, WorktreeRoot: worktreeRoot}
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

func filterCommitsForEpisode(commits []store.EpisodeCommitRecord, episodeID string) []store.EpisodeCommitRecord {
	var filtered []store.EpisodeCommitRecord
	for _, c := range commits {
		if c.EpisodeID == episodeID {
			filtered = append(filtered, c)
		}
	}
	return filtered
}
