import { AdapterError, RPCClient } from "./rpc.ts";
import { createFakeMadeleine, healthyDoctorResult } from "./test-helper.ts";

describe("RPCClient (protocol v5)", () => {
  it("invokes doctor, status, and v5 RPC methods with protocol_version 5", async () => {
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
        "checkpoint.record": {
          result: { created: false },
        },
        "context.for_path": {
          contextEpisodeIDs: ["ep-1"],
        },
      },
    });
    try {
      const client = new RPCClient({ env: { MADELEINE_BIN: fake.binary } });
      const checks = await client.doctor("/workspace");
      expect(checks).toHaveLength(6);

      const status = await client.status();
      expect(status.published_episodes).toBe(4);

      const cp = await client.recordCheckpoint({
        conversation_key: { harness: "pi", external_id: "ext-1" },
      });
      expect(cp.created).toBe(false);

      const context = await client.contextForPath({
        repository_root: "/repo",
        path: "a.ts",
      });
      expect(context.episode_ids).toEqual(["ep-1"]);
      expect(context.rendered).toContain("<madeleine-context");

      const requests = await fake.requests();
      expect((requests[2]?.request as { protocol_version: number }).protocol_version).toBe(5);
    } finally {
      await fake.cleanup();
    }
  });

  it("rejects incompatible protocol version, remote errors, timeouts, and oversized output", async () => {
    const fake = await createFakeMadeleine({
      methods: {
        "episode.get": { protocolVersion: 4, result: {} },
        "transcript.get": { error: { code: "not_found", message: "missing" } },
        "repository.reconcile": { delayMs: 500, result: { checked: 0, landed: 0 } },
        "episode.search": { stdoutBytes: 2048 },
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
      await expect(client.searchEpisodes({ path: "/repo/a.ts", query: "q" })).rejects.toMatchObject({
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
