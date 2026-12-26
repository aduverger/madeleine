package madeleine

import (
	"time"

	"github.com/google/uuid"
)

type (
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

type EpisodeCategory string

const (
	CategoryIncident EpisodeCategory = "incident"
	CategoryDecision EpisodeCategory = "decision"
	CategoryChange   EpisodeCategory = "change"
	CategoryRoutine  EpisodeCategory = "routine"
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

type TranscriptEntryInput struct {
	Kind      TranscriptEntryKind `json:"kind"`
	Text      string              `json:"text,omitempty"`
	Operation string              `json:"operation,omitempty"`
	Path      string              `json:"path,omitempty"`
	Status    string              `json:"status,omitempty"`
	Error     string              `json:"error,omitempty"`
}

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
}

type TurnWorktree struct {
	RepositoryRoot string `json:"repository_root"`
	PreviousHead   string `json:"previous_head,omitempty"`
}

type TurnSlice struct {
	BoundaryCursor string                 `json:"boundary_cursor"`
	StartedAt      time.Time              `json:"started_at"`
	EndedAt        time.Time              `json:"ended_at"`
	Entries        []TranscriptEntryInput `json:"entries"`
	Files          []EpisodeFileInput     `json:"files"`
}

type ObserveTurnRequest struct {
	ConversationKey ConversationKey `json:"conversation_key"`
	TurnStartedAt   time.Time       `json:"turn_started_at,omitzero"`
	Worktrees       []TurnWorktree  `json:"worktrees"`
	Slice           *TurnSlice      `json:"slice,omitempty"`
}

type ObserveTurnResult struct {
	Episode               *Episode          `json:"episode,omitempty"`
	Created               bool              `json:"created"`
	RebasedCommits        int               `json:"rebased_commits,omitempty"`
	LinkedEpisodes        int               `json:"linked_episodes,omitempty"`
	CurrentHeadByWorktree map[string]string `json:"current_head_by_worktree,omitempty"`
}

type RecordCheckpointRequest struct {
	ConversationKey ConversationKey `json:"conversation_key"`
	Slice           *TurnSlice      `json:"slice,omitempty"`
}

type RecordCheckpointResult struct {
	Conversation Conversation `json:"conversation"`
	Episode      *Episode     `json:"episode,omitempty"`
	Created      bool         `json:"created"`
}

type ReconcileResult struct {
	Checked int `json:"checked"`
	Landed  int `json:"landed"`
}

type ContextRequest struct {
	RepositoryRoot    string           `json:"repository_root,omitempty"`
	Path              string           `json:"path"`
	ConversationKey   *ConversationKey `json:"conversation_key,omitempty"`
	ExcludeEpisodeIDs []EpisodeID      `json:"exclude_episode_ids,omitempty"`
}

type TranscriptRequest struct {
	EpisodeID EpisodeID `json:"episode_id"`
	Query     string    `json:"query,omitempty"`
	Offset    int       `json:"offset,omitempty"`
}

type SearchRequest struct {
	RepositoryRoot  string           `json:"repository_root,omitempty"`
	Path            string           `json:"path,omitempty"`
	Query           string           `json:"query"`
	ConversationKey *ConversationKey `json:"conversation_key,omitempty"`
}

type HistoryRequest struct {
	RepositoryRoot  string           `json:"repository_root,omitempty"`
	Path            string           `json:"path,omitempty"`
	ConversationKey *ConversationKey `json:"conversation_key,omitempty"`
	Offset          int              `json:"offset,omitempty"`
}

type EpisodeFileDetail struct {
	RepositoryLabel string `json:"repository_label,omitempty"`
	Path            string `json:"path"`
	Landed          bool   `json:"landed"`
}

type EpisodeCommitDetail struct {
	RepositoryLabel string `json:"repository_label,omitempty"`
	OriginalSHA     string `json:"original_sha"`
	CurrentSHA      string `json:"current_sha"`
	Subject         string `json:"subject,omitempty"`
	Branch          string `json:"branch,omitempty"`
	LandedSHA       string `json:"landed_sha,omitempty"`
}

type Episode struct {
	ID              EpisodeID             `json:"id"`
	ConversationID  ConversationID        `json:"conversation_id"`
	Harness         Harness               `json:"harness"`
	BoundaryCursor  string                `json:"boundary_cursor"`
	CompactionEpoch int                   `json:"compaction_epoch"`
	SummaryStatus   SummaryStatus         `json:"summary_status"`
	Category        EpisodeCategory       `json:"category"`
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
	Category      EpisodeCategory `json:"category"`
	Scope         VisibilityScope `json:"scope"`
	L1            string          `json:"l1"`
}

type FileContext struct {
	Path        string           `json:"path"`
	Episodes    []EpisodeSummary `json:"episodes"`
	HiddenCount int              `json:"hidden_count,omitempty"`
}

type TranscriptView struct {
	EpisodeID  EpisodeID         `json:"episode_id"`
	Query      string            `json:"query,omitempty"`
	Entries    []TranscriptEntry `json:"entries"`
	NextOffset *int              `json:"next_offset,omitempty"`
	TotalCount int               `json:"total_count"`
}

type SearchHit struct {
	EpisodeID      EpisodeID         `json:"episode_id"`
	EndedAt        time.Time         `json:"ended_at"`
	Harness        Harness           `json:"harness"`
	Scope          VisibilityScope   `json:"scope"`
	L1             string            `json:"l1"`
	SummarySnippet string            `json:"summary_snippet,omitempty"`
	Entries        []TranscriptEntry `json:"entries,omitempty"`
}

type SearchResult struct {
	RepositoryLabel string      `json:"repository_label,omitempty"`
	Path            string      `json:"path,omitempty"`
	Query           string      `json:"query"`
	Hits            []SearchHit `json:"hits"`
}

type HistoryResult struct {
	RepositoryLabel string           `json:"repository_label,omitempty"`
	Path            string           `json:"path,omitempty"`
	Episodes        []EpisodeSummary `json:"episodes"`
	NextOffset      *int             `json:"next_offset,omitempty"`
	TotalCount      int              `json:"total_count"`
}

type StatusSummary struct {
	Repositories      int `json:"repositories"`
	Conversations     int `json:"conversations"`
	PublishedEpisodes int `json:"published_episodes"`
	PendingEpisodes   int `json:"pending_episodes"`
	LandedCommits     int `json:"landed_commits"`
	UnlandedCommits   int `json:"unlanded_commits"`
}

func newRepositoryID() (string, error) {
	return newUUIDv7()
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
