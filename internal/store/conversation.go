package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

func (db *DB) FindConversation(ctx context.Context, harness, externalID string) (ConversationRecord, bool, error) {
	return findConversation(ctx, db.db, harness, externalID)
}

func (tx *Tx) FindConversation(ctx context.Context, harness, externalID string) (ConversationRecord, bool, error) {
	return findConversation(ctx, tx.tx, harness, externalID)
}

func (tx *Tx) UpsertConversation(
	ctx context.Context,
	newID, harness, externalID string,
	now time.Time,
) (ConversationRecord, error) {
	existing, found, err := findConversation(ctx, tx.tx, harness, externalID)
	if err != nil {
		return ConversationRecord{}, err
	}
	if found {
		if _, err := tx.tx.ExecContext(ctx,
			"UPDATE conversations SET updated_at = ? WHERE id = ?",
			timestamp(now), existing.ID); err != nil {
			return ConversationRecord{}, err
		}
		existing.UpdatedAt = now.UTC()
		return existing, nil
	}

	nowStr := timestamp(now)
	if _, err := tx.tx.ExecContext(ctx, `
		INSERT INTO conversations(id, harness, external_id, compaction_epoch, created_at, updated_at)
		VALUES (?, ?, ?, 0, ?, ?)`,
		newID, harness, externalID, nowStr, nowStr); err != nil {
		return ConversationRecord{}, err
	}
	return ConversationRecord{
		ID:              newID,
		Harness:         harness,
		ExternalID:      externalID,
		CompactionEpoch: 0,
		CreatedAt:       now.UTC(),
		UpdatedAt:       now.UTC(),
	}, nil
}

func (tx *Tx) BumpCompactionEpoch(
	ctx context.Context,
	newID, harness, externalID string,
	now time.Time,
) (ConversationRecord, error) {
	conversation, err := tx.UpsertConversation(ctx, newID, harness, externalID, now)
	if err != nil {
		return ConversationRecord{}, err
	}
	conversation.CompactionEpoch++
	if _, err := tx.tx.ExecContext(ctx,
		"UPDATE conversations SET compaction_epoch = ?, updated_at = ? WHERE id = ?",
		conversation.CompactionEpoch, timestamp(now), conversation.ID); err != nil {
		return ConversationRecord{}, err
	}
	conversation.UpdatedAt = now.UTC()
	return conversation, nil
}

func findConversation(ctx context.Context, q rowQuerier, harness, externalID string) (ConversationRecord, bool, error) {
	var (
		record        ConversationRecord
		createdAtText string
		updatedAtText string
	)
	err := q.QueryRowContext(ctx, `
		SELECT id, harness, external_id, compaction_epoch, created_at, updated_at
		FROM conversations
		WHERE harness = ? AND external_id = ?`,
		harness, externalID,
	).Scan(
		&record.ID, &record.Harness, &record.ExternalID,
		&record.CompactionEpoch, &createdAtText, &updatedAtText,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return ConversationRecord{}, false, nil
	}
	if err != nil {
		return ConversationRecord{}, false, wrapSQLiteError(err)
	}
	record.CreatedAt, err = parseTimestamp(createdAtText)
	if err != nil {
		return ConversationRecord{}, false, err
	}
	record.UpdatedAt, err = parseTimestamp(updatedAtText)
	if err != nil {
		return ConversationRecord{}, false, err
	}
	return record, true, nil
}
