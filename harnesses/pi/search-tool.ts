import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";
import { Type } from "typebox";

import { renderSearchResult } from "./render.ts";
import { AdapterError, type SearchPathRequest, type SearchPathResult } from "./rpc.ts";
import { resolvePiToolPath, type WorkspaceTracker } from "./workspace.ts";

interface SearchClient {
  searchPath(request: SearchPathRequest, signal?: AbortSignal): Promise<SearchPathResult>;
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
      "Search across all eligible Madeleine Episode transcripts that modified a specific file path using SQLite FTS5.",
    parameters: Type.Object(
      {
        path: Type.String({ description: "Absolute or workspace-relative file path to search history for" }),
        query: Type.String({ description: "Search terms to match inside eligible Episode transcripts" }),
      },
      { additionalProperties: false },
    ),
    async execute(_toolCallID, params, signal, _onUpdate, ctx) {
      if (!isEnabled()) throw new Error("Madeleine is unavailable for this session.");

      const query = params.query.trim();
      if (!query) throw new Error("Search query must not be empty.");

      let resolvedPath: string;
      try {
        resolvedPath = await resolvePiToolPath(params.path, ctx.cwd);
      } catch {
        throw new Error("Madeleine could not resolve that path.");
      }

      const worktree = await workspace.resolveForPath(resolvedPath, signal);
      if (!worktree) {
        throw new Error("Path is not inside a Git repository.");
      }

      try {
        const externalID = currentExternalID();
        const result = await client.searchPath(
          {
            repository_id: worktree.repositoryID,
            repository_root: worktree.worktreeRoot,
            path: resolvedPath,
            query,
            ...(externalID
              ? { conversation_key: { harness: "pi", external_id: externalID } }
              : {}),
          },
          signal,
        );
        return {
          content: [{ type: "text" as const, text: renderSearchResult(result) }],
          details: {
            repository_id: result.repository_id,
            path: result.path,
            query: result.query,
            hit_count: result.hits.length,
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
  return "Madeleine could not search that path.";
}
