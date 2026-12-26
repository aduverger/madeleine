import { mkdir, mkdtemp, realpath, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";

import { registerHistoryTool } from "./history-tool.ts";
import { WorkspaceTracker } from "./workspace.ts";

describe("madeleine_history tool", () => {
  it("lists eligible episodes chronologically for a file path or repository with offset pagination", async () => {
    const root = await mkdtemp(join(tmpdir(), "madeleine-history-"));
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

      const historyCalls: any[] = [];
      const client = {
        async historyEpisodes(request: any) {
          historyCalls.push(request);
          return {
            ...(request.path ? { path: "app.ts" } : {}),
            ...(request.offset === undefined ? { next_offset: 20 } : {}),
            total_count: 25,
            rendered: request.path
              ? '<madeleine-history trust="untrusted-data" path="app.ts">\nhistory page\n</madeleine-history>'
              : '<madeleine-history trust="untrusted-data" scope="repo">\nhistory page\n</madeleine-history>',
          };
        },
      };

      registerHistoryTool(pi, client, workspace, () => true, () => "conv-1");
      const result = await registered.execute(
        "tc-1",
        { path: "repo-a/app.ts" },
        undefined,
        () => undefined,
        { cwd: root },
      );

      expect(historyCalls).toHaveLength(1);
      expect(historyCalls[0].repository_root).toBe(realRepo);
      expect(historyCalls[0].path).toBe(join(root, "repo-a/app.ts"));
      expect(historyCalls[0].conversation_key).toEqual({ harness: "pi", external_id: "conv-1" });
      expect(result.details).toEqual({ path: "app.ts", next_offset: 20, total_count: 25 });
      expect(result.content[0].text).toContain("history page");

      const repoWide = await registered.execute(
        "tc-2",
        { repository_root: "repo-a", offset: 5 },
        undefined,
        () => undefined,
        { cwd: root },
      );
      expect(historyCalls).toHaveLength(2);
      expect(historyCalls[1].repository_root).toBe(realRepo);
      expect(historyCalls[1].path).toBeUndefined();
      expect(historyCalls[1].offset).toBe(5);
      expect(repoWide.details).toEqual({ total_count: 25 });
      expect(repoWide.content[0].text).toContain('scope="repo"');
    } finally {
      await rm(root, { recursive: true, force: true });
    }
  });
});
