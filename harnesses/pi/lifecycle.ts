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
  type ToolResultEventResult,
  type UserBashEvent,
} from "@earendil-works/pi-coding-agent";

import type {
  ContextRequest,
  EpisodeFileInput,
  ObserveTurnRequest,
  ObserveTurnResult,
  RecordCheckpointRequest,
  RecordCheckpointResult,
  RenderedFileContext,
  TurnSlice,
} from "./rpc.ts";
import { SummaryQueue, type SummaryClient } from "./summary.ts";
import { extractBranchSlice, findCompactionEvictedLeafID, type ExtractedBranchSlice } from "./transcript.ts";
import { resolvePiToolPath, WorkspaceTracker, type WorkspaceClient } from "./workspace.ts";

export interface LifecycleClient extends SummaryClient, WorkspaceClient {
  observeTurn(request: ObserveTurnRequest, signal?: AbortSignal): Promise<ObserveTurnResult>;
  recordCheckpoint(request: RecordCheckpointRequest, signal?: AbortSignal): Promise<RecordCheckpointResult>;
  listConversationBoundaries(externalID: string, signal?: AbortSignal): Promise<string[]>;
  contextForPath(request: ContextRequest, signal?: AbortSignal): Promise<RenderedFileContext>;
}

interface RenderedReadContext {
  worktreeRoot: string;
  path: string;
  episodeIDs: string[];
  rendered: string;
}

export class MadeleineLifecycle {
  private externalID = "";
  private turnStartedAtMs = 0;
  private workController = new AbortController();
  private readonly persistedEntryIDs = new Set<string>();
  private readonly injectedEpisodeIDs = new Set<string>();
  private readonly pendingNestedContexts = new Map<string, RenderedReadContext[]>();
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
    this.workspace.setOnReconcileLanded(() => this.summaryQueue.enqueueDrain(ctx));
    this.persistedEntryIDs.clear();
    this.injectedEpisodeIDs.clear();
    this.pendingNestedContexts.clear();
    this.nestedMutationPathsByCallID.clear();

    this.externalID = ctx.sessionManager.getSessionFile()
      ? ctx.sessionManager.getSessionId()
      : uuidv7();
    this.turnStartedAtMs = this.nowMs();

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

    await this.workspace
      .resolveForPath(ctx.cwd, this.workController.signal)
      .catch(() => undefined);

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
    event: ToolResultEvent,
    ctx: ExtensionContext,
  ): Promise<ToolResultEventResult | undefined> {
    if (!this.isEnabled() || !this.externalID) return;

    const parentToolCallId = event.parentToolCallId || undefined;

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
            await this.workspace.markPathTouched(resolved, this.workController.signal);
          } catch {
            // Fail open.
          }
        }
      }
    } else if (isBashToolResult(event)) {
      this.workspace.markAllKnownTouched(ctx.cwd);
    }

    return this.flushOrPropagatePendingContexts(event, parentToolCallId, ctx);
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
      const files = slice && slice.mutatedPaths.length > 0
        ? await this.resolveMutatedFiles(slice.mutatedPaths, ctx.cwd)
        : [];

      const turnSlice = toTurnSlice(slice, files);
      const res = await this.client.recordCheckpoint(
        {
          conversation_key: { harness: "pi", external_id: this.externalID },
          ...(turnSlice ? { slice: turnSlice } : {}),
        },
        this.workController.signal,
      );
      if (res.episode_id && slice) {
        for (const id of slice.entryIDs) this.persistedEntryIDs.add(id);
        if (res.created) this.summaryQueue.enqueueDrain(ctx);
      }
    } catch {
      // Fail open: never block compaction.
    } finally {
      this.injectedEpisodeIDs.clear();
      this.pendingNestedContexts.clear();
    }
  }

  private onSessionShutdown(): void {
    this.workController.abort();
    this.summaryQueue.stop();
    this.workspace.setOnReconcileLanded(undefined);
    this.pendingNestedContexts.clear();
    this.nestedMutationPathsByCallID.clear();
  }

  private async handleReadResult(
    event: ToolResultEvent,
    parentToolCallId: string | undefined,
    ctx: ExtensionContext,
  ): Promise<ToolResultEventResult | undefined> {
    const inputPath = event.input.path;
    if (typeof inputPath !== "string" || inputPath.length === 0) return;

    let resolvedPath: string;
    try {
      resolvedPath = await resolvePiToolPath(inputPath, ctx.cwd);
    } catch {
      return;
    }

    const worktree = await this.workspace.resolveForPath(resolvedPath, this.workController.signal);
    if (!worktree) return;

    const excludeEpisodeIDs = this.excludedEpisodeIDsForRead(parentToolCallId);
    try {
      const context = await this.client.contextForPath(
        {
          repository_root: worktree.worktreeRoot,
          path: resolvedPath,
          conversation_key: { harness: "pi", external_id: this.externalID },
          ...(excludeEpisodeIDs.length > 0 ? { exclude_episode_ids: excludeEpisodeIDs } : {}),
        },
        ctx.signal,
      );
      if (!context.rendered || context.episode_ids.length === 0) return;

      const item: RenderedReadContext = {
        worktreeRoot: worktree.worktreeRoot,
        path: resolvedPath,
        episodeIDs: context.episode_ids,
        rendered: context.rendered,
      };
      if (parentToolCallId) {
        this.enqueueNestedContexts(parentToolCallId, [item]);
        return undefined;
      }

      const block = await this.claimRenderedContext(item, ctx.signal);
      if (!block) return undefined;
      return appendContextBlock(event, block);
    } catch {
      return;
    }
  }

  private excludedEpisodeIDsForRead(parentToolCallId: string | undefined): string[] {
    if (!parentToolCallId) return [...this.injectedEpisodeIDs];
    const excluded = new Set(this.injectedEpisodeIDs);
    for (const queued of this.pendingNestedContexts.values()) {
      for (const item of queued) {
        for (const id of item.episodeIDs) excluded.add(id);
      }
    }
    return [...excluded];
  }

  private enqueueNestedContexts(
    parentToolCallId: string,
    contexts: readonly RenderedReadContext[],
  ): void {
    const existing = this.pendingNestedContexts.get(parentToolCallId);
    if (existing) {
      existing.push(...contexts);
    } else {
      this.pendingNestedContexts.set(parentToolCallId, [...contexts]);
    }
  }

  private async claimRenderedContext(
    item: RenderedReadContext,
    signal: AbortSignal | undefined,
  ): Promise<string | undefined> {
    let episodeIDs = item.episodeIDs;
    let rendered = item.rendered;

    for (let attempt = 0; attempt <= 5; attempt++) {
      const unseen = episodeIDs.filter((id) => !this.injectedEpisodeIDs.has(id));
      if (unseen.length === 0) return undefined;

      if (unseen.length === episodeIDs.length) {
        for (const id of unseen) this.injectedEpisodeIDs.add(id);
        return rendered;
      }

      if (attempt === 5) return undefined;
      try {
        const refetched = await this.client.contextForPath(
          {
            repository_root: item.worktreeRoot,
            path: item.path,
            conversation_key: { harness: "pi", external_id: this.externalID },
            exclude_episode_ids: [...this.injectedEpisodeIDs],
          },
          signal,
        );
        if (!refetched.rendered || refetched.episode_ids.length === 0) return undefined;
        episodeIDs = refetched.episode_ids;
        rendered = refetched.rendered;
      } catch {
        return undefined;
      }
    }
    return undefined;
  }

  private async flushOrPropagatePendingContexts(
    event: ToolResultEvent,
    parentToolCallId: string | undefined,
    ctx: ExtensionContext,
  ): Promise<ToolResultEventResult | undefined> {
    const queued = this.pendingNestedContexts.get(event.toolCallId);
    if (!queued || queued.length === 0) return undefined;
    this.pendingNestedContexts.delete(event.toolCallId);

    if (parentToolCallId) {
      this.enqueueNestedContexts(parentToolCallId, queued);
      return undefined;
    }

    const blocks: string[] = [];
    for (const item of queued) {
      const block = await this.claimRenderedContext(item, ctx.signal);
      if (block) blocks.push(block);
    }

    if (blocks.length === 0) return undefined;
    return appendContextBlock(event, blocks.join("\n\n"));
  }

  private async observeCommitsAndRebases(ctx: ExtensionContext): Promise<void> {
    try {
      const worktrees = await this.workspace.collectChangedWorktrees([], this.workController.signal);
      if (worktrees.length === 0) return;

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

      const turnSlice = toTurnSlice(slice, files);
      const res = await this.client.observeTurn(
        {
          conversation_key: { harness: "pi", external_id: this.externalID },
          turn_started_at: new Date(this.turnStartedAtMs).toISOString(),
          worktrees,
          ...(turnSlice ? { slice: turnSlice } : {}),
        },
        this.workController.signal,
      );
      this.workspace.applyObservedHeads(res.current_head_by_worktree);
      if (res.episode_id && slice) {
        for (const id of slice.entryIDs) this.persistedEntryIDs.add(id);
        if (res.created) this.summaryQueue.enqueueDrain(ctx);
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
        const worktree = await this.workspace.resolveForPath(resolved, this.workController.signal);
        if (!worktree) continue;
        files.push({
          repository_root: worktree.worktreeRoot,
          path: resolved,
        });
      } catch {
        // Ignore unresolvable or non-Git paths.
      }
    }
    return files;
  }
}

function toTurnSlice(
  slice: ExtractedBranchSlice | undefined,
  files: EpisodeFileInput[],
): TurnSlice | undefined {
  if (!slice || files.length === 0) return undefined;
  return {
    boundary_cursor: slice.boundaryCursor,
    started_at: slice.startedAt,
    ended_at: slice.endedAt,
    entries: slice.entries,
    files,
  };
}

function appendContextBlock(event: ToolResultEvent, block: string): ToolResultEventResult {
  return {
    content: [...event.content, { type: "text", text: block }],
    ...(event.structuredContent !== undefined ? { structuredContent: event.structuredContent } : {}),
  };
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
