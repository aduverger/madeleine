package madeleine

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/aduverger/madeleine/internal/store"
)

const (
	maxMutationErrorCharacters = 1_000
	transcriptPageSize         = 50
	transcriptFTSMaxMatches    = 20
)

func (s *Service) GetEpisode(ctx context.Context, episodeID EpisodeID) (Episode, error) {
	if strings.TrimSpace(string(episodeID)) == "" {
		return Episode{}, wrapError("get Episode", "", ErrInvalidState)
	}
	record, found, err := s.database.GetEpisode(ctx, string(episodeID))
	if err != nil {
		return Episode{}, wrapError("get Episode", string(episodeID), err)
	}
	if !found {
		return Episode{}, wrapError("get Episode", string(episodeID), ErrNotFound)
	}
	labels, err := s.labelsForEpisode(ctx, record)
	if err != nil {
		return Episode{}, wrapError("get Episode", string(episodeID), err)
	}
	ep := episodeFromRecord(record, labels)
	if ep.SummaryStatus == SummaryStatusPending && ep.L1 == "" {
		ep.L1 = pendingL1Fallback(record.Commits)
	}
	return ep, nil
}

func (s *Service) GetTranscript(ctx context.Context, request TranscriptRequest) (TranscriptView, error) {
	if strings.TrimSpace(string(request.EpisodeID)) == "" || request.Offset < 0 {
		return TranscriptView{}, wrapError("get Transcript", string(request.EpisodeID), ErrInvalidState)
	}
	episode, found, err := s.database.GetEpisode(ctx, string(request.EpisodeID))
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

	var nextOffset *int
	if len(records) > transcriptPageSize {
		next := records[transcriptPageSize].Position
		nextOffset = &next
		records = records[:transcriptPageSize]
	}

	entries, err := decodeTranscriptEntries(records)
	if err != nil {
		return TranscriptView{}, wrapError("get Transcript", string(request.EpisodeID), err)
	}

	return TranscriptView{
		EpisodeID:  request.EpisodeID,
		Entries:    entries,
		NextOffset: nextOffset,
		TotalCount: episode.EntryCount,
	}, nil
}

func validateTranscriptEntryInput(entry TranscriptEntryInput) error {
	switch entry.Kind {
	case TranscriptEntryUser, TranscriptEntryAssistant, TranscriptEntryBranchSummary:
		if strings.TrimSpace(entry.Text) == "" ||
			entry.Operation != "" || entry.Path != "" || entry.Status != "" || entry.Error != "" {
			return fmt.Errorf("%w: invalid %s Transcript entry", ErrInvalidState, entry.Kind)
		}
	case TranscriptEntryMutation:
		validOperation := entry.Operation == "edit" || entry.Operation == "write"
		validStatus := entry.Status == "success" || entry.Status == "failure"
		validError := entry.Status == "failure" || entry.Error == ""
		if !validOperation || strings.TrimSpace(entry.Path) == "" || !validStatus || !validError || entry.Text != "" {
			return fmt.Errorf("%w: invalid mutation Transcript entry", ErrInvalidState)
		}
		if utf8.RuneCountInString(entry.Error) > maxMutationErrorCharacters {
			return fmt.Errorf("%w: mutation error exceeds %d Unicode characters", ErrInvalidState, maxMutationErrorCharacters)
		}
	default:
		return fmt.Errorf("%w: unsupported Transcript entry input kind %q", ErrInvalidState, entry.Kind)
	}
	return nil
}

func validateTranscriptEntry(entry TranscriptEntry) error {
	if entry.Kind == TranscriptEntryCommit {
		if strings.TrimSpace(entry.CommitSHA) == "" && strings.TrimSpace(entry.Text) == "" {
			return fmt.Errorf("%w: invalid commit Transcript entry", ErrInvalidState)
		}
		if entry.Operation != "" || entry.Status != "" || entry.Error != "" {
			return fmt.Errorf("%w: invalid commit Transcript entry", ErrInvalidState)
		}
		return nil
	}
	if entry.CommitSHA != "" {
		return fmt.Errorf("%w: invalid %s Transcript entry", ErrInvalidState, entry.Kind)
	}
	return validateTranscriptEntryInput(TranscriptEntryInput{
		Kind:      entry.Kind,
		Text:      entry.Text,
		Operation: entry.Operation,
		Path:      entry.Path,
		Status:    entry.Status,
		Error:     entry.Error,
	})
}

type entryMeta struct {
	Operation string `json:"operation,omitempty"`
	Path      string `json:"path,omitempty"`
	Status    string `json:"status,omitempty"`
	Error     string `json:"error,omitempty"`
	CommitSHA string `json:"commit_sha,omitempty"`
}

func encodeTranscriptEntries(inputs []TranscriptEntryInput, commits []preparedCommit) ([]store.EpisodeEntryRecord, error) {
	records := make([]store.EpisodeEntryRecord, 0, len(inputs)+len(commits))
	for position, entry := range inputs {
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
		}

		metaJSON, err := marshalEntryMeta(meta)
		if err != nil {
			return nil, err
		}
		records = append(records, store.EpisodeEntryRecord{
			Position: position,
			Kind:     string(entry.Kind),
			Text:     text,
			MetaJSON: metaJSON,
		})
	}

	for _, c := range commits {
		metaJSON, err := marshalEntryMeta(entryMeta{CommitSHA: c.sha})
		if err != nil {
			return nil, err
		}
		records = append(records, store.EpisodeEntryRecord{
			Position: len(records),
			Kind:     string(TranscriptEntryCommit),
			Text:     c.subject,
			MetaJSON: metaJSON,
		})
	}
	return records, nil
}

func marshalEntryMeta(meta entryMeta) (string, error) {
	if meta == (entryMeta{}) {
		return "{}", nil
	}
	encoded, err := json.Marshal(meta)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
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
