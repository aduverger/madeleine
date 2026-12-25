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
          async reconcileRepository() {
            return { checked: 0, landed: 0 };
          },
        },
        {
          async headSHA() {
            return "abc123";
          },
        },
      );

      const searchCalls: any[] = [];
      const client = {
        async searchEpisodes(request: any) {
          searchCalls.push(request);
          return {
            ...(request.path ? { path: "app.ts" } : {}),
            query: request.query,
            hit_count: 1,
            rendered: request.path
              ? '<madeleine-search trust="untrusted-data" path="app.ts" query="retry">\nretry guard\n</madeleine-search>'
              : '<madeleine-search trust="untrusted-data" scope="repo" query="retry">\nretry guard\n</madeleine-search>',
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
      expect(searchCalls[0].repository_root).toBe(realRepo);
      expect(searchCalls[0].path).toBe(join(root, "repo-a/app.ts"));
      expect(searchCalls[0].conversation_key).toEqual({ harness: "pi", external_id: "conv-1" });
      expect(result.content[0].text).toContain("retry guard");

      const repoWide = await registered.execute(
        "tc-2",
        { query: "retry", repository_root: "repo-a" },
        undefined,
        () => undefined,
        { cwd: root },
      );
      expect(searchCalls).toHaveLength(2);
      expect(searchCalls[1].repository_root).toBe(realRepo);
      expect(searchCalls[1].path).toBeUndefined();
      expect(repoWide.details.path).toBeUndefined();
      expect(repoWide.content[0].text).toContain('scope="repo"');
    } finally {
      await rm(root, { recursive: true, force: true });
    }
  });
});
