package store

import (
	"context"
	"database/sql"
)

func (db *DB) LandedEpisodesForPaths(
	ctx context.Context,
	repositoryID string,
	paths []string,
	excludeConversationID string,
	excludeCompactionEpoch int,
	limitPerPath int,
) ([]PathEpisodeCandidate, error) {
	if len(paths) == 0 {
		return nil, nil
	}

	args := make([]any, 0, len(paths)+4)
	args = append(args, repositoryID)
	for _, path := range paths {
		args = append(args, path)
	}

	antiEchoClause := ""
	if excludeConversationID != "" {
		antiEchoClause = " AND NOT (e.conversation_id = ? AND e.compaction_epoch = ?)"
		args = append(args, excludeConversationID, excludeCompactionEpoch)
	}

	baseSelect := `
		SELECT f.path, e.id, e.conversation_id, e.compaction_epoch, e.harness,
		       e.summary_status, e.l1, e.ended_at
		FROM episode_files f
		JOIN episodes e ON e.id = f.episode_id
		WHERE f.repository_id = ? AND f.landed = 1 AND f.path IN (` + placeholders(len(paths)) + `)` + antiEchoClause

	var query string
	if limitPerPath > 0 {
		query = `
			WITH ranked AS (
				SELECT f.path, e.id, e.conversation_id, e.compaction_epoch, e.harness,
				       e.summary_status, e.l1, e.ended_at,
				       ROW_NUMBER() OVER (
				           PARTITION BY f.path
				           ORDER BY e.ended_at DESC, e.id DESC
				       ) AS position
				FROM episode_files f
				JOIN episodes e ON e.id = f.episode_id
				WHERE f.repository_id = ? AND f.landed = 1 AND f.path IN (` + placeholders(len(paths)) + `)` + antiEchoClause + `
			)
			SELECT path, id, conversation_id, compaction_epoch, harness, summary_status, l1, ended_at
			FROM ranked
			WHERE position <= ?
			ORDER BY path ASC, ended_at DESC, id DESC`
		args = append(args, limitPerPath)
	} else {
		query = baseSelect + " ORDER BY f.path ASC, e.ended_at DESC, e.id DESC"
	}

	return queryPathCandidates(ctx, db.db, true, query, args...)
}

func (db *DB) UnlandedCandidatesForPaths(
	ctx context.Context,
	repositoryID string,
	paths []string,
	excludeConversationID string,
	excludeCompactionEpoch int,
) ([]PathEpisodeCandidate, error) {
	if len(paths) == 0 {
		return nil, nil
	}

	args := make([]any, 0, len(paths)+3)
	args = append(args, repositoryID)
	for _, path := range paths {
		args = append(args, path)
	}

	antiEchoClause := ""
	if excludeConversationID != "" {
		antiEchoClause = " AND NOT (e.conversation_id = ? AND e.compaction_epoch = ?)"
		args = append(args, excludeConversationID, excludeCompactionEpoch)
	}

	query := `
		SELECT f.path, e.id, e.conversation_id, e.compaction_epoch, e.harness,
		       e.summary_status, e.l1, e.ended_at
		FROM episode_files f
		JOIN episodes e ON e.id = f.episode_id
		WHERE f.repository_id = ? AND f.landed = 0 AND f.path IN (` + placeholders(len(paths)) + `)` + antiEchoClause + `
		ORDER BY f.path ASC, e.ended_at DESC, e.id DESC`

	return queryPathCandidates(ctx, db.db, false, query, args...)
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
		return nil, err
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
			&candidate.Path,
			&candidate.EpisodeID,
			&candidate.ConversationID,
			&candidate.CompactionEpoch,
			&candidate.Harness,
			&candidate.SummaryStatus,
			&l1,
			&endedAt,
		); err != nil {
			return nil, err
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
	return candidates, rows.Err()
}
