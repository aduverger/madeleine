package store

import (
	"context"
	"database/sql"
)

func (db *DB) LandedEpisodesForPath(
	ctx context.Context,
	repositoryID, path string,
	excludeConversationID string,
	excludeCompactionEpoch int,
	limit int,
) ([]PathEpisodeCandidate, error) {
	return db.queryPathEpisodes(ctx, repositoryID, path, excludeConversationID, excludeCompactionEpoch, true, limit)
}

func (db *DB) CountLandedEpisodesForPath(
	ctx context.Context,
	repositoryID, path string,
	excludeConversationID string,
	excludeCompactionEpoch int,
) (int, error) {
	args := []any{repositoryID, path}
	antiEchoClause := ""
	if excludeConversationID != "" {
		antiEchoClause = " AND NOT (e.conversation_id = ? AND e.compaction_epoch = ?)"
		args = append(args, excludeConversationID, excludeCompactionEpoch)
	}
	query := `
		SELECT COUNT(*)
		FROM episode_files f
		JOIN episodes e ON e.id = f.episode_id
		WHERE f.repository_id = ? AND f.landed = 1 AND f.path = ?` + antiEchoClause
	var count int
	if err := db.db.QueryRowContext(ctx, query, args...).Scan(&count); err != nil {
		return 0, wrapSQLiteError(err)
	}
	return count, nil
}

func (db *DB) UnlandedCandidatesForPath(
	ctx context.Context,
	repositoryID, path string,
	excludeConversationID string,
	excludeCompactionEpoch int,
) ([]PathEpisodeCandidate, error) {
	return db.queryPathEpisodes(ctx, repositoryID, path, excludeConversationID, excludeCompactionEpoch, false, 0)
}

func (db *DB) LandedEpisodesForRepo(
	ctx context.Context,
	repositoryID string,
	excludeConversationID string,
	excludeCompactionEpoch int,
) ([]PathEpisodeCandidate, error) {
	return db.queryRepoEpisodes(ctx, repositoryID, excludeConversationID, excludeCompactionEpoch, true)
}

func (db *DB) UnlandedCandidatesForRepo(
	ctx context.Context,
	repositoryID string,
	excludeConversationID string,
	excludeCompactionEpoch int,
) ([]PathEpisodeCandidate, error) {
	return db.queryRepoEpisodes(ctx, repositoryID, excludeConversationID, excludeCompactionEpoch, false)
}

func (db *DB) queryPathEpisodes(
	ctx context.Context,
	repositoryID, path string,
	excludeConversationID string,
	excludeCompactionEpoch int,
	landed bool,
	limit int,
) ([]PathEpisodeCandidate, error) {
	landedFlag := 0
	if landed {
		landedFlag = 1
	}
	args := []any{repositoryID, landedFlag, path}
	antiEchoClause := ""
	if excludeConversationID != "" {
		antiEchoClause = " AND NOT (e.conversation_id = ? AND e.compaction_epoch = ?)"
		args = append(args, excludeConversationID, excludeCompactionEpoch)
	}

	query := `
		SELECT e.id, e.conversation_id, e.compaction_epoch, c.harness,
		       e.summary_status, e.l1, e.ended_at
		FROM episode_files f
		JOIN episodes e ON e.id = f.episode_id
		JOIN conversations c ON c.id = e.conversation_id
		WHERE f.repository_id = ? AND f.landed = ? AND f.path = ?` + antiEchoClause + `
		ORDER BY e.ended_at DESC, e.id DESC`
	if limit > 0 {
		query += " LIMIT ?"
		args = append(args, limit)
	}
	return queryPathCandidates(ctx, db.db, landed, query, args...)
}

func (db *DB) queryRepoEpisodes(
	ctx context.Context,
	repositoryID string,
	excludeConversationID string,
	excludeCompactionEpoch int,
	landed bool,
) ([]PathEpisodeCandidate, error) {
	landedFlag := 0
	if landed {
		landedFlag = 1
	}
	args := []any{repositoryID, landedFlag}
	whereClause := ""
	if excludeConversationID != "" {
		whereClause = " WHERE NOT (e.conversation_id = ? AND e.compaction_epoch = ?)"
		args = append(args, excludeConversationID, excludeCompactionEpoch)
	}

	query := `
		SELECT e.id, e.conversation_id, e.compaction_epoch, c.harness,
		       e.summary_status, e.l1, e.ended_at
		FROM (
			SELECT DISTINCT episode_id
			FROM episode_files
			WHERE repository_id = ? AND landed = ?
		) f
		JOIN episodes e ON e.id = f.episode_id
		JOIN conversations c ON c.id = e.conversation_id` + whereClause + `
		ORDER BY e.ended_at DESC, e.id DESC`
	return queryPathCandidates(ctx, db.db, landed, query, args...)
}

func (db *DB) CommitsForEpisodesInRepo(
	ctx context.Context,
	repositoryID string,
	episodeIDs []string,
) (map[string][]EpisodeCommitRecord, error) {
	result := make(map[string][]EpisodeCommitRecord, len(episodeIDs))
	if len(episodeIDs) == 0 {
		return result, nil
	}
	args := make([]any, 0, len(episodeIDs)+1)
	args = append(args, repositoryID)
	for _, id := range episodeIDs {
		args = append(args, id)
	}
	query := `
		SELECT id, repository_id, episode_id, original_sha, current_sha, patch_id,
		       author_email, author_date, subject, branch, landed_sha, last_checked_at, observed_at
		FROM episode_commits
		WHERE repository_id = ? AND episode_id IN (` + placeholders(len(episodeIDs)) + `)
		ORDER BY observed_at ASC, id ASC`
	commits, err := queryEpisodeCommits(ctx, db.db, query, args...)
	if err != nil {
		return nil, err
	}
	for _, commit := range commits {
		result[commit.EpisodeID] = append(result[commit.EpisodeID], commit)
	}
	return result, nil
}

func queryPathCandidates(
	ctx context.Context,
	q querier,
	landed bool,
	query string,
	args ...any,
) ([]PathEpisodeCandidate, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, wrapSQLiteError(err)
	}
	defer rows.Close()

	var candidates []PathEpisodeCandidate
	for rows.Next() {
		var (
			candidate PathEpisodeCandidate
			l1        sql.NullString
			endedAt   string
		)
		if err := rows.Scan(
			&candidate.EpisodeID,
			&candidate.ConversationID,
			&candidate.CompactionEpoch,
			&candidate.Harness,
			&candidate.SummaryStatus,
			&l1,
			&endedAt,
		); err != nil {
			return nil, wrapSQLiteError(err)
		}
		candidate.L1 = optionalString(l1)
		candidate.Landed = landed
		var parseErr error
		candidate.EndedAt, parseErr = parseTimestamp(endedAt)
		if parseErr != nil {
			return nil, parseErr
		}
		candidates = append(candidates, candidate)
	}
	return candidates, wrapSQLiteError(rows.Err())
}
