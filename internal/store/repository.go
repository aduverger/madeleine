package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

func (db *DB) FindRepositoryIDByAlias(ctx context.Context, kind, value string) (string, bool, error) {
	return findRepositoryIDByAlias(ctx, db.db, kind, value)
}

func (db *DB) RepositoryAliases(ctx context.Context, repositoryIDs []string) ([]RepositoryAliasRecord, error) {
	if len(repositoryIDs) == 0 {
		return nil, nil
	}
	args := make([]any, len(repositoryIDs))
	for i, id := range repositoryIDs {
		args[i] = id
	}
	//nolint:gosec // placeholders are static question marks
	query := "SELECT repository_id, kind, value FROM repository_aliases WHERE repository_id IN (" +
		placeholders(len(repositoryIDs)) + ") ORDER BY repository_id, kind, created_at ASC"
	rows, err := db.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, wrapSQLiteError(err)
	}
	defer rows.Close()

	var records []RepositoryAliasRecord
	for rows.Next() {
		var record RepositoryAliasRecord
		if err := rows.Scan(&record.RepositoryID, &record.Kind, &record.Value); err != nil {
			return nil, wrapSQLiteError(err)
		}
		records = append(records, record)
	}
	return records, wrapSQLiteError(rows.Err())
}

func (tx *Tx) EnsureRepository(
	ctx context.Context,
	newID string,
	aliases []RepositoryAlias,
	createdAt time.Time,
) (string, error) {
	existingAliases := make(map[RepositoryAlias]bool, len(aliases))
	var matchedID string

	for _, alias := range aliases {
		repoID, found, err := findRepositoryIDByAlias(ctx, tx.tx, alias.Kind, alias.Value)
		if err != nil {
			return "", err
		}
		if !found {
			continue
		}
		existingAliases[alias] = true
		if matchedID != "" && matchedID != repoID {
			return "", fmt.Errorf("%w: repository aliases match different repositories", ErrConflict)
		}
		matchedID = repoID
	}

	ts := timestamp(createdAt)
	repoID := matchedID
	if repoID == "" {
		repoID = newID
		if _, err := tx.tx.ExecContext(ctx,
			"INSERT INTO repositories(id, created_at) VALUES (?, ?)", repoID, ts,
		); err != nil {
			return "", err
		}
	}

	for _, alias := range aliases {
		if existingAliases[alias] {
			continue
		}
		if _, err := tx.tx.ExecContext(ctx, `
			INSERT INTO repository_aliases(repository_id, kind, value, created_at)
			VALUES (?, ?, ?, ?)`, repoID, alias.Kind, alias.Value, ts,
		); err != nil {
			return "", err
		}
	}
	return repoID, nil
}

type rowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

type querier interface {
	rowQuerier
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func findRepositoryIDByAlias(ctx context.Context, q rowQuerier, kind, value string) (string, bool, error) {
	var repositoryID string
	err := q.QueryRowContext(ctx,
		"SELECT repository_id FROM repository_aliases WHERE kind = ? AND value = ?",
		kind, value).Scan(&repositoryID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, wrapSQLiteError(err)
	}
	return repositoryID, true, nil
}
