import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";
import { Type } from "typebox";

import { AdapterError, type RenderedSearchResult, type SearchEpisodesRequest } from "./rpc.ts";
import { resolvePiToolPath, type WorkspaceTracker } from "./workspace.ts";

interface SearchClient {
  searchEpisodes(request: SearchEpisodesRequest, signal?: AbortSignal): Promise<RenderedSearchResult>;
}

export function registerSearchTool(
  pi: ExtensionAPI,
  client: SearchClient,
  workspace: WorkspaceTracker,
  isEnabled: () => boolean,
  currentExternalID: () => string,
): void {
  pi.registerTool({
    name: "madeleine_search",
    label: "Madeleine Search",
    description:
      "Search across eligible Madeleine Episode summaries (L1/L2) and transcripts in a repository using SQLite FTS5, optionally scoped to a specific file path.",
    parameters: Type.Object(
      {
        path: Type.Optional(
          Type.String({
            description: "Optional absolute or workspace-relative file path; omit to search across the whole repository",
          }),
        ),
        query: Type.String({
          description: "Search terms to match inside eligible Episode summaries and transcripts",
        }),
        repository_root: Type.Optional(
          Type.String({
            description: "Optional Git repository root directory (defaults to the current workspace)",
          }),
        ),
      },
      { additionalProperties: false },
    ),
    async execute(_toolCallID, params, signal, _onUpdate, ctx) {
      if (!isEnabled()) throw new Error("Madeleine is unavailable for this session.");

      const query = params.query.trim();
      if (!query) throw new Error("Search query must not be empty.");

      const rawPath = params.path?.trim() ?? "";
      const rawRepoRoot = params.repository_root?.trim() ?? "";

      let resolvedRepoTarget: string | undefined;
      let resolvedPath: string | undefined;
      try {
        if (rawRepoRoot) {
          resolvedRepoTarget = await resolvePiToolPath(rawRepoRoot, ctx.cwd);
        }
        if (rawPath) {
          resolvedPath = await resolvePiToolPath(rawPath, resolvedRepoTarget ?? ctx.cwd);
        }
      } catch {
        throw new Error("Madeleine could not resolve that path.");
      }

      const worktreeTarget = resolvedRepoTarget ?? resolvedPath ?? ctx.cwd;
      const worktree = await workspace.resolveForPath(worktreeTarget, signal);
      if (!worktree) {
        throw new Error("Path is not inside a Git repository.");
      }

      try {
        const externalID = currentExternalID();
        const res = await client.searchEpisodes(
          {
            repository_root: worktree.worktreeRoot,
            ...(resolvedPath ? { path: resolvedPath } : {}),
            query,
            ...(externalID
              ? { conversation_key: { harness: "pi", external_id: externalID } }
              : {}),
          },
          signal,
        );
        return {
          content: [{ type: "text" as const, text: res.rendered }],
          details: {
            ...(res.path !== undefined ? { path: res.path } : {}),
            query: res.query,
            hit_count: res.hit_count,
          },
        };
      } catch (error) {
        throw new Error(toolErrorMessage(error));
      }
    },
  });
}

function toolErrorMessage(error: unknown): string {
  if (
    error instanceof AdapterError &&
    ["not_git_repository", "outside_repository"].includes(error.code ?? "")
  ) {
    return "Path is not inside a Git repository.";
  }
  return "Madeleine could not search that repository.";
}
