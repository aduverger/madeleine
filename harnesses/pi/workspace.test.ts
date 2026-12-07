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

      const resolveCalls: string[] = [];
      const reconcileCalls: string[] = [];
      const client: WorkspaceClient = {
        async resolveRepository(path) {
          resolveCalls.push(path);
          return { id: "repo-a-id", worktree_root: realRepoA, git_common_dir: join(realRepoA, ".git") };
        },
        async reconcileRepository(path) {
          reconcileCalls.push(path);
          return { repository_id: "repo-a-id", checked: 0, landed: 0 };
        },
      };

      let head = "sha-1";
      const git: GitRunner = {
        async headSHA() {
          return head;
        },
        async commitsBetween() {
          return [{ sha: "sha-2", authorDate: "2026-01-02T00:00:00Z", committerDate: "2026-01-02T00:00:00Z", subject: "feat: two" }];
        },
      };

      const tracker = new WorkspaceTracker(client, git);

      expect(await tracker.resolveForPath(nonGitFile)).toBeUndefined();
      expect(resolveCalls).toHaveLength(0);

      const info1 = await tracker.resolveForPath(fileA1);
      const info2 = await tracker.resolveForPath(fileA2);
      expect(info1?.repositoryID).toBe("repo-a-id");
      expect(info2?.repositoryID).toBe("repo-a-id");
      expect(resolveCalls).toHaveLength(1);
      expect(reconcileCalls).toEqual([realRepoA]);

      await tracker.markPathTouched(fileA1);
      head = "sha-2";
      const deltas = await tracker.checkTouchedHeadDeltas();
      expect(deltas).toHaveLength(1);
      expect(deltas[0]?.oldHead).toBe("sha-1");
      expect(deltas[0]?.newHead).toBe("sha-2");
      expect(deltas[0]?.commits).toHaveLength(1);
    } finally {
      await rm(root, { recursive: true, force: true });
    }
  });
});
