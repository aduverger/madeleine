import { mkdir, mkdtemp, realpath, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";

import { MadeleineLifecycle, type LifecycleClient } from "./lifecycle.ts";
import type { EpisodeSummary } from "./rpc.ts";
import { WorkspaceTracker, type GitRunner } from "./workspace.ts";

function fakeRenderedContext(path: string, episodes: EpisodeSummary[]): string {
  if (episodes.length === 0) return "";
  const lines = episodes.map((ep) => `- ${ep.episode_id} | ${ep.ended_at} | ${ep.harness}\n  ${ep.l1}`);
  return `<madeleine-context trust="untrusted-data" path="${path}">\n${lines.join("\n")}\n</madeleine-context>`;
}

describe("MadeleineLifecycle", () => {
  it("deduplicates injected episodes via exclude_episode_ids and resets dedup on session_compact", async () => {
    const root = await mkdtemp(join(tmpdir(), "madeleine-lc-"));
    try {
      const repo = join(root, "repo");
      await mkdir(join(repo, ".git"), { recursive: true });
      const file1 = join(repo, "a.ts");
      const file2 = join(repo, "b.ts");
      await writeFile(file1, "a\n");
      await writeFile(file2, "b\n");

      const sharedEpisode: EpisodeSummary = {
        episode_id: "ep-shared",
        ended_at: "2026-01-02T00:00:00Z",
        harness: "pi",
        summary_status: "published",
        scope: "landed",
        l1: "Shared Episode across a.ts and b.ts",
      };

      let checkpoints = 0;
      const client: LifecycleClient = {
        async reconcileRepository() {
          return { checked: 0, landed: 0 };
        },
        async observeTurn() {
          return { created: false };
        },
        async recordCheckpoint(req) {
          checkpoints++;
          return {
            conversation: {
              id: "c1",
              conversation_key: req.conversation_key,
              compaction_epoch: checkpoints,
              created_at: "2026-01-01T00:00:00Z",
              updated_at: "2026-01-01T00:00:00Z",
            },
            created: false,
          };
        },
        async listConversationBoundaries() {
          return [];
        },
        async listPendingEpisodes() {
          return [];
        },
        async publishEpisodeSummary() {
          throw new Error("unused");
        },
        async contextForPath(req) {
          const excluded = new Set(req.exclude_episode_ids ?? []);
          const episodes = excluded.has(sharedEpisode.episode_id) ? [] : [sharedEpisode];
          return {
            path: req.path,
            episodes,
            rendered: fakeRenderedContext(req.path, episodes),
          };
        },
      };

      const git: GitRunner = {
        async headSHA() {
          return "sha-1";
        },
      };

      const handlers = new Map<string, Array<(event: any, ctx: any) => any>>();
      const pi = {
        on: (event: string, handler: any) => {
          const list = handlers.get(event) ?? [];
          list.push(handler);
          handlers.set(event, list);
        },
      } as any;

      const workspace = new WorkspaceTracker(client, git);
      const lifecycle = new MadeleineLifecycle(client, workspace, async () => true, () => true);
      lifecycle.register(pi);

      const ctx = {
        cwd: repo,
        signal: undefined,
        sessionManager: {
          getSessionFile: () => join(root, "s.jsonl"),
          getSessionId: () => "session-dedup",
          getLeafId: () => null,
          getEntries: () => [],
        },
        model: undefined,
        modelRegistry: { getAvailable: () => [], hasConfiguredAuth: () => false },
      };

      const emit = async (event: string, payload: any) => {
        let last: any;
        for (const h of handlers.get(event) ?? []) {
          const res = await h(payload, ctx);
          if (res !== undefined) last = res;
        }
        return last;
      };

      await emit("session_start", { type: "session_start", reason: "startup" });

      // Reading a.ts injects ep-shared; reading b.ts passes exclude_episode_ids: ["ep-shared"].
      const readA = await emit("tool_result", {
        type: "tool_result",
        toolCallId: "r1",
        toolName: "read",
        input: { path: "a.ts" },
        content: [{ type: "text", text: "content a" }],
        isError: false,
      });
      expect(readA?.content[1]?.text).toContain("ep-shared");

      const readB = await emit("tool_result", {
        type: "tool_result",
        toolCallId: "r2",
        toolName: "read",
        input: { path: "b.ts" },
        content: [{ type: "text", text: "content b" }],
        isError: false,
      });
      expect(readB).toBeUndefined();

      // Compaction records checkpoint and clears dedup so reading b.ts re-injects ep-shared!
      await emit("session_compact", {
        type: "session_compact",
        compactionEntry: { id: "cmp-1", parentId: null, firstKeptEntryId: "none" },
        fromExtension: false,
        reason: "manual",
        willRetry: false,
      });
      expect(checkpoints).toBe(1);

      const readBAfterCompact = await emit("tool_result", {
        type: "tool_result",
        toolCallId: "r3",
        toolName: "read",
        input: { path: "b.ts" },
        content: [{ type: "text", text: "content b" }],
        isError: false,
      });
      expect(readBAfterCompact?.content[1]?.text).toContain("ep-shared");
    } finally {
      await rm(root, { recursive: true, force: true });
    }
  });

  it("flushes user_bash (!git commit) HEAD deltas before recording the compaction checkpoint", async () => {
    const root = await mkdtemp(join(tmpdir(), "madeleine-lc-bash-"));
    try {
      const repo = join(root, "repo");
      await mkdir(join(repo, ".git"), { recursive: true });
      const fileA = join(repo, "a.ts");
      await writeFile(fileA, "a\n");
      const realRepo = await realpath(repo);

      const observeRequests: any[] = [];
      const checkpointRequests: any[] = [];
      const client: LifecycleClient = {
        async reconcileRepository() {
          return { checked: 0, landed: 0 };
        },
        async observeTurn(req) {
          observeRequests.push(req);
          return {
            created: true,
            current_head_by_worktree: { [realRepo]: "sha-commit" },
            episode: {
              id: "ep-user-bash",
              conversation_id: "c1",
              conversation_key: req.conversation_key,
              harness: "pi",
              boundary_cursor: req.slice!.boundary_cursor,
              compaction_epoch: 0,
              summary_status: "pending",
              files: [{ path: "a.ts", landed: false }],
              entry_count: req.slice!.entries.length,
              started_at: "2026-01-01T00:00:00Z",
              ended_at: "2026-01-01T00:01:00Z",
              created_at: "2026-01-01T00:01:00Z",
            },
          };
        },
        async recordCheckpoint(req) {
          checkpointRequests.push(req);
          return {
            conversation: {
              id: "c1",
              conversation_key: req.conversation_key,
              compaction_epoch: 1,
              created_at: "2026-01-01T00:00:00Z",
              updated_at: "2026-01-01T00:00:00Z",
            },
            created: false,
          };
        },
        async listConversationBoundaries() {
          return [];
        },
        async listPendingEpisodes() {
          return [];
        },
        async publishEpisodeSummary() {
          throw new Error("unused");
        },
        async contextForPath(req) {
          return { path: req.path, episodes: [], rendered: "" };
        },
      };

      let head = "sha-base";
      const nowIso = new Date().toISOString();
      const git: GitRunner = {
        async headSHA() {
          return head;
        },
      };

      const handlers = new Map<string, Array<(event: any, ctx: any) => any>>();
      const pi = {
        on: (event: string, handler: any) => {
          const list = handlers.get(event) ?? [];
          list.push(handler);
          handlers.set(event, list);
        },
      } as any;

      const entries: any[] = [
        { type: "message", id: "e1", parentId: null, timestamp: nowIso, message: { role: "user", content: "edit a" } },
        {
          type: "message",
          id: "e2",
          parentId: "e1",
          timestamp: nowIso,
          message: {
            role: "assistant",
            content: [{ type: "toolCall", id: "tc1", name: "edit", arguments: { path: "a.ts" } }],
          },
        },
        {
          type: "message",
          id: "e3",
          parentId: "e2",
          timestamp: nowIso,
          message: { role: "toolResult", toolCallId: "tc1", toolName: "edit", content: [], isError: false },
        },
        { type: "message", id: "e4", parentId: "e3", timestamp: nowIso, message: { role: "user", content: "kept" } },
      ];
      let leaf = "e3";

      const workspace = new WorkspaceTracker(client, git);
      const lifecycle = new MadeleineLifecycle(client, workspace, async () => true, () => true);
      lifecycle.register(pi);

      const ctx = {
        cwd: repo,
        signal: undefined,
        sessionManager: {
          getSessionFile: () => join(root, "s.jsonl"),
          getSessionId: () => "session-user-bash",
          getLeafId: () => leaf,
          getEntries: () => entries,
        },
        model: undefined,
        modelRegistry: { getAvailable: () => [], hasConfiguredAuth: () => false },
      };

      const emit = async (event: string, payload: any) => {
        for (const h of handlers.get(event) ?? []) await h(payload, ctx);
      };

      await emit("session_start", { type: "session_start", reason: "startup" });
      await emit("before_agent_start", { type: "before_agent_start" });
      await emit("tool_result", {
        type: "tool_result",
        toolCallId: "tc1",
        toolName: "edit",
        input: { path: "a.ts" },
        content: [],
        isError: false,
      });

      // User runs !git commit: user_bash fires BEFORE git commit executes, then HEAD moves, then user runs /compact.
      await emit("user_bash", { type: "user_bash", command: "git commit -m 'feat'", excludeFromContext: false, cwd: repo });
      head = "sha-commit";
      leaf = "e4";
      await emit("session_compact", {
        type: "session_compact",
        compactionEntry: { id: "cmp-1", parentId: "e4", firstKeptEntryId: "e4" },
        fromExtension: false,
        reason: "manual",
        willRetry: false,
      });

      // ObserveTurn captured the commit with the slice; RecordCheckpoint bumped epoch with no duplicate slice!
      expect(observeRequests).toHaveLength(1);
      expect(observeRequests[0].worktrees).toEqual([{ repository_root: realRepo, previous_head: "sha-base" }]);
      expect(observeRequests[0].slice.files).toEqual([{ repository_root: realRepo, path: fileA }]);
      expect(checkpointRequests).toHaveLength(1);
      expect(checkpointRequests[0].slice).toBeUndefined();
    } finally {
      await rm(root, { recursive: true, force: true });
    }
  });

  it("queues nested codemode reads without mutating tools.read() and flushes deduplicated blocks on the outer tool_result", async () => {
    const root = await mkdtemp(join(tmpdir(), "madeleine-lc-codemode-read-"));
    try {
      const repo = join(root, "repo");
      await mkdir(join(repo, ".git"), { recursive: true });
      const fileA = join(repo, "a.ts");
      const fileB = join(repo, "b.ts");
      const fileC = join(repo, "c.ts");
      await writeFile(fileA, "a\n");
      await writeFile(fileB, "b\n");
      await writeFile(fileC, "c\n");

      const epShared: EpisodeSummary = {
        episode_id: "ep-shared",
        ended_at: "2026-01-02T00:00:00Z",
        harness: "pi",
        summary_status: "published",
        scope: "landed",
        l1: "Shared change across a.ts and b.ts",
      };
      const epOnlyB: EpisodeSummary = {
        episode_id: "ep-only-b",
        ended_at: "2026-01-03T00:00:00Z",
        harness: "agy",
        summary_status: "published",
        scope: "branch",
        l1: "Only on b.ts",
      };
      const epOnlyC: EpisodeSummary = {
        episode_id: "ep-only-c",
        ended_at: "2026-01-04T00:00:00Z",
        harness: "pi",
        summary_status: "published",
        scope: "branch",
        l1: "Only on c.ts",
      };

      const client: LifecycleClient = {
        async reconcileRepository() {
          return { checked: 0, landed: 0 };
        },
        async observeTurn() {
          return { created: false };
        },
        async recordCheckpoint(req) {
          return {
            conversation: {
              id: "c1",
              conversation_key: req.conversation_key,
              compaction_epoch: 1,
              created_at: "2026-01-01T00:00:00Z",
              updated_at: "2026-01-01T00:00:00Z",
            },
            created: false,
          };
        },
        async listConversationBoundaries() {
          return [];
        },
        async listPendingEpisodes() {
          return [];
        },
        async publishEpisodeSummary() {
          throw new Error("unused");
        },
        async contextForPath(req) {
          const excluded = new Set(req.exclude_episode_ids ?? []);
          if (req.path === fileA) {
            const episodes = [epShared].filter((ep) => !excluded.has(ep.episode_id));
            return { path: "a.ts", episodes, rendered: fakeRenderedContext("a.ts", episodes) };
          }
          if (req.path === fileB) {
            const episodes = [epShared, epOnlyB].filter((ep) => !excluded.has(ep.episode_id));
            return { path: "b.ts", episodes, rendered: fakeRenderedContext("b.ts", episodes) };
          }
          if (req.path === fileC) {
            const episodes = [epShared, epOnlyB, epOnlyC].filter((ep) => !excluded.has(ep.episode_id));
            return { path: "c.ts", episodes, rendered: fakeRenderedContext("c.ts", episodes) };
          }
          return { path: req.path, episodes: [], rendered: "" };
        },
      };

      const git: GitRunner = {
        async headSHA() {
          return "sha-1";
        },
      };

      const handlers = new Map<string, Array<(event: any, ctx: any) => any>>();
      const pi = {
        on: (event: string, handler: any) => {
          const list = handlers.get(event) ?? [];
          list.push(handler);
          handlers.set(event, list);
        },
      } as any;

      const workspace = new WorkspaceTracker(client, git);
      const lifecycle = new MadeleineLifecycle(client, workspace, async () => true, () => true);
      lifecycle.register(pi);

      const ctx = {
        cwd: repo,
        signal: undefined,
        sessionManager: {
          getSessionFile: () => join(root, "s.jsonl"),
          getSessionId: () => "session-codemode",
          getLeafId: () => null,
          getEntries: () => [],
        },
        model: undefined,
        modelRegistry: { getAvailable: () => [], hasConfiguredAuth: () => false },
      };

      const emit = async (event: string, payload: any) => {
        let last: any;
        for (const h of handlers.get(event) ?? []) {
          const res = await h(payload, ctx);
          if (res !== undefined) last = res;
        }
        return last;
      };

      await emit("session_start", { type: "session_start", reason: "startup" });

      // Nested reads inside an aborted outer call do not mutate tools.read() and do not poison dedup.
      const abortedNestedRead = await emit("tool_result", {
        type: "tool_result",
        toolCallId: "cm-aborted/1",
        parentToolCallId: "cm-aborted",
        toolName: "read",
        input: { path: "a.ts" },
        content: [{ type: "text", text: "raw a" }],
        isError: false,
      });
      expect(abortedNestedRead).toBeUndefined();
      await emit("agent_settled", { type: "agent_settled" });

      // Multi-level nested read + sibling nested read inside codemode call cm-1.
      const nestedA = await emit("tool_result", {
        type: "tool_result",
        toolCallId: "cm-1/1/1",
        parentToolCallId: "cm-1/1",
        toolName: "read",
        input: { path: "a.ts" },
        content: [{ type: "text", text: "raw a" }],
        isError: false,
      });
      expect(nestedA).toBeUndefined();

      const midTool = await emit("tool_result", {
        type: "tool_result",
        toolCallId: "cm-1/1",
        parentToolCallId: "cm-1",
        toolName: "helper",
        input: {},
        content: [{ type: "text", text: "helper result" }],
        isError: false,
      });
      expect(midTool).toBeUndefined();

      const nestedB = await emit("tool_result", {
        type: "tool_result",
        toolCallId: "cm-1/2",
        parentToolCallId: "cm-1",
        toolName: "read",
        input: { path: "b.ts" },
        content: [{ type: "text", text: "raw b" }],
        isError: false,
      });
      expect(nestedB).toBeUndefined();

      // Outer codemode tool_result flushes deduplicated pre-rendered blocks after the script output.
      const outer = await emit("tool_result", {
        type: "tool_result",
        toolCallId: "cm-1",
        toolName: "codemode",
        input: { code: "return 'ok';" },
        content: [
          { type: "text", text: "Script completed\nWall time 0.1 seconds\nOutput:\n" },
          { type: "text", text: "ok" },
        ],
        isError: false,
      });
      expect(outer?.content).toHaveLength(3);
      const injected = outer?.content[2]?.text ?? "";
      expect(injected).toContain('path="a.ts"');
      expect(injected).toContain('path="b.ts"');
      expect(injected.match(/ep-shared/g)).toHaveLength(1);
      expect(injected).toContain("ep-only-b");

      // Both ep-shared and ep-only-b are now marked seen for the remainder of the compaction epoch.
      const directAfter = await emit("tool_result", {
        type: "tool_result",
        toolCallId: "r-after",
        toolName: "read",
        input: { path: "b.ts" },
        content: [{ type: "text", text: "raw b" }],
        isError: false,
      });
      expect(directAfter).toBeUndefined();

      // After compaction resets dedup, concurrent nested reads overlapping on ep-shared deduplicate at flush.
      await emit("session_compact", {
        type: "session_compact",
        compactionEntry: { id: "cmp-2", parentId: null, firstKeptEntryId: "none" },
        fromExtension: false,
        reason: "manual",
        willRetry: false,
      });
      await Promise.all([
        emit("tool_result", {
          type: "tool_result",
          toolCallId: "cm-2/1",
          parentToolCallId: "cm-2",
          toolName: "read",
          input: { path: "a.ts" },
          content: [{ type: "text", text: "raw a" }],
          isError: false,
        }),
        emit("tool_result", {
          type: "tool_result",
          toolCallId: "cm-2/2",
          parentToolCallId: "cm-2",
          toolName: "read",
          input: { path: "b.ts" },
          content: [{ type: "text", text: "raw b" }],
          isError: false,
        }),
      ]);
      const concurrentOuter = await emit("tool_result", {
        type: "tool_result",
        toolCallId: "cm-2",
        toolName: "codemode",
        input: { code: "return 'ok';" },
        content: [{ type: "text", text: "ok" }],
        isError: false,
      });
      const concurrentInjected = concurrentOuter?.content[1]?.text ?? "";
      expect(concurrentInjected.match(/ep-shared/g)).toHaveLength(1);
      expect(concurrentInjected).toContain("ep-only-b");

      // After another compaction reset, 3 overlapping parallel top-level reads deduplicate cleanly.
      await emit("session_compact", {
        type: "session_compact",
        compactionEntry: { id: "cmp-3", parentId: null, firstKeptEntryId: "none" },
        fromExtension: false,
        reason: "manual",
        willRetry: false,
      });
      const [parallelA, parallelB, parallelC] = await Promise.all([
        emit("tool_result", {
          type: "tool_result",
          toolCallId: "par-a",
          toolName: "read",
          input: { path: "a.ts" },
          content: [{ type: "text", text: "raw a" }],
          isError: false,
        }),
        emit("tool_result", {
          type: "tool_result",
          toolCallId: "par-b",
          toolName: "read",
          input: { path: "b.ts" },
          content: [{ type: "text", text: "raw b" }],
          isError: false,
        }),
        emit("tool_result", {
          type: "tool_result",
          toolCallId: "par-c",
          toolName: "read",
          input: { path: "c.ts" },
          content: [{ type: "text", text: "raw c" }],
          isError: false,
        }),
      ]);
      const combinedParallel = [
        parallelA?.content[1]?.text ?? "",
        parallelB?.content[1]?.text ?? "",
        parallelC?.content[1]?.text ?? "",
      ].join("\n");
      expect(combinedParallel.match(/ep-shared/g)).toHaveLength(1);
      expect(combinedParallel.match(/ep-only-b/g)).toHaveLength(1);
      expect(combinedParallel.match(/ep-only-c/g)).toHaveLength(1);
    } finally {
      await rm(root, { recursive: true, force: true });
    }
  });

  it("captures nested codemode edits and large writes whose nestedCalls omit arguments on commit", async () => {
    const root = await mkdtemp(join(tmpdir(), "madeleine-lc-codemode-write-"));
    try {
      const repo = join(root, "repo");
      await mkdir(join(repo, ".git"), { recursive: true });
      const fileBig = join(repo, "big.ts");
      await writeFile(fileBig, "export const x = 1;\n");
      const realRepo = await realpath(repo);

      const observeRequests: any[] = [];
      const client: LifecycleClient = {
        async reconcileRepository() {
          return { checked: 0, landed: 0 };
        },
        async observeTurn(req) {
          observeRequests.push(req);
          return {
            created: true,
            current_head_by_worktree: { [realRepo]: "sha-commit" },
            episode: {
              id: "ep-codemode-write",
              conversation_id: "c1",
              conversation_key: req.conversation_key,
              harness: "pi",
              boundary_cursor: req.slice!.boundary_cursor,
              compaction_epoch: 0,
              summary_status: "pending",
              files: [{ path: "big.ts", landed: false }],
              entry_count: req.slice!.entries.length,
              started_at: "2026-01-01T00:00:00Z",
              ended_at: "2026-01-01T00:01:00Z",
              created_at: "2026-01-01T00:01:00Z",
            },
          };
        },
        async recordCheckpoint(req) {
          return {
            conversation: {
              id: "c1",
              conversation_key: req.conversation_key,
              compaction_epoch: 1,
              created_at: "2026-01-01T00:00:00Z",
              updated_at: "2026-01-01T00:00:00Z",
            },
            created: false,
          };
        },
        async listConversationBoundaries() {
          return [];
        },
        async listPendingEpisodes() {
          return [];
        },
        async publishEpisodeSummary() {
          throw new Error("unused");
        },
        async contextForPath(req) {
          return { path: req.path, episodes: [], rendered: "" };
        },
      };

      let head = "sha-base";
      const nowIso = new Date().toISOString();
      const git: GitRunner = {
        async headSHA() {
          return head;
        },
      };

      const handlers = new Map<string, Array<(event: any, ctx: any) => any>>();
      const pi = {
        on: (event: string, handler: any) => {
          const list = handlers.get(event) ?? [];
          list.push(handler);
          handlers.set(event, list);
        },
      } as any;

      const entries: any[] = [
        { type: "message", id: "e1", parentId: null, timestamp: nowIso, message: { role: "user", content: "write big.ts" } },
        {
          type: "message",
          id: "e2",
          parentId: "e1",
          timestamp: nowIso,
          message: {
            role: "toolResult",
            toolCallId: "cm-1",
            toolName: "codemode",
            content: [{ type: "text", text: "Script completed" }],
            isError: false,
            nestedCalls: {
              complete: false,
              calls: [
                { id: "cm-1/1", name: "write", argumentsBytes: 16384, status: "ok" },
                { id: "cm-1/2", name: "bash", arguments: { command: "git commit -am feat" }, status: "ok" },
              ],
            },
          },
        },
      ];

      const workspace = new WorkspaceTracker(client, git);
      const lifecycle = new MadeleineLifecycle(client, workspace, async () => true, () => true);
      lifecycle.register(pi);

      const ctx = {
        cwd: repo,
        signal: undefined,
        sessionManager: {
          getSessionFile: () => join(root, "s.jsonl"),
          getSessionId: () => "session-codemode-write",
          getLeafId: () => "e2",
          getEntries: () => entries,
        },
        model: undefined,
        modelRegistry: { getAvailable: () => [], hasConfiguredAuth: () => false },
      };

      const emit = async (event: string, payload: any) => {
        for (const h of handlers.get(event) ?? []) await h(payload, ctx);
      };

      await emit("session_start", { type: "session_start", reason: "startup" });
      await emit("before_agent_start", { type: "before_agent_start" });
      await emit("tool_result", {
        type: "tool_result",
        toolCallId: "cm-1/1",
        parentToolCallId: "cm-1",
        toolName: "write",
        input: { path: "big.ts", content: "x".repeat(16384) },
        content: [{ type: "text", text: "ok" }],
        isError: false,
      });
      await emit("tool_result", {
        type: "tool_result",
        toolCallId: "cm-1/2",
        parentToolCallId: "cm-1",
        toolName: "bash",
        input: { command: "git commit -am feat" },
        content: [{ type: "text", text: "committed" }],
        isError: false,
      });
      await emit("tool_result", {
        type: "tool_result",
        toolCallId: "cm-1",
        toolName: "codemode",
        input: { code: "..." },
        content: [{ type: "text", text: "Script completed" }],
        isError: false,
      });
      head = "sha-commit";
      await emit("agent_settled", { type: "agent_settled" });

      expect(observeRequests).toHaveLength(1);
      expect(observeRequests[0].worktrees).toEqual([{ repository_root: realRepo, previous_head: "sha-base" }]);
      expect(observeRequests[0].slice.files).toEqual([
        { repository_root: realRepo, path: fileBig },
      ]);
    } finally {
      await rm(root, { recursive: true, force: true });
    }
  });
});
