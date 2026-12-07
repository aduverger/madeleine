package rpc

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/aduverger/madeleine/internal/madeleine"
)

type methodHandler func(context.Context, *madeleine.Service, json.RawMessage) (any, error)

type resolveRepositoryParams struct {
	Path string `json:"path"`
}

var methodHandlers = map[string]methodHandler{
	"repository.resolve":           resolveRepository,
	"conversation.bump_compaction": bumpCompactionEpoch,
	"conversation.boundaries":      listConversationBoundaries,
	"episode.create":               createEpisode,
	"episode.sync_rebases":         syncRebases,
	"episode.list_pending":         listPendingEpisodes,
	"episode.publish":              publishEpisode,
	"repository.reconcile":         reconcileRepository,
	"context.for_paths":            contextForPaths,
	"episode.get":                  getEpisode,
	"transcript.get":               getTranscript,
	"path.search":                  searchPath,
}

func resolveRepository(ctx context.Context, service *madeleine.Service, params json.RawMessage) (any, error) {
	var request resolveRepositoryParams
	if err := decodeParams(params, &request); err != nil {
		return nil, err
	}
	return service.ResolveRepository(ctx, request.Path)
}

func bumpCompactionEpoch(ctx context.Context, service *madeleine.Service, params json.RawMessage) (any, error) {
	var request madeleine.BumpCompactionRequest
	if err := decodeParams(params, &request); err != nil {
		return nil, err
	}
	return service.BumpCompactionEpoch(ctx, request)
}

func listConversationBoundaries(ctx context.Context, service *madeleine.Service, params json.RawMessage) (any, error) {
	var request madeleine.ConversationBoundariesRequest
	if err := decodeParams(params, &request); err != nil {
		return nil, err
	}
	return service.ListConversationBoundaries(ctx, request)
}

func createEpisode(ctx context.Context, service *madeleine.Service, params json.RawMessage) (any, error) {
	var request madeleine.CreateEpisodeRequest
	if err := decodeParams(params, &request); err != nil {
		return nil, err
	}
	return service.CreateEpisode(ctx, request)
}

func syncRebases(ctx context.Context, service *madeleine.Service, params json.RawMessage) (any, error) {
	var request madeleine.SyncRebasesRequest
	if err := decodeParams(params, &request); err != nil {
		return nil, err
	}
	return service.SyncRebases(ctx, request)
}

func listPendingEpisodes(ctx context.Context, service *madeleine.Service, params json.RawMessage) (any, error) {
	var request madeleine.ListPendingRequest
	if err := decodeParams(params, &request); err != nil {
		return nil, err
	}
	return service.ListPendingEpisodes(ctx, request)
}

func publishEpisode(ctx context.Context, service *madeleine.Service, params json.RawMessage) (any, error) {
	var request madeleine.PublishEpisodeRequest
	if err := decodeParams(params, &request); err != nil {
		return nil, err
	}
	return service.PublishEpisodeSummary(ctx, request)
}

func reconcileRepository(ctx context.Context, service *madeleine.Service, params json.RawMessage) (any, error) {
	var request madeleine.ReconcileRepositoryRequest
	if err := decodeParams(params, &request); err != nil {
		return nil, err
	}
	return service.ReconcileRepository(ctx, request)
}

func contextForPaths(ctx context.Context, service *madeleine.Service, params json.RawMessage) (any, error) {
	var request madeleine.ContextRequest
	if err := decodeParams(params, &request); err != nil {
		return nil, err
	}
	return service.ContextForPaths(ctx, request)
}

func getEpisode(ctx context.Context, service *madeleine.Service, params json.RawMessage) (any, error) {
	var request madeleine.EpisodeRequest
	if err := decodeParams(params, &request); err != nil {
		return nil, err
	}
	return service.GetEpisode(ctx, request)
}

func getTranscript(ctx context.Context, service *madeleine.Service, params json.RawMessage) (any, error) {
	var request madeleine.TranscriptRequest
	if err := decodeParams(params, &request); err != nil {
		return nil, err
	}
	return service.GetTranscript(ctx, request)
}

func searchPath(ctx context.Context, service *madeleine.Service, params json.RawMessage) (any, error) {
	var request madeleine.SearchPathRequest
	if err := decodeParams(params, &request); err != nil {
		return nil, err
	}
	return service.SearchPath(ctx, request)
}

func decodeParams(params json.RawMessage, destination any) error {
	if err := json.Unmarshal(params, destination); err != nil {
		return fmt.Errorf("%w: params do not match the method", errInvalidParams)
	}
	return nil
}
