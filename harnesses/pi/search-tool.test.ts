import { mkdir, mkdtemp, realpath, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";

import { registerSearchTool } from "./search-tool.ts";
import { WorkspaceTracker } from "./workspace.ts";

describe("madeleine_search tool", () => {
  it("resolves target file's repo and searches eligible episodes via FTS5", async () => {
    const root = await mkdtemp(join(tmpdir(), "madeleine-search-"));
    try {
      const repoDir = join(root, "repo-a");
      await mkdir(join(repoDir, ".git"), { recursive: true });
      const filePath = join(repoDir, "app.ts");
      await writeFile(filePath, "export const x = 1;\n");
      const realRepo = await realpath(repoDir);

      let registered: any;
      const pi = {
        registerTool: (tool: any) => {
          registered = tool;
        },
      } as any;

      const workspace = new WorkspaceTracker(
        {
          async resolveRepository() {
            return { id: "repo-a-id", worktree_root: realRepo, git_common_dir: join(realRepo, ".git") };
          },
          async reconcileRepository() {
            return { repository_id: "repo-a-id", checked: 0, landed: 0 };
          },
        },
        {
          async headSHA() {
            return "abc123";
          },
          async commitsBetween() {
            return [];
          },
        },
      );

      const searchCalls: any[] = [];
      const client = {
        async searchPath(request: any) {
          searchCalls.push(request);
          return {
            repository_id: "repo-a-id",
            path: "app.ts",
            query: request.query,
            hits: [
              {
                episode_id: "ep-1",
                ended_at: "2026-01-02T00:00:00Z",
                harness: "pi",
                scope: "branch" as const,
                l1: "Added retry guard.",
                entries: [{ position: 1, kind: "assistant" as const, text: "retry guard", matched: true }],
              },
            ],
          };
        },
      };

      registerSearchTool(pi, client, workspace, () => true, () => "conv-1");
      const result = await registered.execute(
        "tc-1",
        { path: "repo-a/app.ts", query: "retry" },
        undefined,
        () => undefined,
        { cwd: root },
      );

      expect(searchCalls).toHaveLength(1);
      expect(searchCalls[0].repository_id).toBe("repo-a-id");
      expect(searchCalls[0].conversation_key).toEqual({ harness: "pi", external_id: "conv-1" });
      expect(result.content[0].text).toContain("retry guard");
    } finally {
      await rm(root, { recursive: true, force: true });
    }
  });
});
