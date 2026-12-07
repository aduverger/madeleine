package madeleine

import (
	"time"

	"github.com/google/uuid"
)

type (
	RepositoryID   string
	ConversationID string
	EpisodeID      string
)

type Harness string

const (
	HarnessPi  Harness = "pi"
	HarnessAGY Harness = "agy"
)

type SummaryStatus string

const (
	SummaryStatusPending   SummaryStatus = "pending"
	SummaryStatusPublished SummaryStatus = "published"
)

type VisibilityScope string

const (
	ScopeLanded  VisibilityScope = "landed"
	ScopeBranch  VisibilityScope = "branch"
	ScopeSession VisibilityScope = "session"
)

type Options struct {
	Home string `json:"home,omitempty"`
}

type Repository struct {
	ID           RepositoryID `json:"id,omitempty"`
	WorktreeRoot string       `json:"worktree_root"`
	GitCommonDir string       `json:"git_common_dir"`
	Origin       string       `json:"origin,omitempty"`
}

type ConversationKey struct {
	Harness    Harness `json:"harness"`
	ExternalID string  `json:"external_id"`
}

type Conversation struct {
	ID              ConversationID  `json:"id"`
	ConversationKey ConversationKey `json:"conversation_key"`
	CompactionEpoch int             `json:"compaction_epoch"`
	CreatedAt       time.Time       `json:"created_at"`
	UpdatedAt       time.Time       `json:"updated_at"`
}

type TranscriptEntryKind string

const (
	TranscriptEntryUser          TranscriptEntryKind = "user"
	TranscriptEntryAssistant     TranscriptEntryKind = "assistant"
	TranscriptEntryBranchSummary TranscriptEntryKind = "branch_summary"
	TranscriptEntryMutation      TranscriptEntryKind = "mutation"
	TranscriptEntryCommit        TranscriptEntryKind = "commit"
)

type TranscriptEntry struct {
	Position  int                 `json:"position"`
	Kind      TranscriptEntryKind `json:"kind"`
	Text      string              `json:"text,omitempty"`
	Operation string              `json:"operation,omitempty"`
	Path      string              `json:"path,omitempty"`
	Status    string              `json:"status,omitempty"`
	Error     string              `json:"error,omitempty"`
	CommitSHA string              `json:"commit_sha,omitempty"`
	Matched   bool                `json:"matched,omitempty"`
}

type EpisodeFileInput struct {
	RepositoryRoot string `json:"repository_root"`
	Path           string `json:"path"`
	BaseSHA        string `json:"base_sha,omitempty"`
}

type EpisodeCommitInput struct {
	RepositoryRoot string `json:"repository_root"`
	SHA            string `json:"sha"`
	Branch         string `json:"branch,omitempty"`
}

type BumpCompactionRequest struct {
	ConversationKey ConversationKey `json:"conversation_key"`
}

type ConversationBoundariesRequest struct {
	ConversationKey ConversationKey `json:"conversation_key"`
}

type CreateEpisodeRequest struct {
	ConversationKey ConversationKey      `json:"conversation_key"`
	BoundaryCursor  string               `json:"boundary_cursor"`
	CompactionEpoch *int                 `json:"compaction_epoch,omitempty"`
	StartedAt       time.Time            `json:"started_at"`
	EndedAt         time.Time            `json:"ended_at"`
	Entries         []TranscriptEntry    `json:"entries"`
	Files           []EpisodeFileInput   `json:"files"`
	Commits         []EpisodeCommitInput `json:"commits,omitempty"`
}

type CreateEpisodeResult struct {
	Episode        Episode `json:"episode"`
	Created        bool    `json:"created"`
	RebasedCommits int     `json:"rebased_commits,omitempty"`
	LinkedEpisodes int     `json:"linked_episodes,omitempty"`
}

type SyncRebasesRequest struct {
	RepositoryRoot  string           `json:"repository_root"`
	ConversationKey *ConversationKey `json:"conversation_key,omitempty"`
	CommitSHAs      []string         `json:"commit_shas,omitempty"`
}

type SyncRebasesResult struct {
	RepositoryID   RepositoryID `json:"repository_id"`
	UpdatedCommits int          `json:"updated_commits"`
	LinkedEpisodes int          `json:"linked_episodes,omitempty"`
}

type ListPendingRequest struct {
	Limit int `json:"limit,omitempty"`
}

type PublishEpisodeRequest struct {
	EpisodeID EpisodeID `json:"episode_id"`
	L1        string    `json:"l1"`
	L2        string    `json:"l2"`
}

type ReconcileRepositoryRequest struct {
	RepositoryRoot string `json:"repository_root"`
	BatchLimit     int    `json:"batch_limit,omitempty"`
}

type ReconcileResult struct {
	RepositoryID RepositoryID `json:"repository_id"`
	Checked      int          `json:"checked"`
	Landed       int          `json:"landed"`
}

type ContextRequest struct {
	RepositoryID    RepositoryID     `json:"repository_id,omitempty"`
	RepositoryRoot  string           `json:"repository_root,omitempty"`
	Paths           []string         `json:"paths"`
	ConversationKey *ConversationKey `json:"conversation_key,omitempty"`
	HeadSHA         string           `json:"head_sha,omitempty"`
}

type EpisodeRequest struct {
	EpisodeID EpisodeID `json:"episode_id"`
}

type TranscriptRequest struct {
	EpisodeID EpisodeID `json:"episode_id"`
	Query     string    `json:"query,omitempty"`
	Offset    int       `json:"offset,omitempty"`
}

type SearchPathRequest struct {
	RepositoryID    RepositoryID     `json:"repository_id,omitempty"`
	RepositoryRoot  string           `json:"repository_root,omitempty"`
	Path            string           `json:"path"`
	Query           string           `json:"query"`
	ConversationKey *ConversationKey `json:"conversation_key,omitempty"`
	HeadSHA         string           `json:"head_sha,omitempty"`
}

type EpisodeFileDetail struct {
	RepositoryID    RepositoryID `json:"repository_id"`
	RepositoryLabel string       `json:"repository_label,omitempty"`
	Path            string       `json:"path"`
	BaseSHA         string       `json:"base_sha,omitempty"`
	Landed          bool         `json:"landed"`
}

type EpisodeCommitDetail struct {
	RepositoryID    RepositoryID `json:"repository_id"`
	RepositoryLabel string       `json:"repository_label,omitempty"`
	OriginalSHA     string       `json:"original_sha"`
	CurrentSHA      string       `json:"current_sha"`
	Subject         string       `json:"subject,omitempty"`
	Branch          string       `json:"branch,omitempty"`
	LandedSHA       string       `json:"landed_sha,omitempty"`
}

type Episode struct {
	ID              EpisodeID             `json:"id"`
	ConversationID  ConversationID        `json:"conversation_id"`
	ConversationKey ConversationKey       `json:"conversation_key"`
	Harness         Harness               `json:"harness"`
	BoundaryCursor  string                `json:"boundary_cursor"`
	CompactionEpoch int                   `json:"compaction_epoch"`
	SummaryStatus   SummaryStatus         `json:"summary_status"`
	L1              string                `json:"l1,omitempty"`
	L2              string                `json:"l2,omitempty"`
	Files           []EpisodeFileDetail   `json:"files"`
	Commits         []EpisodeCommitDetail `json:"commits,omitempty"`
	EntryCount      int                   `json:"entry_count"`
	StartedAt       time.Time             `json:"started_at"`
	EndedAt         time.Time             `json:"ended_at"`
	CreatedAt       time.Time             `json:"created_at"`
	PublishedAt     *time.Time            `json:"published_at,omitempty"`
}

type PendingEpisode struct {
	Episode Episode           `json:"episode"`
	Entries []TranscriptEntry `json:"entries"`
}

type EpisodeSummary struct {
	EpisodeID     EpisodeID       `json:"episode_id"`
	EndedAt       time.Time       `json:"ended_at"`
	Harness       Harness         `json:"harness"`
	SummaryStatus SummaryStatus   `json:"summary_status"`
	Scope         VisibilityScope `json:"scope"`
	L1            string          `json:"l1"`
}

type FileContext struct {
	Path     string           `json:"path"`
	Episodes []EpisodeSummary `json:"episodes"`
}

type EpisodeDetail struct {
	EpisodeID       EpisodeID             `json:"episode_id"`
	ConversationID  ConversationID        `json:"conversation_id"`
	ConversationKey ConversationKey       `json:"conversation_key"`
	Harness         Harness               `json:"harness"`
	SummaryStatus   SummaryStatus         `json:"summary_status"`
	L1              string                `json:"l1"`
	L2              string                `json:"l2"`
	Files           []EpisodeFileDetail   `json:"files"`
	Commits         []EpisodeCommitDetail `json:"commits,omitempty"`
	EntryCount      int                   `json:"entry_count"`
	StartedAt       time.Time             `json:"started_at"`
	EndedAt         time.Time             `json:"ended_at"`
}

type TranscriptView struct {
	EpisodeID  EpisodeID         `json:"episode_id"`
	Query      string            `json:"query,omitempty"`
	Entries    []TranscriptEntry `json:"entries"`
	NextOffset *int              `json:"next_offset,omitempty"`
	TotalCount int               `json:"total_count"`
}

type SearchHit struct {
	EpisodeID EpisodeID         `json:"episode_id"`
	EndedAt   time.Time         `json:"ended_at"`
	Harness   Harness           `json:"harness"`
	Scope     VisibilityScope   `json:"scope"`
	L1        string            `json:"l1"`
	Entries   []TranscriptEntry `json:"entries"`
}

type SearchPathResult struct {
	RepositoryID RepositoryID `json:"repository_id"`
	Path         string       `json:"path"`
	Query        string       `json:"query"`
	Hits         []SearchHit  `json:"hits"`
}

type StatusSummary struct {
	Repositories      int `json:"repositories"`
	Conversations     int `json:"conversations"`
	PublishedEpisodes int `json:"published_episodes"`
	PendingEpisodes   int `json:"pending_episodes"`
	LandedCommits     int `json:"landed_commits"`
	UnlandedCommits   int `json:"unlanded_commits"`
}

func newRepositoryID() (RepositoryID, error) {
	id, err := newUUIDv7()
	return RepositoryID(id), err
}

func newConversationID() (ConversationID, error) {
	id, err := newUUIDv7()
	return ConversationID(id), err
}

func newEpisodeID() (EpisodeID, error) {
	id, err := newUUIDv7()
	return EpisodeID(id), err
}

func newUUIDv7() (string, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return "", err
	}
	return id.String(), nil
}
