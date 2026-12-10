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
	transcriptPageMaxJSONBytes = 8 * 1024 * 1024
	transcriptFTSMaxMatches    = 20
)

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
