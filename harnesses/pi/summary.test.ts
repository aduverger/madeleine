import {
  fitSinglePassInput,
  generateEpisodeSummary,
  selectSummaryModel,
  SummaryQueue,
  validateSummary,
} from "./summary.ts";
import type { PendingEpisode } from "./rpc.ts";

function fakeModel(provider: string, id: string, contextWindow = 128_000) {
  return { id, name: id, provider, contextWindow, maxTokens: 8_192 } as any;
}

describe("summary model selection, single-pass truncation, and queue", () => {
  it("honors MADELEINE_SUMMARY_MODEL, then provider fast/mid preference, then active model", () => {
    const opus = fakeModel("anthropic", "claude-opus-4");
    const sonnet = fakeModel("anthropic", "claude-sonnet-4");
    const haiku = fakeModel("anthropic", "claude-haiku-4");
    const flash = fakeModel("google", "gemini-2.5-flash");

    const ctx = {
      model: opus,
      modelRegistry: {
        getAvailable: () => [opus, haiku, sonnet, flash],
        hasConfiguredAuth: () => true,
      },
    } as any;

    expect(selectSummaryModel(ctx, {})?.id).toBe("claude-sonnet-4");
    expect(selectSummaryModel(ctx, { MADELEINE_SUMMARY_MODEL: "google/gemini-2.5-flash" })?.id).toBe(
      "gemini-2.5-flash",
    );
    expect(selectSummaryModel(ctx, { MADELEINE_SUMMARY_MODEL: "claude-haiku-4" })?.id).toBe(
      "claude-haiku-4",
    );
  });

  it("parses strict JSON and tolerates fenced JSON while enforcing l1 length", () => {
    const parsed = validateSummary('```json\n{"l1":"Why we changed it.","l2":"Full brief."}\n```');
    expect(parsed).toEqual({ l1: "Why we changed it.", l2: "Full brief." });
    expect(() =>
      validateSummary(JSON.stringify({ l1: "a".repeat(401), l2: "brief" })),
    ).toThrow(/400 Unicode characters/);
  });

  it("applies single-pass head+tail truncation when an extreme slice exceeds the window", () => {
    const huge = `HEAD_MARKER ${"x".repeat(60_000)} TAIL_MARKER`;
    const fitted = fitSinglePassInput(huge, 3_000);
    expect(fitted).toContain("HEAD_MARKER");
    expect(fitted).toContain("TAIL_MARKER");
    expect(fitted).toContain("middle of oversized episode truncated");
  });

  it("drains pending episodes sequentially oldest-first and aborts cleanly on stop()", async () => {
    const published: Array<{ id: string; l1: string }> = [];
    const pending: PendingEpisode[] = [
      {
        episode: {
          id: "ep-1",
          conversation_id: "c1",
          conversation_key: { harness: "pi", external_id: "e1" },
          harness: "pi",
          boundary_cursor: "b1",
          compaction_epoch: 0,
          summary_status: "pending",
          files: [{ repository_id: "r1", path: "a.ts", landed: false }],
          entry_count: 1,
          started_at: "2026-01-01T00:00:00Z",
          ended_at: "2026-01-01T00:01:00Z",
          created_at: "2026-01-01T00:01:00Z",
        },
        entries: [{ kind: "user", text: "Fix race condition" }],
      },
    ];

    const client = {
      async listPendingEpisodes() {
        return pending;
      },
      async publishEpisode(id: string, l1: string, l2: string) {
        published.push({ id, l1 });
        return { ...pending[0]!.episode, summary_status: "published" as const, l1, l2 };
      },
    };

    const model = fakeModel("anthropic", "claude-sonnet-4");
    const ctx = {
      model,
      modelRegistry: {
        getAvailable: () => [model],
        hasConfiguredAuth: () => true,
        async complete() {
          return {
            role: "assistant",
            stopReason: "stop",
            content: [{ type: "text", text: JSON.stringify({ l1: "Fixed race.", l2: "Brief." }) }],
          };
        },
      },
    } as any;

    const summary = await generateEpisodeSummary("test input", ctx);
    expect(summary.l1).toBe("Fixed race.");

    const queue = new SummaryQueue(client);
    queue.enqueueDrain(ctx);
    await queue.waitForIdle();
    expect(published).toEqual([{ id: "ep-1", l1: "Fixed race." }]);

    // Already attempted in this runtime: second drain does not re-summarize.
    queue.enqueueDrain(ctx);
    await queue.waitForIdle();
    expect(published).toHaveLength(1);
    queue.stop();
  });

  it("retries an episode aborted by stop() (e.g., /new or /resume) on the next drain", async () => {
    const published: string[] = [];
    const pending: PendingEpisode[] = [
      {
        episode: {
          id: "ep-aborted",
          conversation_id: "c1",
          conversation_key: { harness: "pi", external_id: "e1" },
          harness: "pi",
          boundary_cursor: "b1",
          compaction_epoch: 0,
          summary_status: "pending",
          files: [{ repository_id: "r1", path: "a.ts", landed: false }],
          entry_count: 1,
          started_at: "2026-01-01T00:00:00Z",
          ended_at: "2026-01-01T00:01:00Z",
          created_at: "2026-01-01T00:01:00Z",
        },
        entries: [{ kind: "user", text: "Fix bug" }],
      },
    ];

    const client = {
      async listPendingEpisodes() {
        return pending;
      },
      async publishEpisode(id: string, l1: string, l2: string) {
        published.push(id);
        return { ...pending[0]!.episode, summary_status: "published" as const, l1, l2 };
      },
    };

    const model = fakeModel("anthropic", "claude-sonnet-4");
    let firstCall = true;
    let blockedResolve: (() => void) | undefined;
    const blocked = new Promise<void>((r) => {
      blockedResolve = r;
    });
    const ctx = {
      model,
      modelRegistry: {
        getAvailable: () => [model],
        hasConfiguredAuth: () => true,
        async complete(_model: unknown, _req: unknown, opts?: { signal?: AbortSignal }) {
          if (firstCall) {
            firstCall = false;
            blockedResolve?.();
            await new Promise<void>((_resolve, reject) => {
              opts?.signal?.addEventListener("abort", () => reject(new Error("aborted")), { once: true });
            });
          }
          return {
            role: "assistant",
            stopReason: "stop",
            content: [{ type: "text", text: JSON.stringify({ l1: "Fixed after retry.", l2: "Brief." }) }],
          };
        },
      },
    } as any;

    const queue = new SummaryQueue(client);
    queue.enqueueDrain(ctx);
    await blocked;
    queue.stop();
    await queue.waitForIdle();
    expect(published).toEqual([]);

    queue.enqueueDrain(ctx);
    await queue.waitForIdle();
    expect(published).toEqual(["ep-aborted"]);
  });
});
