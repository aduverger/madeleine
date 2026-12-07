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

import { renderFileContext } from "./render.ts";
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

export class MadeleineLifecycle {
  private externalID = "";
  private turnStartedAtMs = 0;
  private workController = new AbortController();
  private readonly persistedEntryIDs = new Set<string>();
  private readonly injectedEpisodeIDs = new Set<string>();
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
    event: ToolResultEvent,
    ctx: ExtensionContext,
  ): Promise<{ content: ToolResultEvent["content"] } | undefined> {
    if (!this.isEnabled() || !this.externalID) return;

    if (!event.isError && isReadToolResult(event)) {
      return this.enrichRead(event, ctx);
    }

    if (!event.isError && (isEditToolResult(event) || isWriteToolResult(event))) {
      const inputPath = event.input.path;
      if (typeof inputPath === "string" && inputPath.length > 0) {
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
      return;
    }

    if (isBashToolResult(event)) {
      this.workspace.markAllKnownTouched(ctx.cwd);
    }
    return undefined;
  }

  private onUserBash(event: UserBashEvent): void {
    if (!this.isEnabled() || !this.externalID) return;
    this.workspace.markUserBashDirty(event.cwd);
  }

  private async onAgentSettled(ctx: ExtensionContext): Promise<void> {
    if (!this.isEnabled() || !this.externalID) return;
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
      const slice = extractBranchSlice(allEntries, this.persistedEntryIDs, evictedLeafID);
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
    }
  }

  private onSessionShutdown(): void {
    // Instant exit: abort in-flight background work, zero LLM calls on shutdown.
    this.workController.abort();
    this.summaryQueue.stop();
  }

  private async enrichRead(
    event: ToolResultEvent,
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

      const unseenEpisodes = context.episodes.filter(
        (episode) => !this.injectedEpisodeIDs.has(episode.episode_id),
      );
      if (unseenEpisodes.length === 0) return;

      const block = renderFileContext({ path: context.path, episodes: unseenEpisodes });
      if (!block) return;

      for (const episode of unseenEpisodes) {
        this.injectedEpisodeIDs.add(episode.episode_id);
      }
      return {
        content: [...event.content, { type: "text", text: block }],
      };
    } catch {
      return;
    }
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
      const slice = extractBranchSlice(ctx.sessionManager.getEntries(), this.persistedEntryIDs, leafID);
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
