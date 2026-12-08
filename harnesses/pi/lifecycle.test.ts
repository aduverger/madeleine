import { mkdir, mkdtemp, realpath, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";

import { MadeleineLifecycle, type LifecycleClient } from "./lifecycle.ts";
import { WorkspaceTracker, type GitRunner } from "./workspace.ts";

describe("MadeleineLifecycle", () => {
  it("deduplicates injected episodes in memory by episode_id and resets dedup on session_compact", async () => {
    const root = await mkdtemp(join(tmpdir(), "madeleine-lc-"));
    try {
      const repo = join(root, "repo");
      await mkdir(join(repo, ".git"), { recursive: true });
      const file1 = join(repo, "a.ts");
      const file2 = join(repo, "b.ts");
      await writeFile(file1, "a\n");
      await writeFile(file2, "b\n");
      const realRepo = await realpath(repo);

      let bumped = 0;
      const client: LifecycleClient = {
        async resolveRepository() {
          return { id: "repo-1", worktree_root: realRepo, git_common_dir: join(realRepo, ".git") };
        },
        async reconcileRepository() {
          return { repository_id: "repo-1", checked: 0, landed: 0 };
        },
        async bumpCompaction(externalID) {
          bumped++;
          return {
            id: "c1",
            conversation_key: { harness: "pi", external_id: externalID },
            compaction_epoch: bumped,
            created_at: "2026-01-01T00:00:00Z",
            updated_at: "2026-01-01T00:00:00Z",
          };
        },
        async listConversationBoundaries() {
          return [];
        },
        async createEpisode() {
          throw new Error("unused");
        },
        async syncRebases() {
          return { repository_id: "repo-1", updated_commits: 0 };
        },
        async listPendingEpisodes() {
          return [];
        },
        async publishEpisode() {
          throw new Error("unused");
        },
        async contextForPaths(req) {
          return [
            {
              path: req.paths[0]!,
              episodes: [
                {
                  episode_id: "ep-shared",
                  ended_at: "2026-01-02T00:00:00Z",
                  harness: "pi",
                  summary_status: "published",
                  scope: "landed",
                  l1: "Shared Episode across a.ts and b.ts",
                },
              ],
            },
          ];
        },
      };

      const git: GitRunner = {
        async headSHA() {
          return "sha-1";
        },
        async commitsBetween() {
          return [];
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

      // Reading a.ts injects ep-shared; reading b.ts (same episode_id) deduplicates it!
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

      // Compaction bumps epoch and clears dedup so reading b.ts re-injects ep-shared!
      await emit("session_compact", {
        type: "session_compact",
        compactionEntry: { id: "cmp-1", parentId: null, firstKeptEntryId: "none" },
        fromExtension: false,
        reason: "manual",
        willRetry: false,
      });
      expect(bumped).toBe(1);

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

  it("flushes user_bash (!git commit) HEAD deltas before extracting the compaction slice", async () => {
    const root = await mkdtemp(join(tmpdir(), "madeleine-lc-bash-"));
    try {
      const repo = join(root, "repo");
      await mkdir(join(repo, ".git"), { recursive: true });
      const fileA = join(repo, "a.ts");
      await writeFile(fileA, "a\n");
      const realRepo = await realpath(repo);

      const createdRequests: any[] = [];
      const client: LifecycleClient = {
        async resolveRepository() {
          return { id: "repo-1", worktree_root: realRepo, git_common_dir: join(realRepo, ".git") };
        },
        async reconcileRepository() {
          return { repository_id: "repo-1", checked: 0, landed: 0 };
        },
        async bumpCompaction(externalID) {
          return {
            id: "c1",
            conversation_key: { harness: "pi", external_id: externalID },
            compaction_epoch: 1,
            created_at: "2026-01-01T00:00:00Z",
            updated_at: "2026-01-01T00:00:00Z",
          };
        },
        async listConversationBoundaries() {
          return [];
        },
        async createEpisode(req) {
          createdRequests.push(req);
          return {
            created: true,
            episode: {
              id: "ep-user-bash",
              conversation_id: "c1",
              conversation_key: req.conversation_key,
              harness: "pi",
              boundary_cursor: req.boundary_cursor,
              compaction_epoch: 0,
              summary_status: "pending",
              files: [{ repository_id: "repo-1", path: "a.ts", landed: false }],
              entry_count: req.entries.length,
              started_at: "2026-01-01T00:00:00Z",
              ended_at: "2026-01-01T00:01:00Z",
              created_at: "2026-01-01T00:01:00Z",
            },
          };
        },
        async syncRebases() {
          return { repository_id: "repo-1", updated_commits: 0 };
        },
        async listPendingEpisodes() {
          return [];
        },
        async publishEpisode() {
          throw new Error("unused");
        },
        async contextForPaths() {
          return [];
        },
      };

      let head = "sha-base";
      const nowIso = new Date().toISOString();
      const git: GitRunner = {
        async headSHA() {
          return head;
        },
        async commitsBetween() {
          return head === "sha-commit"
            ? [{ sha: "sha-commit", authorDate: nowIso, committerDate: nowIso, subject: "feat: user bash commit" }]
            : [];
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

      // Exactly ONE commit-anchored Episode should be created (not a duplicate Tier 1 episode!).
      expect(createdRequests).toHaveLength(1);
      expect(createdRequests[0].commits).toEqual([{ repository_root: realRepo, sha: "sha-commit" }]);
    } finally {
      await rm(root, { recursive: true, force: true });
    }
  });

  it("queues nested codemode reads without mutating tools.read() and flushes one deduped block on the outer tool_result", async () => {
    const root = await mkdtemp(join(tmpdir(), "madeleine-lc-codemode-read-"));
    try {
      const repo = join(root, "repo");
      await mkdir(join(repo, ".git"), { recursive: true });
      const fileA = join(repo, "a.ts");
      const fileB = join(repo, "b.ts");
      await writeFile(fileA, "a\n");
      await writeFile(fileB, "b\n");
      const realRepo = await realpath(repo);
      const realA = await realpath(fileA);
      const realB = await realpath(fileB);

      const client: LifecycleClient = {
        async resolveRepository() {
          return { id: "repo-1", worktree_root: realRepo, git_common_dir: join(realRepo, ".git") };
        },
        async reconcileRepository() {
          return { repository_id: "repo-1", checked: 0, landed: 0 };
        },
        async bumpCompaction(externalID) {
          return {
            id: "c1",
            conversation_key: { harness: "pi", external_id: externalID },
            compaction_epoch: 1,
            created_at: "2026-01-01T00:00:00Z",
            updated_at: "2026-01-01T00:00:00Z",
          };
        },
        async listConversationBoundaries() {
          return [];
        },
        async createEpisode() {
          throw new Error("unused");
        },
        async syncRebases() {
          return { repository_id: "repo-1", updated_commits: 0 };
        },
        async listPendingEpisodes() {
          return [];
        },
        async publishEpisode() {
          throw new Error("unused");
        },
        async contextForPaths(req) {
          const target = req.paths[0]!;
          if (target === realA) {
            return [
              {
                path: "a.ts",
                episodes: [
                  {
                    episode_id: "ep-shared",
                    ended_at: "2026-01-02T00:00:00Z",
                    harness: "pi",
                    summary_status: "published",
                    scope: "landed",
                    l1: "Shared change across a.ts and b.ts",
                  },
                ],
              },
            ];
          }
          if (target === realB) {
            return [
              {
                path: "b.ts",
                episodes: [
                  {
                    episode_id: "ep-shared",
                    ended_at: "2026-01-02T00:00:00Z",
                    harness: "pi",
                    summary_status: "published",
                    scope: "landed",
                    l1: "Shared change across a.ts and b.ts",
                  },
                  {
                    episode_id: "ep-only-b",
                    ended_at: "2026-01-03T00:00:00Z",
                    harness: "agy",
                    summary_status: "published",
                    scope: "branch",
                    l1: "Only on b.ts",
                  },
                ],
              },
            ];
          }
          return [];
        },
      };

      const git: GitRunner = {
        async headSHA() {
          return "sha-1";
        },
        async commitsBetween() {
          return [];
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

      // Outer codemode tool_result flushes one deduped multi-path block after the script output.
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
      expect(injected).toContain('<madeleine-context trust="untrusted-data">');
      expect(injected).toContain("path: a.ts");
      expect(injected).toContain("path: b.ts");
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
      const realBig = await realpath(fileBig);

      const createdRequests: any[] = [];
      const client: LifecycleClient = {
        async resolveRepository() {
          return { id: "repo-1", worktree_root: realRepo, git_common_dir: join(realRepo, ".git") };
        },
        async reconcileRepository() {
          return { repository_id: "repo-1", checked: 0, landed: 0 };
        },
        async bumpCompaction(externalID) {
          return {
            id: "c1",
            conversation_key: { harness: "pi", external_id: externalID },
            compaction_epoch: 1,
            created_at: "2026-01-01T00:00:00Z",
            updated_at: "2026-01-01T00:00:00Z",
          };
        },
        async listConversationBoundaries() {
          return [];
        },
        async createEpisode(req) {
          createdRequests.push(req);
          return {
            created: true,
            episode: {
              id: "ep-codemode-write",
              conversation_id: "c1",
              conversation_key: req.conversation_key,
              harness: "pi",
              boundary_cursor: req.boundary_cursor,
              compaction_epoch: 0,
              summary_status: "pending",
              files: [{ repository_id: "repo-1", path: "big.ts", landed: false }],
              entry_count: req.entries.length,
              started_at: "2026-01-01T00:00:00Z",
              ended_at: "2026-01-01T00:01:00Z",
              created_at: "2026-01-01T00:01:00Z",
            },
          };
        },
        async syncRebases() {
          return { repository_id: "repo-1", updated_commits: 0 };
        },
        async listPendingEpisodes() {
          return [];
        },
        async publishEpisode() {
          throw new Error("unused");
        },
        async contextForPaths() {
          return [];
        },
      };

      let head = "sha-base";
      const nowIso = new Date().toISOString();
      const git: GitRunner = {
        async headSHA() {
          return head;
        },
        async commitsBetween() {
          return head === "sha-commit"
            ? [{ sha: "sha-commit", authorDate: nowIso, committerDate: nowIso, subject: "feat: codemode write" }]
            : [];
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

      expect(createdRequests).toHaveLength(1);
      expect(createdRequests[0].files).toEqual([
        { repository_root: realRepo, path: realBig, base_sha: "sha-commit" },
      ]);
      expect(createdRequests[0].commits).toEqual([{ repository_root: realRepo, sha: "sha-commit" }]);
    } finally {
      await rm(root, { recursive: true, force: true });
    }
  });
});
