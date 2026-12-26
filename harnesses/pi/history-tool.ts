import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";
import { Type } from "typebox";

import {
  AdapterError,
  type HistoryEpisodesRequest,
  type RenderedHistoryResult,
} from "./rpc.ts";
import { resolvePiToolPath, type WorkspaceTracker } from "./workspace.ts";

interface HistoryClient {
  historyEpisodes(
    request: HistoryEpisodesRequest,
    signal?: AbortSignal,
  ): Promise<RenderedHistoryResult>;
}

export function registerHistoryTool(
  pi: ExtensionAPI,
  client: HistoryClient,
  workspace: WorkspaceTracker,
  isEnabled: () => boolean,
  currentExternalID: () => string,
): void {
  pi.registerTool({
    name: "madeleine_history",
    label: "Madeleine History",
    description:
      "List eligible Madeleine Episodes chronologically (newest first) with their L1 summaries and categories, optionally scoped to a specific file path. Use offset to browse additional episodes beyond the ones injected on read.",
    parameters: Type.Object(
      {
        path: Type.Optional(
          Type.String({
            description:
              "Optional absolute or workspace-relative file path; omit to list episodes across the whole repository",
          }),
        ),
        repository_root: Type.Optional(
          Type.String({
            description: "Optional Git repository root directory (defaults to the current workspace)",
          }),
        ),
        offset: Type.Optional(
          Type.Integer({
            minimum: 0,
            description: "Optional non-negative episode offset for chronological pagination",
          }),
        ),
      },
      { additionalProperties: false },
    ),
    async execute(_toolCallID, params, signal, _onUpdate, ctx) {
      if (!isEnabled()) throw new Error("Madeleine is unavailable for this session.");

      const rawPath = params.path?.trim() ?? "";
      const rawRepoRoot = params.repository_root?.trim() ?? "";
      const offset = params.offset;
      if (offset !== undefined && (!Number.isInteger(offset) || offset < 0)) {
        throw new Error("Offset must be a non-negative integer.");
      }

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
        const res = await client.historyEpisodes(
          {
            repository_root: worktree.worktreeRoot,
            ...(resolvedPath ? { path: resolvedPath } : {}),
            ...(offset !== undefined ? { offset } : {}),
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
            ...(res.next_offset !== undefined ? { next_offset: res.next_offset } : {}),
            total_count: res.total_count,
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
  return "Madeleine could not list history for that repository.";
}
