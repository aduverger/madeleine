import { mkdir, mkdtemp, realpath, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";

import { WorkspaceTracker, type GitRunner, type WorkspaceClient } from "./workspace.ts";

describe("WorkspaceTracker", () => {
  it("skips non-Git files with zero RPC/git calls and caches Git worktrees per session", async () => {
    const root = await mkdtemp(join(tmpdir(), "madeleine-ws-"));
    try {
      const nonGitFile = join(root, "notes.md");
      await writeFile(nonGitFile, "hello\n");

      const repoA = join(root, "repo-a");
      await mkdir(join(repoA, ".git"), { recursive: true });
      await mkdir(join(repoA, "src"), { recursive: true });
      const fileA1 = join(repoA, "src", "one.ts");
      const fileA2 = join(repoA, "src", "two.ts");
      await writeFile(fileA1, "1\n");
      await writeFile(fileA2, "2\n");
      const realRepoA = await realpath(repoA);

      const reconcileCalls: string[] = [];
      let landedCount = 0;
      const client: WorkspaceClient = {
        async reconcileRepository(path) {
          reconcileCalls.push(path);
          return { checked: 1, landed: landedCount };
        },
      };

      let head = "sha-1";
      const git: GitRunner = {
        async headSHA() {
          return head;
        },
      };

      const tracker = new WorkspaceTracker(client, git);
      let landedNotified = 0;
      tracker.setOnReconcileLanded(() => {
        landedNotified++;
      });

      expect(await tracker.resolveForPath(nonGitFile)).toBeUndefined();
      expect(reconcileCalls).toHaveLength(0);

      const info1 = await tracker.resolveForPath(fileA1);
      const info2 = await tracker.resolveForPath(fileA2);
      expect(info1?.worktreeRoot).toBe(realRepoA);
      expect(info2?.worktreeRoot).toBe(realRepoA);
      expect(reconcileCalls).toEqual([realRepoA]);
      await new Promise((r) => setTimeout(r, 0));
      expect(landedNotified).toBe(0);

      // On reset + landed > 0, callback fires so lifecycle can drain newly folded pending summaries.
      tracker.reset();
      landedCount = 2;
      await tracker.resolveForPath(fileA1);
      await new Promise((r) => setTimeout(r, 0));
      expect(landedNotified).toBe(1);

      await tracker.markPathTouched(fileA1);
      head = "sha-2";
      const changed = await tracker.collectChangedWorktrees();
      expect(changed).toEqual([{ repository_root: realRepoA, previous_head: "sha-1" }]);
    } finally {
      await rm(root, { recursive: true, force: true });
    }
  });
});
