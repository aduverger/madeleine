package madeleine

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/aduverger/madeleine/internal/store"
)

type Service struct {
	database *store.DB
}

func CheckDataDirectory(options Options) error {
	return store.CheckHomeAccess(options.Home)
}

func ResolveHome(configured string) (string, error) {
	return store.ResolveHome(configured)
}

func Open(ctx context.Context, options Options) (*Service, error) {
	database, err := store.Open(ctx, options.Home)
	if err != nil {
		return nil, err
	}
	return &Service{database: database}, nil
}

func (s *Service) Close() error {
	return s.database.Close()
}

func (s *Service) SchemaVersion(ctx context.Context) (int, error) {
	version, err := s.database.SchemaVersion(ctx)
	if err != nil {
		return 0, wrapError("get schema version", "", err)
	}
	return version, nil
}

func (s *Service) Status(ctx context.Context) (StatusSummary, error) {
	record, err := s.database.StatusSummary(ctx)
	if err != nil {
		return StatusSummary{}, wrapError("get status", "", err)
	}
	return StatusSummary{
		Repositories:      record.Repositories,
		Conversations:     record.Conversations,
		PublishedEpisodes: record.PublishedEpisodes,
		PendingEpisodes:   record.PendingEpisodes,
		LandedCommits:     record.LandedCommits,
		UnlandedCommits:   record.UnlandedCommits,
	}, nil
}

func (s *Service) BumpCompactionEpoch(ctx context.Context, request BumpCompactionRequest) (Conversation, error) {
	if err := validateConversationKey(request.ConversationKey); err != nil {
		return Conversation{}, wrapError("bump compaction epoch", request.ConversationKey.ExternalID, err)
	}

	var conversation Conversation
	err := s.database.WithTransaction(ctx, func(transaction *store.Tx) error {
		newID, err := newConversationID()
		if err != nil {
			return err
		}
		record, err := transaction.BumpCompactionEpoch(
			ctx, string(newID), string(request.ConversationKey.Harness),
			request.ConversationKey.ExternalID, nowUTC(),
		)
		if err != nil {
			return err
		}
		conversation = conversationFromRecord(record)
		return nil
	})
	if err != nil {
		return Conversation{}, wrapError("bump compaction epoch", request.ConversationKey.ExternalID, err)
	}
	return conversation, nil
}

func (s *Service) ListConversationBoundaries(ctx context.Context, request ConversationBoundariesRequest) ([]string, error) {
	if err := validateConversationKey(request.ConversationKey); err != nil {
		return nil, wrapError("list conversation boundaries", request.ConversationKey.ExternalID, err)
	}
	cursors, err := s.database.ListConversationBoundaries(
		ctx, string(request.ConversationKey.Harness), request.ConversationKey.ExternalID,
	)
	if err != nil {
		return nil, wrapError("list conversation boundaries", request.ConversationKey.ExternalID, err)
	}
	if cursors == nil {
		return []string{}, nil
	}
	return cursors, nil
}

func validateConversationKey(key ConversationKey) error {
	if strings.TrimSpace(string(key.Harness)) == "" || strings.TrimSpace(key.ExternalID) == "" {
		return fmt.Errorf("%w: conversation key requires harness and external_id", ErrInvalidState)
	}
	return nil
}

func conversationFromRecord(record store.ConversationRecord) Conversation {
	return Conversation{
		ID: ConversationID(record.ID),
		ConversationKey: ConversationKey{
			Harness:    Harness(record.Harness),
			ExternalID: record.ExternalID,
		},
		CompactionEpoch: record.CompactionEpoch,
		CreatedAt:       record.CreatedAt,
		UpdatedAt:       record.UpdatedAt,
	}
}

func nowUTC() time.Time {
	return time.Now().UTC()
}
