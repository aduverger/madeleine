package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/aduverger/madeleine/internal/format"
	"github.com/aduverger/madeleine/internal/madeleine"
)

const (
	defaultProtocolVersion = "2025-03-26"
	maxScannerTokenBytes   = 4 * 1024 * 1024
)

type Server struct {
	service *madeleine.Service
	version string
	workDir string
}

func NewServer(service *madeleine.Service, version, workDir string) *Server {
	if version == "" {
		version = "dev"
	}
	return &Server{
		service: service,
		version: version,
		workDir: workDir,
	}
}

type jsonRPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type jsonRPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *jsonRPCError   `json:"error,omitempty"`
}

type jsonRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type initializeParams struct {
	ProtocolVersion string `json:"protocolVersion"`
}

type toolDefinition struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

type toolCallParams struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

type toolContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type toolCallResult struct {
	Content []toolContent `json:"content"`
	IsError bool          `json:"isError,omitempty"`
}

func (s *Server) Serve(ctx context.Context, input io.Reader, output io.Writer) error {
	scanner := bufio.NewScanner(input)
	scanner.Buffer(make([]byte, 64*1024), maxScannerTokenBytes)

	encoder := json.NewEncoder(output)
	encoder.SetEscapeHTML(false)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}

		var req jsonRPCRequest
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			if encErr := encoder.Encode(jsonRPCResponse{
				JSONRPC: "2.0",
				ID:      json.RawMessage("null"),
				Error:   &jsonRPCError{Code: -32700, Message: "parse error"},
			}); encErr != nil {
				return encErr
			}
			continue
		}

		if len(req.ID) == 0 || string(req.ID) == "null" {
			// Notification: do not emit a response.
			continue
		}

		resp := s.handleRequest(ctx, req)
		if err := encoder.Encode(resp); err != nil {
			return err
		}
	}
	return scanner.Err()
}

func (s *Server) handleRequest(ctx context.Context, req jsonRPCRequest) jsonRPCResponse {
	if req.JSONRPC != "" && req.JSONRPC != "2.0" {
		return errorResponse(req.ID, -32600, "invalid JSON-RPC version")
	}

	switch req.Method {
	case "initialize":
		return s.handleInitialize(req)
	case "ping":
		return successResponse(req.ID, map[string]any{})
	case "tools/list":
		return successResponse(req.ID, map[string]any{"tools": toolDefinitions()})
	case "tools/call":
		return s.handleToolCall(ctx, req)
	default:
		return errorResponse(req.ID, -32601, fmt.Sprintf("method %q not found", req.Method))
	}
}

func (s *Server) handleInitialize(req jsonRPCRequest) jsonRPCResponse {
	protocolVersion := defaultProtocolVersion
	if len(req.Params) > 0 {
		var params initializeParams
		if err := json.Unmarshal(req.Params, &params); err == nil && params.ProtocolVersion != "" {
			switch params.ProtocolVersion {
			case "2024-11-05", "2025-03-26", "2025-06-18":
				protocolVersion = params.ProtocolVersion
			}
		}
	}
	return successResponse(req.ID, map[string]any{
		"protocolVersion": protocolVersion,
		"capabilities": map[string]any{
			"tools": map[string]any{},
		},
		"serverInfo": map[string]any{
			"name":    "madeleine",
			"version": s.version,
		},
	})
}

func (s *Server) handleToolCall(ctx context.Context, req jsonRPCRequest) jsonRPCResponse {
	var params toolCallParams
	if err := json.Unmarshal(req.Params, &params); err != nil || params.Name == "" {
		return errorResponse(req.ID, -32602, "invalid tools/call parameters")
	}

	var result toolCallResult
	switch params.Name {
	case "madeleine_episode":
		result = s.callEpisode(ctx, params.Arguments)
	case "madeleine_transcript":
		result = s.callTranscript(ctx, params.Arguments)
	case "madeleine_history":
		result = s.callHistory(ctx, params.Arguments)
	case "madeleine_search":
		result = s.callSearch(ctx, params.Arguments)
	default:
		return errorResponse(req.ID, -32602, fmt.Sprintf("unknown tool %q", params.Name))
	}
	return successResponse(req.ID, result)
}

func (s *Server) callEpisode(ctx context.Context, rawArgs json.RawMessage) toolCallResult {
	var args struct {
		EpisodeID string `json:"episode_id"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil || strings.TrimSpace(args.EpisodeID) == "" {
		return toolError("episode_id is required")
	}

	episode, err := s.service.GetEpisode(ctx, madeleine.EpisodeID(strings.TrimSpace(args.EpisodeID)))
	if err != nil {
		return toolError(friendlyToolError(err))
	}
	return toolText(format.RenderEpisode(episode))
}

func (s *Server) callTranscript(ctx context.Context, rawArgs json.RawMessage) toolCallResult {
	var args struct {
		EpisodeID string `json:"episode_id"`
		Query     string `json:"query"`
		Offset    int    `json:"offset"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil || strings.TrimSpace(args.EpisodeID) == "" {
		return toolError("episode_id is required")
	}
	if args.Offset < 0 {
		return toolError("offset must be non-negative")
	}

	view, err := s.service.GetTranscript(ctx, madeleine.TranscriptRequest{
		EpisodeID: madeleine.EpisodeID(strings.TrimSpace(args.EpisodeID)),
		Query:     args.Query,
		Offset:    args.Offset,
	})
	if err != nil {
		return toolError(friendlyToolError(err))
	}
	rendered, _ := format.RenderTranscript(view)
	return toolText(rendered)
}

func (s *Server) callHistory(ctx context.Context, rawArgs json.RawMessage) toolCallResult {
	var args struct {
		Path           string `json:"path"`
		RepositoryRoot string `json:"repository_root"`
		Offset         int    `json:"offset"`
	}
	if len(bytes.TrimSpace(rawArgs)) > 0 {
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return toolError("invalid request parameters")
		}
	}
	if args.Offset < 0 {
		return toolError("offset must be non-negative")
	}

	repoRoot, targetPath := s.resolveScope(args.RepositoryRoot, args.Path)
	result, err := s.service.HistoryEpisodes(ctx, madeleine.HistoryRequest{
		RepositoryRoot: repoRoot,
		Path:           targetPath,
		Offset:         args.Offset,
	})
	if err != nil {
		return toolError(friendlyToolError(err))
	}
	return toolText(format.RenderHistory(result))
}

func (s *Server) callSearch(ctx context.Context, rawArgs json.RawMessage) toolCallResult {
	var args struct {
		Path           string `json:"path"`
		Query          string `json:"query"`
		RepositoryRoot string `json:"repository_root"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil || strings.TrimSpace(args.Query) == "" {
		return toolError("query is required")
	}

	repoRoot, targetPath := s.resolveScope(args.RepositoryRoot, args.Path)
	result, err := s.service.SearchEpisodes(ctx, madeleine.SearchRequest{
		RepositoryRoot: repoRoot,
		Path:           targetPath,
		Query:          args.Query,
	})
	if err != nil {
		return toolError(friendlyToolError(err))
	}
	return toolText(format.RenderSearch(result))
}

func (s *Server) resolveScope(rawRepo, rawPath string) (string, string) {
	targetPath := strings.TrimSpace(rawPath)
	repoRoot := strings.TrimSpace(rawRepo)
	if targetPath != "" {
		if repoRoot == "" && !filepath.IsAbs(targetPath) && s.workDir != "" {
			targetPath = filepath.Join(s.workDir, targetPath)
		}
		return repoRoot, targetPath
	}
	if repoRoot == "" {
		repoRoot = s.workDir
	}
	return repoRoot, ""
}

func toolDefinitions() []toolDefinition {
	return []toolDefinition{
		{
			Name:        "madeleine_episode",
			Description: "Fetch the L2 implementation brief, commits, modified paths, and metadata for a Madeleine Episode ID.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"episode_id": map[string]any{
						"type":        "string",
						"description": "Episode ID returned in <madeleine-context>.",
					},
				},
				"required":             []string{"episode_id"},
				"additionalProperties": false,
			},
		},
		{
			Name:        "madeleine_transcript",
			Description: "Read or FTS5-search the verbatim sanitized Transcript of a Madeleine Episode. Pass query to retrieve matching turns plus +/-1 neighbor context, or offset to page sequentially.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"episode_id": map[string]any{
						"type":        "string",
						"description": "Episode ID to inspect.",
					},
					"query": map[string]any{
						"type":        "string",
						"description": "Optional FTS5 search query within the Episode's transcript.",
					},
					"offset": map[string]any{
						"type":        "integer",
						"minimum":     0,
						"description": "Optional entry offset for sequential paging when query is omitted.",
					},
				},
				"required":             []string{"episode_id"},
				"additionalProperties": false,
			},
		},
		{
			Name:        "madeleine_history",
			Description: "List eligible Madeleine Episodes chronologically (newest first) with their L1 summaries and categories, optionally scoped to a specific file path. Use offset to browse additional episodes beyond the ones injected on read.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path": map[string]any{
						"type":        "string",
						"description": "Optional absolute or repository-relative file path. Omit to list episodes across the whole repository.",
					},
					"repository_root": map[string]any{
						"type":        "string",
						"description": "Optional Git repository root (defaults to the server working directory when path is omitted or relative).",
					},
					"offset": map[string]any{
						"type":        "integer",
						"minimum":     0,
						"description": "Optional non-negative episode offset for chronological pagination.",
					},
				},
				"additionalProperties": false,
			},
		},
		{
			Name:        "madeleine_search",
			Description: "Run an FTS5 search across eligible Madeleine Episode summaries (L1/L2) and transcripts in a repository, optionally scoped to a specific file path.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path": map[string]any{
						"type":        "string",
						"description": "Optional absolute or repository-relative file path. Omit to search across the whole repository.",
					},
					"query": map[string]any{
						"type":        "string",
						"description": "Search terms to match inside eligible Episode summaries and transcripts.",
					},
					"repository_root": map[string]any{
						"type":        "string",
						"description": "Optional Git repository root (defaults to the server working directory when path is omitted or relative).",
					},
				},
				"required":             []string{"query"},
				"additionalProperties": false,
			},
		},
	}
}

func successResponse(id json.RawMessage, result any) jsonRPCResponse {
	return jsonRPCResponse{JSONRPC: "2.0", ID: id, Result: result}
}

func errorResponse(id json.RawMessage, code int, message string) jsonRPCResponse {
	return jsonRPCResponse{
		JSONRPC: "2.0",
		ID:      id,
		Error:   &jsonRPCError{Code: code, Message: message},
	}
}

func toolText(text string) toolCallResult {
	return toolCallResult{
		Content: []toolContent{{Type: "text", Text: text}},
	}
}

func toolError(message string) toolCallResult {
	return toolCallResult{
		Content: []toolContent{{Type: "text", Text: message}},
		IsError: true,
	}
}

func friendlyToolError(err error) string {
	switch {
	case errors.Is(err, madeleine.ErrNotFound):
		return "requested Madeleine episode was not found"
	case errors.Is(err, madeleine.ErrNotGitRepository):
		return "path is not inside a Git repository"
	case errors.Is(err, madeleine.ErrOutsideRepository):
		return "path is outside the repository"
	case errors.Is(err, madeleine.ErrInvalidState):
		return "invalid request parameters"
	default:
		return "failed to retrieve Madeleine memory"
	}
}
