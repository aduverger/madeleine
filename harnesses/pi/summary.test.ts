import {
  completeSummaryPrompt,
  selectSummaryModel,
  SummaryQueue,
} from "./summary.ts";
import type { PendingSummaryJob } from "./rpc.ts";

function fakeModel(provider: string, id: string, contextWindow = 128_000) {
  return { id, name: id, provider, contextWindow, maxTokens: 8_192 } as any;
}

describe("summary model selection and queue", () => {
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

  it("drains pending episodes using Go-built prompts and forwards raw responses to Go for validation", async () => {
    const published: Array<{ id: string; rawResponse: string }> = [];
    const seenPrompts: string[] = [];
    const pending: PendingSummaryJob[] = [
      {
        episode: {
          id: "ep-1",
          conversation_id: "c1",
          conversation_key: { harness: "pi", external_id: "e1" },
          harness: "pi",
          boundary_cursor: "b1",
          compaction_epoch: 0,
          summary_status: "pending",
          files: [{ path: "a.ts", landed: false }],
          entry_count: 1,
          started_at: "2026-01-01T00:00:00Z",
          ended_at: "2026-01-01T00:01:00Z",
          created_at: "2026-01-01T00:01:00Z",
        },
        prompt: "Prebuilt Go summary prompt for ep-1",
      },
    ];

    const client = {
      async listPendingEpisodes() {
        return pending;
      },
      async publishEpisodeSummary(id: string, rawResponse: string) {
        published.push({ id, rawResponse });
        return { ...pending[0]!.episode, summary_status: "published" as const };
      },
    };

    const rawJSON = JSON.stringify({ l1: "Fixed race.", l2: "Brief." });
    const model = fakeModel("anthropic", "claude-sonnet-4");
    const ctx = {
      model,
      modelRegistry: {
        getAvailable: () => [model],
        hasConfiguredAuth: () => true,
        async complete(_model: unknown, req: any) {
          seenPrompts.push(req.messages[0].content[0].text);
          return {
            role: "assistant",
            stopReason: "stop",
            content: [{ type: "text", text: rawJSON }],
          };
        },
      },
    } as any;

    const direct = await completeSummaryPrompt("direct prompt", ctx);
    expect(direct).toBe(rawJSON);

    const queue = new SummaryQueue(client);
    queue.enqueueDrain(ctx);
    await queue.waitForIdle();
    expect(seenPrompts).toContain("Prebuilt Go summary prompt for ep-1");
    expect(published).toEqual([{ id: "ep-1", rawResponse: rawJSON }]);

    // Already attempted in this runtime: second drain does not re-summarize.
    queue.enqueueDrain(ctx);
    await queue.waitForIdle();
    expect(published).toHaveLength(1);
    queue.stop();
  });

  it("retries an episode aborted by stop() (e.g., /new or /resume) on the next drain", async () => {
    const published: string[] = [];
    const pending: PendingSummaryJob[] = [
      {
        episode: {
          id: "ep-aborted",
          conversation_id: "c1",
          conversation_key: { harness: "pi", external_id: "e1" },
          harness: "pi",
          boundary_cursor: "b1",
          compaction_epoch: 0,
          summary_status: "pending",
          files: [{ path: "a.ts", landed: false }],
          entry_count: 1,
          started_at: "2026-01-01T00:00:00Z",
          ended_at: "2026-01-01T00:01:00Z",
          created_at: "2026-01-01T00:01:00Z",
        },
        prompt: "Prebuilt prompt for ep-aborted",
      },
    ];

    const client = {
      async listPendingEpisodes() {
        return pending;
      },
      async publishEpisodeSummary(id: string) {
        published.push(id);
        return { ...pending[0]!.episode, summary_status: "published" as const };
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
