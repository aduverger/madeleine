import { AdapterError, RPCClient } from "./rpc.ts";
import { createFakeMadeleine, healthyDoctorResult } from "./test-helper.ts";

describe("RPCClient (protocol v2)", () => {
  it("invokes doctor, status, and v2 RPC methods with protocol_version 2", async () => {
    const fake = await createFakeMadeleine({
      doctor: { result: healthyDoctorResult() },
      status: {
        result: {
          repositories: 2,
          conversations: 3,
          published_episodes: 4,
          pending_episodes: 1,
          landed_commits: 5,
          unlanded_commits: 2,
        },
      },
      methods: {
        "repository.resolve": {
          result: { id: "repo-1", worktree_root: "/repo", git_common_dir: "/repo/.git" },
        },
        "conversation.bump_compaction": {
          result: {
            id: "conv-1",
            conversation_key: { harness: "pi", external_id: "ext-1" },
            compaction_epoch: 1,
            created_at: "2026-01-01T00:00:00Z",
            updated_at: "2026-01-01T00:00:00Z",
          },
        },
        "context.for_paths": {
          contextEpisodes: [
            {
              episode_id: "ep-1",
              ended_at: "2026-01-02T00:00:00Z",
              harness: "pi",
              summary_status: "published",
              scope: "branch",
              l1: "Added retry logic.",
            },
          ],
        },
      },
    });
    try {
      const client = new RPCClient({ env: { MADELEINE_BIN: fake.binary } });
      const checks = await client.doctor("/workspace");
      expect(checks).toHaveLength(6);

      const status = await client.status();
      expect(status.published_episodes).toBe(4);

      const repo = await client.resolveRepository("/repo");
      expect(repo.id).toBe("repo-1");

      const conv = await client.bumpCompaction("ext-1");
      expect(conv.compaction_epoch).toBe(1);

      const contexts = await client.contextForPaths({
        repository_id: "repo-1",
        repository_root: "/repo",
        paths: ["a.ts"],
      });
      expect(contexts[0]?.episodes[0]?.scope).toBe("branch");

      const requests = await fake.requests();
      expect((requests[2]?.request as { protocol_version: number }).protocol_version).toBe(2);
    } finally {
      await fake.cleanup();
    }
  });

  it("rejects incompatible protocol version, remote errors, timeouts, and oversized output", async () => {
    const fake = await createFakeMadeleine({
      methods: {
        "episode.get": { protocolVersion: 1, result: {} },
        "transcript.get": { error: { code: "not_found", message: "missing" } },
        "repository.reconcile": { delayMs: 500, result: { repository_id: "r", checked: 0, landed: 0 } },
        "path.search": { stdoutBytes: 2048 },
      },
    });
    try {
      const client = new RPCClient({
        env: { MADELEINE_BIN: fake.binary },
        timeoutMs: 2_000,
        maxOutputBytes: 1024,
      });

      await expect(client.getEpisode("ep-1")).rejects.toMatchObject({ kind: "invalid_response" });
      await expect(client.getTranscript("ep-1")).rejects.toMatchObject({
        kind: "remote",
        code: "not_found",
      });
      await expect(client.searchPath({ path: "/repo/a.ts", query: "q" })).rejects.toMatchObject({
        kind: "oversized_output",
      });

      const shortTimeoutClient = new RPCClient({
        env: { MADELEINE_BIN: fake.binary },
        timeoutMs: 100,
      });
      await expect(shortTimeoutClient.reconcileRepository("/repo")).rejects.toMatchObject({
        kind: "timeout",
      });

      const missing = new RPCClient({ env: { MADELEINE_BIN: "/nonexistent/madeleine-bin" } });
      await expect(missing.doctor("/repo")).rejects.toBeInstanceOf(AdapterError);
    } finally {
      await fake.cleanup();
    }
  });
});
