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
});
