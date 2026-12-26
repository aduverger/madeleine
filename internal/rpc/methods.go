package rpc

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/aduverger/madeleine/internal/format"
	"github.com/aduverger/madeleine/internal/madeleine"
)

type methodHandler func(context.Context, *madeleine.Service, json.RawMessage) (any, error)

type conversationBoundariesParams struct {
	ConversationKey madeleine.ConversationKey `json:"conversation_key"`
}

type listPendingParams struct {
	Limit int `json:"limit,omitempty"`
}

type publishEpisodeParams struct {
	EpisodeID   madeleine.EpisodeID `json:"episode_id"`
	RawResponse string              `json:"raw_response"`
}

type reconcileRepositoryParams struct {
	RepositoryRoot string `json:"repository_root"`
	BatchLimit     int    `json:"batch_limit,omitempty"`
}

type episodeParams struct {
	EpisodeID madeleine.EpisodeID `json:"episode_id"`
}

type observeTurnResponse struct {
	EpisodeID             madeleine.EpisodeID `json:"episode_id,omitempty"`
	Created               bool                `json:"created"`
	CurrentHeadByWorktree map[string]string   `json:"current_head_by_worktree,omitempty"`
}

type recordCheckpointResponse struct {
	EpisodeID madeleine.EpisodeID `json:"episode_id,omitempty"`
	Created   bool                `json:"created"`
}

type pendingEpisodeResponse struct {
	EpisodeID madeleine.EpisodeID `json:"episode_id"`
	Prompt    string              `json:"prompt"`
}

type publishEpisodeResponse struct {
	EpisodeID madeleine.EpisodeID `json:"episode_id"`
}

type contextResponse struct {
	EpisodeIDs []madeleine.EpisodeID `json:"episode_ids"`
	Rendered   string                `json:"rendered"`
}

type episodeResponse struct {
	EpisodeID     madeleine.EpisodeID     `json:"episode_id"`
	SummaryStatus madeleine.SummaryStatus `json:"summary_status"`
	Rendered      string                  `json:"rendered"`
}

type transcriptResponse struct {
	EpisodeID  madeleine.EpisodeID `json:"episode_id"`
	Query      string              `json:"query,omitempty"`
	NextOffset *int                `json:"next_offset,omitempty"`
	TotalCount int                 `json:"total_count"`
	Rendered   string              `json:"rendered"`
}

type searchEpisodesResponse struct {
	Path     string `json:"path,omitempty"`
	Query    string `json:"query"`
	HitCount int    `json:"hit_count"`
	Rendered string `json:"rendered"`
}

type historyEpisodesResponse struct {
	Path       string `json:"path,omitempty"`
	NextOffset *int   `json:"next_offset,omitempty"`
	TotalCount int    `json:"total_count"`
	Rendered   string `json:"rendered"`
}

var methodHandlers = map[string]methodHandler{
	"turn.observe":            observeTurn,
	"checkpoint.record":       recordCheckpoint,
	"conversation.boundaries": listConversationBoundaries,
	"episode.list_pending":    listPendingEpisodes,
	"episode.publish":         publishEpisode,
	"repository.reconcile":    reconcileRepository,
	"context.for_path":        contextForPath,
	"episode.get":             getEpisode,
	"transcript.get":          getTranscript,
	"episode.history":         historyEpisodes,
	"episode.search":          searchEpisodes,
}

func observeTurn(ctx context.Context, service *madeleine.Service, params json.RawMessage) (any, error) {
	var request madeleine.ObserveTurnRequest
	if err := decodeParams(params, &request); err != nil {
		return nil, err
	}
	res, err := service.ObserveTurn(ctx, request)
	if err != nil {
		return nil, err
	}
	out := observeTurnResponse{
		Created:               res.Created,
		CurrentHeadByWorktree: res.CurrentHeadByWorktree,
	}
	if res.Episode != nil {
		out.EpisodeID = res.Episode.ID
	}
	return out, nil
}

func recordCheckpoint(ctx context.Context, service *madeleine.Service, params json.RawMessage) (any, error) {
	var request madeleine.RecordCheckpointRequest
	if err := decodeParams(params, &request); err != nil {
		return nil, err
	}
	res, err := service.RecordCheckpoint(ctx, request)
	if err != nil {
		return nil, err
	}
	out := recordCheckpointResponse{Created: res.Created}
	if res.Episode != nil {
		out.EpisodeID = res.Episode.ID
	}
	return out, nil
}

func listConversationBoundaries(ctx context.Context, service *madeleine.Service, params json.RawMessage) (any, error) {
	var request conversationBoundariesParams
	if err := decodeParams(params, &request); err != nil {
		return nil, err
	}
	return service.ListConversationBoundaries(ctx, request.ConversationKey)
}

func listPendingEpisodes(ctx context.Context, service *madeleine.Service, params json.RawMessage) (any, error) {
	var request listPendingParams
	if err := decodeParams(params, &request); err != nil {
		return nil, err
	}
	pending, err := service.ListPendingEpisodes(ctx, request.Limit)
	if err != nil {
		return nil, err
	}
	result := make([]pendingEpisodeResponse, len(pending))
	for i, item := range pending {
		result[i] = pendingEpisodeResponse{
			EpisodeID: item.Episode.ID,
			Prompt:    format.BuildSummaryPrompt(item),
		}
	}
	return result, nil
}

func publishEpisode(ctx context.Context, service *madeleine.Service, params json.RawMessage) (any, error) {
	var request publishEpisodeParams
	if err := decodeParams(params, &request); err != nil {
		return nil, err
	}
	l1, l2, category, err := format.ParseSummary([]byte(request.RawResponse))
	if err != nil {
		return nil, err
	}
	ep, err := service.PublishEpisodeSummary(ctx, request.EpisodeID, l1, l2, category)
	if err != nil {
		return nil, err
	}
	return publishEpisodeResponse{EpisodeID: ep.ID}, nil
}

func reconcileRepository(ctx context.Context, service *madeleine.Service, params json.RawMessage) (any, error) {
	var request reconcileRepositoryParams
	if err := decodeParams(params, &request); err != nil {
		return nil, err
	}
	return service.ReconcileRepository(ctx, request.RepositoryRoot, request.BatchLimit)
}

func contextForPath(ctx context.Context, service *madeleine.Service, params json.RawMessage) (any, error) {
	var request madeleine.ContextRequest
	if err := decodeParams(params, &request); err != nil {
		return nil, err
	}
	fc, err := service.ContextForPath(ctx, request)
	if err != nil {
		return nil, err
	}
	episodeIDs := make([]madeleine.EpisodeID, len(fc.Episodes))
	for i, ep := range fc.Episodes {
		episodeIDs[i] = ep.EpisodeID
	}
	return contextResponse{
		EpisodeIDs: episodeIDs,
		Rendered:   format.RenderContext([]madeleine.FileContext{fc}),
	}, nil
}

func getEpisode(ctx context.Context, service *madeleine.Service, params json.RawMessage) (any, error) {
	var request episodeParams
	if err := decodeParams(params, &request); err != nil {
		return nil, err
	}
	ep, err := service.GetEpisode(ctx, request.EpisodeID)
	if err != nil {
		return nil, err
	}
	return episodeResponse{
		EpisodeID:     ep.ID,
		SummaryStatus: ep.SummaryStatus,
		Rendered:      format.RenderEpisode(ep),
	}, nil
}

func getTranscript(ctx context.Context, service *madeleine.Service, params json.RawMessage) (any, error) {
	var request madeleine.TranscriptRequest
	if err := decodeParams(params, &request); err != nil {
		return nil, err
	}
	view, err := service.GetTranscript(ctx, request)
	if err != nil {
		return nil, err
	}
	rendered, fitted := format.RenderTranscript(view)
	return transcriptResponse{
		EpisodeID:  fitted.EpisodeID,
		Query:      fitted.Query,
		NextOffset: fitted.NextOffset,
		TotalCount: fitted.TotalCount,
		Rendered:   rendered,
	}, nil
}

func historyEpisodes(ctx context.Context, service *madeleine.Service, params json.RawMessage) (any, error) {
	var request madeleine.HistoryRequest
	if err := decodeParams(params, &request); err != nil {
		return nil, err
	}
	result, err := service.HistoryEpisodes(ctx, request)
	if err != nil {
		return nil, err
	}
	return historyEpisodesResponse{
		Path:       result.Path,
		NextOffset: result.NextOffset,
		TotalCount: result.TotalCount,
		Rendered:   format.RenderHistory(result),
	}, nil
}

func searchEpisodes(ctx context.Context, service *madeleine.Service, params json.RawMessage) (any, error) {
	var request madeleine.SearchRequest
	if err := decodeParams(params, &request); err != nil {
		return nil, err
	}
	result, err := service.SearchEpisodes(ctx, request)
	if err != nil {
		return nil, err
	}
	return searchEpisodesResponse{
		Path:     result.Path,
		Query:    result.Query,
		HitCount: len(result.Hits),
		Rendered: format.RenderSearch(result),
	}, nil
}

func decodeParams(params json.RawMessage, destination any) error {
	if err := json.Unmarshal(params, destination); err != nil {
		return fmt.Errorf("%w: params do not match the method", errInvalidParams)
	}
	return nil
}
