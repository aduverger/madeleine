package rpc

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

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

type pendingEpisodeResponse struct {
	Episode madeleine.Episode `json:"episode"`
	Prompt  string            `json:"prompt"`
}

type publishEpisodeParams struct {
	EpisodeID   madeleine.EpisodeID `json:"episode_id"`
	RawResponse string              `json:"raw_response,omitempty"`
	L1          string              `json:"l1,omitempty"`
	L2          string              `json:"l2,omitempty"`
}

type reconcileRepositoryParams struct {
	RepositoryRoot string `json:"repository_root"`
	BatchLimit     int    `json:"batch_limit,omitempty"`
}

type contextResponse struct {
	Path     string                     `json:"path"`
	Episodes []madeleine.EpisodeSummary `json:"episodes"`
	Rendered string                     `json:"rendered"`
}

type episodeParams struct {
	EpisodeID madeleine.EpisodeID `json:"episode_id"`
}

type episodeResponse struct {
	Episode  madeleine.Episode `json:"episode"`
	Rendered string            `json:"rendered"`
}

type transcriptResponse struct {
	Transcript madeleine.TranscriptView `json:"transcript"`
	Rendered   string                   `json:"rendered"`
}

type searchPathResponse struct {
	Result   madeleine.SearchPathResult `json:"result"`
	Rendered string                     `json:"rendered"`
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
	"path.search":             searchPath,
}

func observeTurn(ctx context.Context, service *madeleine.Service, params json.RawMessage) (any, error) {
	var request madeleine.ObserveTurnRequest
	if err := decodeParams(params, &request); err != nil {
		return nil, err
	}
	return service.ObserveTurn(ctx, request)
}

func recordCheckpoint(ctx context.Context, service *madeleine.Service, params json.RawMessage) (any, error) {
	var request madeleine.RecordCheckpointRequest
	if err := decodeParams(params, &request); err != nil {
		return nil, err
	}
	return service.RecordCheckpoint(ctx, request)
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
			Episode: item.Episode,
			Prompt:  format.BuildSummaryPrompt(item),
		}
	}
	return result, nil
}

func publishEpisode(ctx context.Context, service *madeleine.Service, params json.RawMessage) (any, error) {
	var request publishEpisodeParams
	if err := decodeParams(params, &request); err != nil {
		return nil, err
	}
	l1, l2 := request.L1, request.L2
	if strings.TrimSpace(request.RawResponse) != "" {
		if strings.TrimSpace(l1) != "" || strings.TrimSpace(l2) != "" {
			return nil, fmt.Errorf("%w: raw_response cannot be combined with l1 or l2", madeleine.ErrInvalidState)
		}
		var err error
		l1, l2, err = format.ParseSummary([]byte(request.RawResponse))
		if err != nil {
			return nil, err
		}
	}
	return service.PublishEpisodeSummary(ctx, request.EpisodeID, l1, l2)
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
	return contextResponse{
		Path:     fc.Path,
		Episodes: fc.Episodes,
		Rendered: format.RenderContext([]madeleine.FileContext{fc}),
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
		Episode:  ep,
		Rendered: format.RenderEpisode(ep),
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
		Transcript: fitted,
		Rendered:   rendered,
	}, nil
}

func searchPath(ctx context.Context, service *madeleine.Service, params json.RawMessage) (any, error) {
	var request madeleine.SearchPathRequest
	if err := decodeParams(params, &request); err != nil {
		return nil, err
	}
	result, err := service.SearchPath(ctx, request)
	if err != nil {
		return nil, err
	}
	return searchPathResponse{
		Result:   result,
		Rendered: format.RenderSearch(result),
	}, nil
}

func decodeParams(params json.RawMessage, destination any) error {
	if err := json.Unmarshal(params, destination); err != nil {
		return fmt.Errorf("%w: params do not match the method", errInvalidParams)
	}
	return nil
}
