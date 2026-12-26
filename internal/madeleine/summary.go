package madeleine

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/aduverger/madeleine/internal/store"
)

const (
	maxL1Characters          = 400
	defaultPendingLimit      = 20
	maxPendingLimit          = 100
	pendingFallbackNoCommits = "(summary pending)"
)

func (s *Service) ListPendingEpisodes(ctx context.Context, limit int) ([]PendingEpisode, error) {
	if limit <= 0 {
		limit = defaultPendingLimit
	}
	if limit > maxPendingLimit {
		limit = maxPendingLimit
	}

	records, err := s.database.ListPendingEpisodes(ctx, limit)
	if err != nil {
		return nil, wrapError("list pending Episodes", "", err)
	}

	repoIDSet := make(map[string]bool)
	for _, rec := range records {
		for _, f := range rec.Episode.Files {
			repoIDSet[f.RepositoryID] = true
		}
		for _, c := range rec.Episode.Commits {
			repoIDSet[c.RepositoryID] = true
		}
	}
	repoIDs := make([]string, 0, len(repoIDSet))
	for id := range repoIDSet {
		repoIDs = append(repoIDs, id)
	}
	labels, err := s.repositoryLabels(ctx, repoIDs)
	if err != nil {
		return nil, wrapError("list pending Episodes", "", err)
	}

	result := make([]PendingEpisode, len(records))
	for i, rec := range records {
		entries, err := decodeTranscriptEntries(rec.Entries)
		if err != nil {
			return nil, wrapError("list pending Episodes", rec.Episode.ID, err)
		}
		result[i] = PendingEpisode{
			Episode: episodeFromRecord(rec.Episode, labels),
			Entries: entries,
		}
	}
	return result, nil
}

func (s *Service) PublishEpisodeSummary(
	ctx context.Context,
	episodeID EpisodeID,
	l1, l2 string,
	category EpisodeCategory,
) (Episode, error) {
	if strings.TrimSpace(string(episodeID)) == "" {
		return Episode{}, wrapError("publish Episode summary", "", ErrInvalidState)
	}
	l1, l2, err := validateEpisodeSummaries(l1, l2)
	if err != nil {
		return Episode{}, wrapError("publish Episode summary", string(episodeID), err)
	}
	if err := validateEpisodeCategory(category); err != nil {
		return Episode{}, wrapError("publish Episode summary", string(episodeID), err)
	}

	var updatedRecord store.EpisodeRecord
	err = s.database.WithTransaction(ctx, func(transaction *store.Tx) error {
		existing, found, err := transaction.GetEpisode(ctx, string(episodeID))
		if err != nil {
			return err
		}
		if !found {
			return ErrNotFound
		}

		if SummaryStatus(existing.SummaryStatus) == SummaryStatusPublished {
			existingL1 := ""
			if existing.L1 != nil {
				existingL1 = *existing.L1
			}
			existingL2 := ""
			if existing.L2 != nil {
				existingL2 = *existing.L2
			}
			if existingL1 == l1 && existingL2 == l2 && EpisodeCategory(existing.Category) == category {
				updatedRecord = existing
				return nil
			}
			return fmt.Errorf("%w: Episode was already published with different summaries", ErrConflict)
		}

		now := nowUTC()
		published, err := transaction.PublishEpisodeSummary(ctx, string(episodeID), l1, l2, string(category), now)
		if err != nil {
			return err
		}
		if !published {
			return fmt.Errorf("%w: Episode state changed during publication", ErrConflict)
		}

		existing.SummaryStatus = string(SummaryStatusPublished)
		existing.Category = string(category)
		existing.L1 = &l1
		existing.L2 = &l2
		existing.PublishedAt = &now
		updatedRecord = existing
		return nil
	})
	if err != nil {
		return Episode{}, wrapError("publish Episode summary", string(episodeID), err)
	}

	labels, err := s.labelsForEpisode(ctx, updatedRecord)
	if err != nil {
		return Episode{}, wrapError("publish Episode summary", string(episodeID), err)
	}
	return episodeFromRecord(updatedRecord, labels), nil
}

func validateEpisodeCategory(category EpisodeCategory) error {
	switch category {
	case CategoryIncident, CategoryDecision, CategoryChange, CategoryRoutine:
		return nil
	default:
		return fmt.Errorf("%w: invalid Episode category %q", ErrInvalidState, category)
	}
}

func normalizeStoredCategory(raw string) EpisodeCategory {
	cat := EpisodeCategory(raw)
	if validateEpisodeCategory(cat) == nil {
		return cat
	}
	return CategoryChange
}

func validateEpisodeSummaries(l1, l2 string) (string, string, error) {
	l1 = strings.TrimSpace(l1)
	l2 = strings.TrimSpace(l2)
	if l1 == "" || l2 == "" {
		return "", "", fmt.Errorf("%w: Episode summaries must not be empty", ErrInvalidState)
	}
	if utf8.RuneCountInString(l1) > maxL1Characters {
		return "", "", fmt.Errorf("%w: Episode L1 exceeds %d Unicode characters", ErrInvalidState, maxL1Characters)
	}
	return l1, l2, nil
}

func (s *Service) labelsForEpisode(ctx context.Context, record store.EpisodeRecord) (map[string]string, error) {
	seen := make(map[string]bool)
	for _, f := range record.Files {
		seen[f.RepositoryID] = true
	}
	for _, c := range record.Commits {
		seen[c.RepositoryID] = true
	}
	ids := make([]string, 0, len(seen))
	for id := range seen {
		ids = append(ids, id)
	}
	return s.repositoryLabels(ctx, ids)
}

func episodeFromRecord(record store.EpisodeRecord, labels map[string]string) Episode {
	files := make([]EpisodeFileDetail, len(record.Files))
	for i, f := range record.Files {
		files[i] = EpisodeFileDetail{
			RepositoryLabel: labels[f.RepositoryID],
			Path:            f.Path,
			Landed:          f.Landed,
		}
	}
	commits := make([]EpisodeCommitDetail, len(record.Commits))
	for i, c := range record.Commits {
		landedSHA := ""
		if c.LandedSHA != nil {
			landedSHA = *c.LandedSHA
		}
		commits[i] = EpisodeCommitDetail{
			RepositoryLabel: labels[c.RepositoryID],
			OriginalSHA:     c.OriginalSHA,
			CurrentSHA:      c.CurrentSHA,
			Subject:         c.Subject,
			Branch:          c.Branch,
			LandedSHA:       landedSHA,
		}
	}
	l1 := ""
	if record.L1 != nil {
		l1 = *record.L1
	}
	l2 := ""
	if record.L2 != nil {
		l2 = *record.L2
	}
	return Episode{
		ID:              EpisodeID(record.ID),
		ConversationID:  ConversationID(record.ConversationID),
		Harness:         Harness(record.Harness),
		BoundaryCursor:  record.BoundaryCursor,
		CompactionEpoch: record.CompactionEpoch,
		SummaryStatus:   SummaryStatus(record.SummaryStatus),
		Category:        normalizeStoredCategory(record.Category),
		L1:              l1,
		L2:              l2,
		Files:           files,
		Commits:         commits,
		EntryCount:      record.EntryCount,
		StartedAt:       record.StartedAt,
		EndedAt:         record.EndedAt,
		CreatedAt:       record.CreatedAt,
		PublishedAt:     record.PublishedAt,
	}
}

func pendingL1Fallback(commits []store.EpisodeCommitRecord) string {
	seen := make(map[string]bool)
	var subjects []string
	for _, c := range commits {
		subj := strings.TrimSpace(c.Subject)
		if subj == "" || seen[subj] {
			continue
		}
		seen[subj] = true
		subjects = append(subjects, subj)
	}
	if len(subjects) == 0 {
		return pendingFallbackNoCommits
	}
	combined := strings.Join(subjects, "; ")
	runes := []rune(combined)
	if len(runes) > maxL1Characters {
		return string(runes[:maxL1Characters-1]) + "…"
	}
	return combined
}
