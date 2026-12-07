package store

import (
	"database/sql"
	"strings"
	"time"
)

type RepositoryRecord struct {
	ID string
}

type RepositoryAliasRecord struct {
	RepositoryID string
	Kind         string
	Value        string
}

type ConversationRecord struct {
	ID              string
	Harness         string
	ExternalID      string
	CompactionEpoch int
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

type EpisodeEntryRecord struct {
	Position int
	Kind     string
	Text     string
	MetaJSON string
	Matched  bool
}

type EpisodeFileRecord struct {
	EpisodeID    string
	RepositoryID string
	Path         string
	BaseSHA      string
	Landed       bool
}

type EpisodeCommitRecord struct {
	ID            int64
	RepositoryID  string
	EpisodeID     string
	OriginalSHA   string
	CurrentSHA    string
	PatchID       string
	AuthorEmail   string
	AuthorDate    string
	Subject       string
	Branch        string
	LandedSHA     *string
	LastCheckedAt *time.Time
	ObservedAt    time.Time
}

type EpisodeRecord struct {
	ID              string
	ConversationID  string
	Harness         string
	ExternalID      string
	BoundaryCursor  string
	CompactionEpoch int
	SummaryStatus   string
	L1              *string
	L2              *string
	StartedAt       time.Time
	EndedAt         time.Time
	CreatedAt       time.Time
	PublishedAt     *time.Time
	Files           []EpisodeFileRecord
	Commits         []EpisodeCommitRecord
	EntryCount      int
}

type PendingEpisodeRecord struct {
	Episode EpisodeRecord
	Entries []EpisodeEntryRecord
}

type PathEpisodeCandidate struct {
	Path            string
	EpisodeID       string
	ConversationID  string
	CompactionEpoch int
	Harness         string
	SummaryStatus   string
	L1              *string
	EndedAt         time.Time
	Landed          bool
}

type StatusSummaryRecord struct {
	Repositories      int
	Conversations     int
	PublishedEpisodes int
	PendingEpisodes   int
	LandedCommits     int
	UnlandedCommits   int
}

func timestamp(value time.Time) string {
	return value.UTC().Format(time.RFC3339Nano)
}

func parseTimestamp(value string) (time.Time, error) {
	return time.Parse(time.RFC3339Nano, value)
}

func parseOptionalTimestamp(value sql.NullString) (*time.Time, error) {
	if !value.Valid || value.String == "" {
		return nil, nil
	}
	parsed, err := parseTimestamp(value.String)
	if err != nil {
		return nil, err
	}
	return &parsed, nil
}

func optionalString(value sql.NullString) *string {
	if !value.Valid {
		return nil
	}
	copyValue := value.String
	return &copyValue
}

func nullableString(value *string) any {
	if value == nil {
		return nil
	}
	return *value
}

func nullableTimestamp(value *time.Time) any {
	if value == nil {
		return nil
	}
	return timestamp(*value)
}

func placeholders(count int) string {
	return strings.Repeat("?,", count-1) + "?"
}
