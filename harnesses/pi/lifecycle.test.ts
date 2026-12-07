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
});
