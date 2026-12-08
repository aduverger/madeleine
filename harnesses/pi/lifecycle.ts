import { uuidv7 } from "@earendil-works/pi-ai";
import {
  isBashToolResult,
  isEditToolResult,
  isReadToolResult,
  isWriteToolResult,
  type ExtensionAPI,
  type ExtensionContext,
  type SessionCompactEvent,
  type SessionStartEvent,
  type ToolResultEvent,
  type UserBashEvent,
} from "@earendil-works/pi-coding-agent";

import { renderFileContexts } from "./render.ts";
import type {
  ContextRequest,
  Conversation,
  CreateEpisodeRequest,
  CreateEpisodeResult,
  EpisodeCommitInput,
  EpisodeFileInput,
  FileContext,
  SyncRebasesResult,
} from "./rpc.ts";
import { SummaryQueue, type SummaryClient } from "./summary.ts";
import { extractBranchSlice, findCompactionEvictedLeafID } from "./transcript.ts";
import { resolvePiToolPath, WorkspaceTracker, type WorkspaceClient } from "./workspace.ts";

const commitClockToleranceMs = 5_000;

export interface LifecycleClient extends SummaryClient, WorkspaceClient {
  bumpCompaction(externalID: string, signal?: AbortSignal): Promise<Conversation>;
  listConversationBoundaries(externalID: string, signal?: AbortSignal): Promise<string[]>;
  createEpisode(request: CreateEpisodeRequest, signal?: AbortSignal): Promise<CreateEpisodeResult>;
  syncRebases(
    repositoryRoot: string,
    externalID?: string,
    commitSHAs?: string[],
    signal?: AbortSignal,
  ): Promise<SyncRebasesResult>;
  contextForPaths(request: ContextRequest, signal?: AbortSignal): Promise<FileContext[]>;
}

type NestedAwareToolResultEvent = ToolResultEvent & {
  parentToolCallId?: string;
  structuredContent?: unknown;
};

export class MadeleineLifecycle {
  private externalID = "";
  private turnStartedAtMs = 0;
  private workController = new AbortController();
  private readonly persistedEntryIDs = new Set<string>();
  private readonly injectedEpisodeIDs = new Set<string>();
  private readonly pendingNestedContexts = new Map<string, FileContext[]>();
  private readonly nestedMutationPathsByCallID = new Map<string, string>();
  private readonly summaryQueue: SummaryQueue;

  constructor(
    private readonly client: LifecycleClient,
    readonly workspace: WorkspaceTracker,
    private readonly ensureReady: (ctx: ExtensionContext) => Promise<boolean>,
    private readonly isEnabled: () => boolean,
    private readonly nowMs: () => number = () => Date.now(),
    summaryQueue?: SummaryQueue,
  ) {
    this.summaryQueue = summaryQueue ?? new SummaryQueue(client);
  }

  register(pi: ExtensionAPI): void {
    pi.on("session_start", (event, ctx) => this.onSessionStart(event, ctx));
    pi.on("before_agent_start", async (_event, ctx) => {
      await this.onBeforeAgentStart(ctx);
      return undefined;
    });
    pi.on("tool_result", (event, ctx) => this.onToolResult(event, ctx));
    pi.on("user_bash", (event) => {
      this.onUserBash(event);
      return undefined;
    });
    pi.on("agent_settled", (_event, ctx) => this.onAgentSettled(ctx));
    pi.on("session_compact", (event, ctx) => this.onSessionCompact(event, ctx));
    pi.on("session_shutdown", () => this.onSessionShutdown());
  }

  currentExternalID(): string {
    return this.externalID;
  }

  async waitForSummaryIdle(): Promise<void> {
    await this.summaryQueue.waitForIdle();
  }

  private async onSessionStart(_event: SessionStartEvent, ctx: ExtensionContext): Promise<void> {
    if (!(await this.ensureReady(ctx))) return;

    this.workController.abort();
    this.workController = new AbortController();
    this.summaryQueue.stop();
    this.workspace.reset();
    this.persistedEntryIDs.clear();
    this.injectedEpisodeIDs.clear();
    this.pendingNestedContexts.clear();
    this.nestedMutationPathsByCallID.clear();

    this.externalID = ctx.sessionManager.getSessionFile()
      ? ctx.sessionManager.getSessionId()
      : uuidv7();
    this.turnStartedAtMs = this.nowMs();

    // Hydrate persisted episode boundaries on resumed sessions so prior work is never re-ingested.
    const existingEntries = ctx.sessionManager.getEntries();
    if (existingEntries.length > 0) {
      try {
        const boundaries = await this.client.listConversationBoundaries(
          this.externalID,
          this.workController.signal,
        );
        seedPersistedEntryIDs(existingEntries, boundaries, this.persistedEntryIDs);
      } catch {
        // Fail open.
      }
    }

    // Observe cwd repo if it is a Git repository so HEAD is snapshotted before the first turn
    // (reconciliation inside resolveForPath remains fire-and-forget).
    await this.workspace
      .resolveForPath(ctx.cwd, this.workController.signal, this.workController.signal)
      .catch(() => undefined);

    // Drain any pending summaries globally from previous sessions/cwds in the background.
    this.summaryQueue.enqueueDrain(ctx);
  }

  private async onBeforeAgentStart(ctx: ExtensionContext): Promise<void> {
    if (!this.isEnabled() || !this.externalID) return;

    if (this.workspace.consumeUserBashDirty()) {
      await this.observeCommitsAndRebases(ctx);
    }
    await this.workspace.refreshHeadSnapshots();
    this.turnStartedAtMs = this.nowMs();
  }

  private async onToolResult(
    rawEvent: ToolResultEvent,
    ctx: ExtensionContext,
  ): Promise<{ content: ToolResultEvent["content"] } | undefined> {
    if (!this.isEnabled() || !this.externalID) return;

    const event = rawEvent as NestedAwareToolResultEvent;
    const parentToolCallId =
      typeof event.parentToolCallId === "string" && event.parentToolCallId.length > 0
        ? event.parentToolCallId
        : undefined;

    if (!event.isError && isReadToolResult(event)) {
      return this.handleReadResult(event, parentToolCallId, ctx);
    }

    if (isEditToolResult(event) || isWriteToolResult(event)) {
      const inputPath = event.input.path;
      if (typeof inputPath === "string" && inputPath.length > 0) {
        if (parentToolCallId) {
          this.nestedMutationPathsByCallID.set(event.toolCallId, inputPath);
        }
        if (!event.isError) {
          try {
            const resolved = await resolvePiToolPath(inputPath, ctx.cwd);
            await this.workspace.markPathTouched(
              resolved,
              this.workController.signal,
              this.workController.signal,
            );
          } catch {
            // Fail open.
          }
        }
      }
      return this.flushOrPropagatePendingContexts(event, parentToolCallId);
    }

    if (isBashToolResult(event)) {
      this.workspace.markAllKnownTouched(ctx.cwd);
    }
    return this.flushOrPropagatePendingContexts(event, parentToolCallId);
  }

  private onUserBash(event: UserBashEvent): void {
    if (!this.isEnabled() || !this.externalID) return;
    this.workspace.markUserBashDirty(event.cwd);
  }

  private async onAgentSettled(ctx: ExtensionContext): Promise<void> {
    if (!this.isEnabled() || !this.externalID) return;
    this.pendingNestedContexts.clear();
    await this.observeCommitsAndRebases(ctx);
  }

  private async onSessionCompact(event: SessionCompactEvent, ctx: ExtensionContext): Promise<void> {
    if (!this.isEnabled() || !this.externalID) return;

    try {
      // Flush any !git commit / !git rebase executed right before /compact first.
      if (this.workspace.consumeUserBashDirty()) {
        await this.observeCommitsAndRebases(ctx);
      }

      const allEntries = ctx.sessionManager.getEntries();
      const evictedLeafID = findCompactionEvictedLeafID(
        allEntries,
        event.compactionEntry.firstKeptEntryId,
      );
      const slice = extractBranchSlice(
        allEntries,
        this.persistedEntryIDs,
        evictedLeafID,
        this.nestedMutationPathsByCallID,
      );
      if (slice && slice.mutatedPaths.length > 0) {
        const files = await this.resolveMutatedFiles(slice.mutatedPaths, ctx.cwd);
        if (files.length > 0) {
          await this.client.createEpisode(
            {
              conversation_key: { harness: "pi", external_id: this.externalID },
              boundary_cursor: slice.boundaryCursor,
              started_at: slice.startedAt,
              ended_at: slice.endedAt,
              entries: slice.entries,
              files,
            },
            this.workController.signal,
          );
          for (const id of slice.entryIDs) this.persistedEntryIDs.add(id);
          this.summaryQueue.enqueueDrain(ctx);
        }
      }

      await this.client.bumpCompaction(this.externalID, this.workController.signal);
    } catch {
      // Fail open: never block compaction.
    } finally {
      this.injectedEpisodeIDs.clear();
      this.pendingNestedContexts.clear();
    }
  }

  private onSessionShutdown(): void {
    // Instant exit: abort in-flight background work, zero LLM calls on shutdown.
    this.workController.abort();
    this.summaryQueue.stop();
    this.pendingNestedContexts.clear();
    this.nestedMutationPathsByCallID.clear();
  }

  private async handleReadResult(
    event: NestedAwareToolResultEvent,
    parentToolCallId: string | undefined,
    ctx: ExtensionContext,
  ): Promise<{ content: ToolResultEvent["content"] } | undefined> {
    const inputPath = event.input.path;
    if (typeof inputPath !== "string" || inputPath.length === 0) return;

    let resolvedPath: string;
    try {
      resolvedPath = await resolvePiToolPath(inputPath, ctx.cwd);
    } catch {
      return;
    }

    const worktree = await this.workspace.resolveForPath(
      resolvedPath,
      ctx.signal,
      this.workController.signal,
    );
    if (!worktree) return;

    try {
      const contexts = await this.client.contextForPaths(
        {
          repository_id: worktree.repositoryID,
          repository_root: worktree.worktreeRoot,
          paths: [resolvedPath],
          conversation_key: { harness: "pi", external_id: this.externalID },
        },
        ctx.signal,
      );
      const context = contexts[0];
      if (!context || context.episodes.length === 0) return;

      if (parentToolCallId) {
        const unseenEpisodes = context.episodes.filter(
          (episode) => !this.injectedEpisodeIDs.has(episode.episode_id),
        );
        if (unseenEpisodes.length > 0) {
          this.enqueueNestedContexts(parentToolCallId, [
            { path: context.path, episodes: unseenEpisodes },
          ]);
        }
        return undefined;
      }

      const claimed = this.claimUnseenContexts([context]);
      const block = renderFileContexts(claimed);
      if (!block) return;

      return appendContextBlock(event, block);
    } catch {
      return;
    }
  }

  private enqueueNestedContexts(parentToolCallId: string, contexts: readonly FileContext[]): void {
    const existing = this.pendingNestedContexts.get(parentToolCallId);
    if (existing) {
      existing.push(...contexts);
    } else {
      this.pendingNestedContexts.set(parentToolCallId, [...contexts]);
    }
  }

  private flushOrPropagatePendingContexts(
    event: NestedAwareToolResultEvent,
    parentToolCallId: string | undefined,
  ): { content: ToolResultEvent["content"] } | undefined {
    const queued = this.pendingNestedContexts.get(event.toolCallId);
    if (!queued || queued.length === 0) return undefined;
    this.pendingNestedContexts.delete(event.toolCallId);

    if (parentToolCallId) {
      this.enqueueNestedContexts(parentToolCallId, queued);
      return undefined;
    }

    const claimed = this.claimUnseenContexts(queued);
    const block = renderFileContexts(claimed);
    if (!block) return undefined;

    return appendContextBlock(event, block);
  }

  private claimUnseenContexts(contexts: readonly FileContext[]): FileContext[] {
    const byPath = new Map<string, FileContext>();
    for (const context of contexts) {
      const unseen = context.episodes.filter(
        (episode) => !this.injectedEpisodeIDs.has(episode.episode_id),
      );
      if (unseen.length === 0) continue;
      for (const episode of unseen) {
        this.injectedEpisodeIDs.add(episode.episode_id);
      }
      const existing = byPath.get(context.path);
      if (existing) {
        existing.episodes.push(...unseen);
      } else {
        byPath.set(context.path, { path: context.path, episodes: [...unseen] });
      }
    }
    return [...byPath.values()];
  }

  private async observeCommitsAndRebases(ctx: ExtensionContext): Promise<void> {
    try {
      const deltas = await this.workspace.checkTouchedHeadDeltas(
        [],
        this.workController.signal,
        this.workController.signal,
      );
      if (deltas.length === 0) return;

      const cutoffMs = this.turnStartedAtMs - commitClockToleranceMs;
      const newCommits: EpisodeCommitInput[] = [];
      const recentSHAsByRepo = new Map<string, string[]>();
      for (const delta of deltas) {
        for (const commit of delta.commits) {
          const committerMs = Date.parse(commit.committerDate);
          const authorMs = Date.parse(commit.authorDate);
          const recentCommit =
            (Number.isFinite(committerMs) && committerMs >= cutoffMs) ||
            (Number.isFinite(authorMs) && authorMs >= cutoffMs);
          if (recentCommit) {
            newCommits.push({
              repository_root: delta.info.worktreeRoot,
              sha: commit.sha,
            });
            const list = recentSHAsByRepo.get(delta.info.worktreeRoot) ?? [];
            list.push(commit.sha);
            recentSHAsByRepo.set(delta.info.worktreeRoot, list);
          }
        }
      }

      const leafID = ctx.sessionManager.getLeafId();
      const slice = extractBranchSlice(
        ctx.sessionManager.getEntries(),
        this.persistedEntryIDs,
        leafID,
        this.nestedMutationPathsByCallID,
      );
      const files = slice && slice.mutatedPaths.length > 0
        ? await this.resolveMutatedFiles(slice.mutatedPaths, ctx.cwd)
        : [];

      if (slice && files.length > 0 && newCommits.length > 0) {
        await this.client.createEpisode(
          {
            conversation_key: { harness: "pi", external_id: this.externalID },
            boundary_cursor: slice.boundaryCursor,
            started_at: slice.startedAt,
            ended_at: slice.endedAt,
            entries: slice.entries,
            files,
            commits: newCommits,
          },
          this.workController.signal,
        );
        for (const id of slice.entryIDs) this.persistedEntryIDs.add(id);
        this.summaryQueue.enqueueDrain(ctx);
        return;
      }

      // No new harness edits (e.g., git rebase origin/main, or commit-only turn after compaction).
      for (const delta of deltas) {
        await this.client.syncRebases(
          delta.info.worktreeRoot,
          this.externalID,
          recentSHAsByRepo.get(delta.info.worktreeRoot),
          this.workController.signal,
        );
      }
    } catch {
      // Fail open.
    }
  }

  private async resolveMutatedFiles(paths: string[], cwd: string): Promise<EpisodeFileInput[]> {
    const files: EpisodeFileInput[] = [];
    for (const rawPath of paths) {
      try {
        const resolved = await resolvePiToolPath(rawPath, cwd);
        const worktree = await this.workspace.resolveForPath(
          resolved,
          this.workController.signal,
          this.workController.signal,
        );
        if (!worktree) continue;
        files.push({
          repository_root: worktree.worktreeRoot,
          path: resolved,
          ...(worktree.lastHeadSHA ? { base_sha: worktree.lastHeadSHA } : {}),
        });
      } catch {
        // Ignore unresolvable or non-Git paths.
      }
    }
    return files;
  }
}

function appendContextBlock(
  event: NestedAwareToolResultEvent,
  block: string,
): { content: ToolResultEvent["content"] } {
  const modification: { content: ToolResultEvent["content"]; structuredContent?: unknown } = {
    content: [...event.content, { type: "text", text: block }],
  };
  if (event.structuredContent !== undefined) {
    modification.structuredContent = event.structuredContent;
  }
  return modification;
}

function seedPersistedEntryIDs(
  allEntries: Array<{ id: string; parentId: string | null }>,
  boundaryCursors: string[],
  target: Set<string>,
): void {
  if (boundaryCursors.length === 0) return;
  const byID = new Map(allEntries.map((entry) => [entry.id, entry]));
  for (const boundary of boundaryCursors) {
    let cursor: string | null = boundary;
    while (cursor && !target.has(cursor)) {
      const entry = byID.get(cursor);
      if (!entry) break;
      target.add(cursor);
      cursor = entry.parentId;
    }
  }
}
