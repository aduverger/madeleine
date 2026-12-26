package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

const selectEpisodeQuery = `
	SELECT e.id, e.conversation_id, c.harness, e.boundary_cursor,
	       e.compaction_epoch, e.summary_status, e.category, e.l1, e.l2,
	       e.started_at, e.ended_at, e.created_at, e.published_at
	FROM episodes e
	JOIN conversations c ON c.id = e.conversation_id`

func (tx *Tx) FindEpisodeByBoundary(ctx context.Context, conversationID, boundaryCursor string) (EpisodeRecord, bool, error) {
	return loadEpisodeByQuery(ctx, tx.tx,
		selectEpisodeQuery+" WHERE e.conversation_id = ? AND e.boundary_cursor = ?",
		conversationID, boundaryCursor,
	)
}

func (db *DB) GetEpisode(ctx context.Context, episodeID string) (EpisodeRecord, bool, error) {
	return loadEpisodeByQuery(ctx, db.db, selectEpisodeQuery+" WHERE e.id = ?", episodeID)
}

func (tx *Tx) GetEpisode(ctx context.Context, episodeID string) (EpisodeRecord, bool, error) {
	return loadEpisodeByQuery(ctx, tx.tx, selectEpisodeQuery+" WHERE e.id = ?", episodeID)
}

func (tx *Tx) SaveEpisode(
	ctx context.Context,
	record EpisodeRecord,
	entries []EpisodeEntryRecord,
	files []EpisodeFileRecord,
	commits []EpisodeCommitRecord,
) error {
	category := record.Category
	if category == "" {
		category = "change"
	}
	if _, err := tx.tx.ExecContext(ctx, `
		INSERT INTO episodes(
			id, conversation_id, boundary_cursor, compaction_epoch,
			summary_status, category, l1, l2, started_at, ended_at, created_at, published_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		record.ID, record.ConversationID, record.BoundaryCursor,
		record.CompactionEpoch, record.SummaryStatus, category, nullableString(record.L1),
		nullableString(record.L2), timestamp(record.StartedAt), timestamp(record.EndedAt),
		timestamp(record.CreatedAt), nullableTimestamp(record.PublishedAt),
	); err != nil {
		return err
	}
	for _, entry := range entries {
		metaJSON := entry.MetaJSON
		if metaJSON == "" {
			metaJSON = "{}"
		}
		if _, err := tx.tx.ExecContext(ctx, `
			INSERT INTO episode_entries(episode_id, position, kind, text, meta_json)
			VALUES (?, ?, ?, ?, ?)`,
			record.ID, entry.Position, entry.Kind, entry.Text, metaJSON,
		); err != nil {
			return err
		}
	}
	for _, file := range files {
		landed := 0
		if file.Landed {
			landed = 1
		}
		if _, err := tx.tx.ExecContext(ctx, `
			INSERT INTO episode_files(episode_id, repository_id, path, landed)
			VALUES (?, ?, ?, ?)`,
			file.EpisodeID, file.RepositoryID, file.Path, landed,
		); err != nil {
			return err
		}
	}
	return tx.InsertEpisodeCommits(ctx, commits)
}

func (tx *Tx) InsertEpisodeCommits(ctx context.Context, commits []EpisodeCommitRecord) error {
	for _, commit := range commits {
		if _, err := tx.tx.ExecContext(ctx, `
			INSERT OR IGNORE INTO episode_commits(
				repository_id, episode_id, original_sha, current_sha, patch_id,
				author_email, author_date, subject, branch, landed_sha, last_checked_at, observed_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			commit.RepositoryID, commit.EpisodeID, commit.OriginalSHA, commit.CurrentSHA,
			commit.PatchID, commit.AuthorEmail, commit.AuthorDate, commit.Subject,
			commit.Branch, nullableString(commit.LandedSHA),
			nullableTimestamp(commit.LastCheckedAt), timestamp(commit.ObservedAt),
		); err != nil {
			return err
		}
	}
	return nil
}

type UncommittedEpisodeRecord struct {
	ID        string
	StartedAt time.Time
}

func (db *DB) ListConversationBoundaries(ctx context.Context, harness, externalID string) ([]string, error) {
	rows, err := db.db.QueryContext(ctx, `
		SELECT e.boundary_cursor
		FROM episodes e
		JOIN conversations c ON c.id = e.conversation_id
		WHERE c.harness = ? AND c.external_id = ?
		ORDER BY e.created_at ASC, e.id ASC`,
		harness, externalID,
	)
	if err != nil {
		return nil, wrapSQLiteError(err)
	}
	defer rows.Close()

	var cursors []string
	for rows.Next() {
		var cursor string
		if err := rows.Scan(&cursor); err != nil {
			return nil, wrapSQLiteError(err)
		}
		cursors = append(cursors, cursor)
	}
	return cursors, wrapSQLiteError(rows.Err())
}

func (tx *Tx) FindUncommittedEpisodesForPaths(
	ctx context.Context,
	conversationID, repositoryID string,
	paths []string,
) ([]UncommittedEpisodeRecord, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	args := make([]any, 0, len(paths)+3)
	args = append(args, conversationID, repositoryID, repositoryID)
	for _, path := range paths {
		args = append(args, path)
	}
	//nolint:gosec // placeholders are static question marks
	query := `
		SELECT DISTINCT f.episode_id, e.started_at
		FROM episode_files f
		JOIN episodes e ON e.id = f.episode_id
		WHERE e.conversation_id = ?
		  AND f.repository_id = ?
		  AND f.landed = 0
		  AND NOT EXISTS (
			SELECT 1 FROM episode_commits c
			WHERE c.episode_id = f.episode_id AND c.repository_id = ?
		  )
		  AND f.path IN (` + placeholders(len(paths)) + `)
		ORDER BY f.episode_id ASC`
	rows, err := tx.tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var episodes []UncommittedEpisodeRecord
	for rows.Next() {
		var (
			rec       UncommittedEpisodeRecord
			startedAt string
		)
		if err := rows.Scan(&rec.ID, &startedAt); err != nil {
			return nil, err
		}
		var parseErr error
		rec.StartedAt, parseErr = parseTimestamp(startedAt)
		if parseErr != nil {
			return nil, parseErr
		}
		episodes = append(episodes, rec)
	}
	return episodes, rows.Err()
}

const listUnlandedCommitsForRepoQuery = `
	SELECT id, repository_id, episode_id, original_sha, current_sha, patch_id,
	       author_email, author_date, subject, branch, landed_sha, last_checked_at, observed_at
	FROM episode_commits
	WHERE repository_id = ? AND landed_sha IS NULL
	ORDER BY observed_at ASC, id ASC`

func (db *DB) ListUnlandedCommitsForRepo(ctx context.Context, repositoryID string) ([]EpisodeCommitRecord, error) {
	return queryEpisodeCommits(ctx, db.db, listUnlandedCommitsForRepoQuery, repositoryID)
}

func (tx *Tx) ListUnlandedCommitsForRepo(ctx context.Context, repositoryID string) ([]EpisodeCommitRecord, error) {
	return queryEpisodeCommits(ctx, tx.tx, listUnlandedCommitsForRepoQuery, repositoryID)
}

func (db *DB) ListUnlandedCommitsBatch(ctx context.Context, repositoryID string, limit int) ([]EpisodeCommitRecord, error) {
	return queryEpisodeCommits(ctx, db.db, `
		SELECT id, repository_id, episode_id, original_sha, current_sha, patch_id,
		       author_email, author_date, subject, branch, landed_sha, last_checked_at, observed_at
		FROM episode_commits
		WHERE repository_id = ? AND landed_sha IS NULL
		ORDER BY last_checked_at IS NOT NULL ASC, last_checked_at ASC, observed_at ASC, id ASC
		LIMIT ?`,
		repositoryID, limit,
	)
}

func (tx *Tx) UpdateCommitCurrentSHA(ctx context.Context, commitID int64, newSHA, newPatchID, newBranch string) error {
	_, err := tx.tx.ExecContext(ctx, `
		UPDATE episode_commits
		SET current_sha = ?,
		    patch_id = CASE WHEN ? != '' THEN ? ELSE patch_id END,
		    branch = CASE WHEN ? != '' THEN ? ELSE branch END
		WHERE id = ?`,
		newSHA, newPatchID, newPatchID, newBranch, newBranch, commitID,
	)
	return err
}

func (tx *Tx) MarkCommitChecked(ctx context.Context, commitID int64, checkedAt time.Time) error {
	_, err := tx.tx.ExecContext(ctx,
		"UPDATE episode_commits SET last_checked_at = ? WHERE id = ?",
		timestamp(checkedAt), commitID,
	)
	return err
}

func (tx *Tx) MarkCommitLanded(
	ctx context.Context,
	commitID int64,
	episodeID, repositoryID, landedSHA string,
	changedPaths []string,
	checkedAt time.Time,
) error {
	if _, err := tx.tx.ExecContext(ctx, `
		UPDATE episode_commits
		SET landed_sha = ?, last_checked_at = ?
		WHERE id = ?`,
		landedSHA, timestamp(checkedAt), commitID,
	); err != nil {
		return err
	}
	if len(changedPaths) == 0 {
		return nil
	}
	args := make([]any, 0, len(changedPaths)+2)
	args = append(args, episodeID, repositoryID)
	for _, path := range changedPaths {
		args = append(args, path)
	}
	//nolint:gosec // placeholders are static question marks
	query := `
		UPDATE episode_files
		SET landed = 1
		WHERE episode_id = ? AND repository_id = ? AND path IN (` + placeholders(len(changedPaths)) + `)`
	_, err := tx.tx.ExecContext(ctx, query, args...)
	return err
}

func (tx *Tx) FoldLandedEpisodes(ctx context.Context, repositoryID, landedSHA, newEpisodeID string) (bool, error) {
	episodes, err := listEpisodesByLandedSHA(ctx, tx.tx, repositoryID, landedSHA)
	if err != nil || len(episodes) <= 1 {
		return false, err
	}

	latest := episodes[0]
	minStartedAt := episodes[0].StartedAt
	maxEndedAt := episodes[0].EndedAt
	var (
		fallbackL1 string
		priorL2s   []string
	)
	episodeIDs := make([]string, len(episodes))
	for i, ep := range episodes {
		episodeIDs[i] = ep.ID
		if ep.StartedAt.Before(minStartedAt) {
			minStartedAt = ep.StartedAt
		}
		if ep.EndedAt.After(maxEndedAt) {
			maxEndedAt = ep.EndedAt
		}
		if ep.EndedAt.After(latest.EndedAt) || (ep.EndedAt.Equal(latest.EndedAt) && ep.ID > latest.ID) {
			latest = ep
		}
		if fallbackL1 == "" && ep.L1 != nil {
			if trimmed := strings.TrimSpace(*ep.L1); trimmed != "" {
				fallbackL1 = trimmed
			}
		}
		if ep.L2 != nil {
			if trimmed := strings.TrimSpace(*ep.L2); trimmed != "" {
				priorL2s = append(priorL2s, trimmed)
			}
		}
	}

	entriesByEpisode, err := loadEpisodeEntriesBatch(ctx, tx.tx, episodeIDs)
	if err != nil {
		return false, err
	}
	filesByEpisode, err := loadEpisodeFilesBatch(ctx, tx.tx, episodeIDs)
	if err != nil {
		return false, err
	}
	commitsByEpisode, err := loadEpisodeCommitsBatch(ctx, tx.tx, episodeIDs)
	if err != nil {
		return false, err
	}

	mergedEntries := mergeFoldedEntries(episodes, entriesByEpisode)
	mergedFiles := mergeFoldedFiles(newEpisodeID, episodes, filesByEpisode)
	mergedCommits := mergeFoldedCommits(newEpisodeID, episodes, commitsByEpisode)

	args := make([]any, len(episodeIDs))
	for i, id := range episodeIDs {
		args[i] = id
	}
	//nolint:gosec // placeholders are static question marks
	if _, err := tx.tx.ExecContext(ctx,
		"DELETE FROM episodes WHERE id IN ("+placeholders(len(episodeIDs))+")",
		args...,
	); err != nil {
		return false, err
	}

	var l1Ptr *string
	if fallbackL1 != "" {
		l1Ptr = &fallbackL1
	}
	var l2Ptr *string
	if len(priorL2s) > 0 {
		combined := strings.Join(priorL2s, "\n\n---\n\n")
		l2Ptr = &combined
	}

	foldedRecord := EpisodeRecord{
		ID:              newEpisodeID,
		ConversationID:  latest.ConversationID,
		Harness:         latest.Harness,
		BoundaryCursor:  latest.BoundaryCursor,
		CompactionEpoch: latest.CompactionEpoch,
		SummaryStatus:   "pending",
		Category:        highestSalienceCategory(episodes),
		L1:              l1Ptr,
		L2:              l2Ptr,
		StartedAt:       minStartedAt,
		EndedAt:         maxEndedAt,
		CreatedAt:       latest.CreatedAt,
		EntryCount:      len(mergedEntries),
	}
	if err := tx.SaveEpisode(ctx, foldedRecord, mergedEntries, mergedFiles, mergedCommits); err != nil {
		return false, err
	}
	return true, nil
}

func highestSalienceCategory(episodes []EpisodeRecord) string {
	best := "change"
	bestRank := -1
	for _, ep := range episodes {
		cat := ep.Category
		if cat == "" {
			cat = "change"
		}
		rank := categorySalienceRank(cat)
		if rank > bestRank {
			bestRank = rank
			best = cat
		}
	}
	return best
}

func categorySalienceRank(category string) int {
	switch category {
	case "incident":
		return 3
	case "decision":
		return 2
	case "routine":
		return 0
	default:
		return 1
	}
}

func mergeFoldedEntries(
	episodes []EpisodeRecord,
	entriesByEpisode map[string][]EpisodeEntryRecord,
) []EpisodeEntryRecord {
	var merged []EpisodeEntryRecord
	for _, ep := range episodes {
		for _, entry := range entriesByEpisode[ep.ID] {
			entry.Position = len(merged)
			merged = append(merged, entry)
		}
	}
	return merged
}

func mergeFoldedFiles(
	newEpisodeID string,
	episodes []EpisodeRecord,
	filesByEpisode map[string][]EpisodeFileRecord,
) []EpisodeFileRecord {
	type fileKey struct {
		repositoryID string
		path         string
	}
	indexByKey := make(map[fileKey]int)
	var merged []EpisodeFileRecord
	for _, ep := range episodes {
		for _, file := range filesByEpisode[ep.ID] {
			key := fileKey{repositoryID: file.RepositoryID, path: file.Path}
			if idx, exists := indexByKey[key]; exists {
				if file.Landed {
					merged[idx].Landed = true
				}
				continue
			}
			indexByKey[key] = len(merged)
			file.EpisodeID = newEpisodeID
			merged = append(merged, file)
		}
	}
	return merged
}

func mergeFoldedCommits(
	newEpisodeID string,
	episodes []EpisodeRecord,
	commitsByEpisode map[string][]EpisodeCommitRecord,
) []EpisodeCommitRecord {
	type commitKey struct {
		repositoryID string
		originalSHA  string
	}
	indexByKey := make(map[commitKey]int)
	var merged []EpisodeCommitRecord
	for _, ep := range episodes {
		for _, commit := range commitsByEpisode[ep.ID] {
			key := commitKey{repositoryID: commit.RepositoryID, originalSHA: commit.OriginalSHA}
			if idx, exists := indexByKey[key]; exists {
				if merged[idx].LandedSHA == nil && commit.LandedSHA != nil {
					merged[idx].LandedSHA = commit.LandedSHA
				}
				if merged[idx].LastCheckedAt == nil && commit.LastCheckedAt != nil {
					merged[idx].LastCheckedAt = commit.LastCheckedAt
				}
				continue
			}
			indexByKey[key] = len(merged)
			commit.EpisodeID = newEpisodeID
			merged = append(merged, commit)
		}
	}
	return merged
}

func listEpisodesByLandedSHA(ctx context.Context, q querier, repositoryID, landedSHA string) ([]EpisodeRecord, error) {
	rows, err := q.QueryContext(ctx,
		selectEpisodeQuery+`
		WHERE EXISTS (
			SELECT 1 FROM episode_commits ec
			WHERE ec.episode_id = e.id AND ec.repository_id = ? AND ec.landed_sha = ?
		)
		ORDER BY e.started_at ASC, e.ended_at ASC, e.id ASC`,
		repositoryID, landedSHA,
	)
	if err != nil {
		return nil, wrapSQLiteError(err)
	}
	defer rows.Close()

	var episodes []EpisodeRecord
	for rows.Next() {
		record, err := scanEpisodeRow(rows)
		if err != nil {
			return nil, wrapSQLiteError(err)
		}
		episodes = append(episodes, record)
	}
	return episodes, wrapSQLiteError(rows.Err())
}

func (tx *Tx) PublishEpisodeSummary(
	ctx context.Context,
	episodeID, l1, l2, category string,
	publishedAt time.Time,
) (bool, error) {
	result, err := tx.tx.ExecContext(ctx, `
		UPDATE episodes
		SET l1 = ?, l2 = ?, category = ?, summary_status = 'published', published_at = ?
		WHERE id = ? AND summary_status = 'pending'`,
		l1, l2, category, timestamp(publishedAt), episodeID,
	)
	if err != nil {
		return false, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	return affected == 1, nil
}

func (db *DB) ListPendingEpisodes(ctx context.Context, limit int) ([]PendingEpisodeRecord, error) {
	rows, err := db.db.QueryContext(ctx,
		selectEpisodeQuery+" WHERE e.summary_status = 'pending' ORDER BY e.created_at ASC, e.id ASC LIMIT ?",
		limit,
	)
	if err != nil {
		return nil, wrapSQLiteError(err)
	}
	defer rows.Close()

	var episodes []EpisodeRecord
	for rows.Next() {
		record, err := scanEpisodeRow(rows)
		if err != nil {
			return nil, wrapSQLiteError(err)
		}
		episodes = append(episodes, record)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapSQLiteError(err)
	}
	if len(episodes) == 0 {
		return []PendingEpisodeRecord{}, nil
	}

	episodeIDs := make([]string, len(episodes))
	for i, ep := range episodes {
		episodeIDs[i] = ep.ID
	}

	filesByEpisode, err := loadEpisodeFilesBatch(ctx, db.db, episodeIDs)
	if err != nil {
		return nil, err
	}
	commitsByEpisode, err := loadEpisodeCommitsBatch(ctx, db.db, episodeIDs)
	if err != nil {
		return nil, err
	}
	entriesByEpisode, err := loadEpisodeEntriesBatch(ctx, db.db, episodeIDs)
	if err != nil {
		return nil, err
	}

	pending := make([]PendingEpisodeRecord, len(episodes))
	for i, ep := range episodes {
		ep.Files = filesByEpisode[ep.ID]
		ep.Commits = commitsByEpisode[ep.ID]
		entries := entriesByEpisode[ep.ID]
		ep.EntryCount = len(entries)
		pending[i] = PendingEpisodeRecord{
			Episode: ep,
			Entries: entries,
		}
	}
	return pending, nil
}

func (db *DB) StatusSummary(ctx context.Context) (StatusSummaryRecord, error) {
	var summary StatusSummaryRecord
	err := db.db.QueryRowContext(ctx, `
		SELECT
			(SELECT COUNT(*) FROM repositories),
			(SELECT COUNT(*) FROM conversations),
			(SELECT COUNT(*) FROM episodes WHERE summary_status = 'published'),
			(SELECT COUNT(*) FROM episodes WHERE summary_status = 'pending'),
			(SELECT COUNT(*) FROM episode_commits WHERE landed_sha IS NOT NULL),
			(SELECT COUNT(*) FROM episode_commits WHERE landed_sha IS NULL)`,
	).Scan(
		&summary.Repositories,
		&summary.Conversations,
		&summary.PublishedEpisodes,
		&summary.PendingEpisodes,
		&summary.LandedCommits,
		&summary.UnlandedCommits,
	)
	return summary, wrapSQLiteError(err)
}

func loadEpisodeByQuery(ctx context.Context, q querier, query string, args ...any) (EpisodeRecord, bool, error) {
	record, found, err := scanSingleEpisode(q.QueryRowContext(ctx, query, args...))
	if err != nil || !found {
		return EpisodeRecord{}, found, err
	}

	files, err := loadEpisodeFilesBatch(ctx, q, []string{record.ID})
	if err != nil {
		return EpisodeRecord{}, false, err
	}
	commits, err := loadEpisodeCommitsBatch(ctx, q, []string{record.ID})
	if err != nil {
		return EpisodeRecord{}, false, err
	}
	if err := q.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM episode_entries WHERE episode_id = ?",
		record.ID,
	).Scan(&record.EntryCount); err != nil {
		return EpisodeRecord{}, false, wrapSQLiteError(err)
	}
	record.Files = files[record.ID]
	record.Commits = commits[record.ID]
	return record, true, nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanSingleEpisode(row *sql.Row) (EpisodeRecord, bool, error) {
	record, err := scanEpisodeRow(row)
	if errors.Is(err, sql.ErrNoRows) {
		return EpisodeRecord{}, false, nil
	}
	if err != nil {
		return EpisodeRecord{}, false, wrapSQLiteError(err)
	}
	return record, true, nil
}

func scanEpisodeRow(scanner rowScanner) (EpisodeRecord, error) {
	var (
		record          EpisodeRecord
		l1              sql.NullString
		l2              sql.NullString
		startedAtText   string
		endedAtText     string
		createdAtText   string
		publishedAtText sql.NullString
	)
	if err := scanner.Scan(
		&record.ID, &record.ConversationID, &record.Harness,
		&record.BoundaryCursor, &record.CompactionEpoch, &record.SummaryStatus, &record.Category,
		&l1, &l2, &startedAtText, &endedAtText, &createdAtText, &publishedAtText,
	); err != nil {
		return EpisodeRecord{}, err
	}
	record.L1 = optionalString(l1)
	record.L2 = optionalString(l2)

	var err error
	record.StartedAt, err = parseTimestamp(startedAtText)
	if err != nil {
		return EpisodeRecord{}, err
	}
	record.EndedAt, err = parseTimestamp(endedAtText)
	if err != nil {
		return EpisodeRecord{}, err
	}
	record.CreatedAt, err = parseTimestamp(createdAtText)
	if err != nil {
		return EpisodeRecord{}, err
	}
	record.PublishedAt, err = parseOptionalTimestamp(publishedAtText)
	if err != nil {
		return EpisodeRecord{}, err
	}
	return record, nil
}

func loadEpisodeFilesBatch(ctx context.Context, q querier, episodeIDs []string) (map[string][]EpisodeFileRecord, error) {
	result := make(map[string][]EpisodeFileRecord, len(episodeIDs))
	if len(episodeIDs) == 0 {
		return result, nil
	}
	args := make([]any, len(episodeIDs))
	for i, id := range episodeIDs {
		args[i] = id
	}
	query := `
		SELECT episode_id, repository_id, path, landed
		FROM episode_files
		WHERE episode_id IN (` + placeholders(len(episodeIDs)) + `)
		ORDER BY repository_id ASC, path ASC`
	rows, err := q.QueryContext(ctx, query, args...) //nolint:gosec // placeholders are static question marks
	if err != nil {
		return nil, wrapSQLiteError(err)
	}
	defer rows.Close()

	for rows.Next() {
		var (
			file   EpisodeFileRecord
			landed int
		)
		if err := rows.Scan(&file.EpisodeID, &file.RepositoryID, &file.Path, &landed); err != nil {
			return nil, wrapSQLiteError(err)
		}
		file.Landed = landed == 1
		result[file.EpisodeID] = append(result[file.EpisodeID], file)
	}
	return result, wrapSQLiteError(rows.Err())
}

func loadEpisodeCommitsBatch(ctx context.Context, q querier, episodeIDs []string) (map[string][]EpisodeCommitRecord, error) {
	result := make(map[string][]EpisodeCommitRecord, len(episodeIDs))
	if len(episodeIDs) == 0 {
		return result, nil
	}
	args := make([]any, len(episodeIDs))
	for i, id := range episodeIDs {
		args[i] = id
	}
	query := `
		SELECT id, repository_id, episode_id, original_sha, current_sha, patch_id,
		       author_email, author_date, subject, branch, landed_sha, last_checked_at, observed_at
		FROM episode_commits
		WHERE episode_id IN (` + placeholders(len(episodeIDs)) + `)
		ORDER BY observed_at ASC, id ASC`
	commits, err := queryEpisodeCommits(ctx, q, query, args...)
	if err != nil {
		return nil, err
	}
	for _, commit := range commits {
		result[commit.EpisodeID] = append(result[commit.EpisodeID], commit)
	}
	return result, nil
}

func loadEpisodeEntriesBatch(ctx context.Context, q querier, episodeIDs []string) (map[string][]EpisodeEntryRecord, error) {
	result := make(map[string][]EpisodeEntryRecord, len(episodeIDs))
	if len(episodeIDs) == 0 {
		return result, nil
	}
	args := make([]any, len(episodeIDs))
	for i, id := range episodeIDs {
		args[i] = id
	}
	query := `
		SELECT episode_id, position, kind, text, meta_json
		FROM episode_entries
		WHERE episode_id IN (` + placeholders(len(episodeIDs)) + `)
		ORDER BY episode_id ASC, position ASC`
	rows, err := q.QueryContext(ctx, query, args...) //nolint:gosec // placeholders are static question marks
	if err != nil {
		return nil, wrapSQLiteError(err)
	}
	defer rows.Close()

	for rows.Next() {
		var (
			episodeID string
			entry     EpisodeEntryRecord
		)
		if err := rows.Scan(&episodeID, &entry.Position, &entry.Kind, &entry.Text, &entry.MetaJSON); err != nil {
			return nil, wrapSQLiteError(err)
		}
		result[episodeID] = append(result[episodeID], entry)
	}
	return result, wrapSQLiteError(rows.Err())
}

func queryEpisodeCommits(ctx context.Context, q querier, query string, args ...any) ([]EpisodeCommitRecord, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, wrapSQLiteError(err)
	}
	defer rows.Close()

	var commits []EpisodeCommitRecord
	for rows.Next() {
		var (
			commit        EpisodeCommitRecord
			landedSHA     sql.NullString
			lastCheckedAt sql.NullString
			observedAt    string
		)
		if err := rows.Scan(
			&commit.ID, &commit.RepositoryID, &commit.EpisodeID, &commit.OriginalSHA,
			&commit.CurrentSHA, &commit.PatchID, &commit.AuthorEmail, &commit.AuthorDate,
			&commit.Subject, &commit.Branch, &landedSHA, &lastCheckedAt, &observedAt,
		); err != nil {
			return nil, wrapSQLiteError(err)
		}
		commit.LandedSHA = optionalString(landedSHA)
		var parseErr error
		commit.LastCheckedAt, parseErr = parseOptionalTimestamp(lastCheckedAt)
		if parseErr != nil {
			return nil, parseErr
		}
		commit.ObservedAt, parseErr = parseTimestamp(observedAt)
		if parseErr != nil {
			return nil, parseErr
		}
		commits = append(commits, commit)
	}
	return commits, wrapSQLiteError(rows.Err())
}
