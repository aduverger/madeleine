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
    const opus = fakeModel("anthropic", "claude-opus-5-5");
    const sonnet4 = fakeModel("anthropic", "claude-sonnet-4-6");
    const sonnet5 = fakeModel("anthropic", "claude-sonnet-5");
    const sonnet55 = fakeModel("anthropic", "claude-sonnet-5-5");
    const sonnet6 = fakeModel("anthropic", "claude-sonnet-6");
    const haiku = fakeModel("anthropic", "claude-haiku-5-5");
    const terra56 = fakeModel("openai", "gpt-5.6-terra");
    const terra61 = fakeModel("openai", "gpt-6.1-terra");
    const astra = fakeModel("openai", "gpt-6.3-astra");
    const flash = fakeModel("google", "gemini-2.5-flash");
    const hydrogen = fakeModel("google", "gemini-4-hydrogen");
    const helium = fakeModel("google", "gemini-helium");

    const makeCtx = (active: any, available: any[]) =>
      ({
        model: active,
        modelRegistry: {
          getAvailable: () => available,
          hasConfiguredAuth: () => true,
        },
      }) as any;

    const anthropicCtx = makeCtx(opus, [opus, haiku, sonnet4, sonnet5, sonnet55, flash]);
    expect(selectSummaryModel(anthropicCtx, {})?.id).toBe("claude-sonnet-5-5");
    expect(
      selectSummaryModel(makeCtx(opus, [opus, sonnet4, sonnet55, sonnet6]), {})?.id,
    ).toBe("claude-sonnet-6");
    expect(
      selectSummaryModel(makeCtx(astra, [astra, terra56, terra61]), {})?.id,
    ).toBe("gpt-6.1-terra");
    expect(
      selectSummaryModel(makeCtx(hydrogen, [flash, hydrogen, helium]), {})?.id,
    ).toBe("gemini-helium");
    expect(selectSummaryModel(anthropicCtx, { MADELEINE_SUMMARY_MODEL: "google/gemini-2.5-flash" })?.id).toBe(
      "gemini-2.5-flash",
    );
    expect(selectSummaryModel(anthropicCtx, { MADELEINE_SUMMARY_MODEL: "claude-haiku-5-5" })?.id).toBe(
      "claude-haiku-5-5",
    );
  });

  it("drains pending episodes using Go-built prompts and forwards raw responses to Go for validation", async () => {
    const published: Array<{ id: string; rawResponse: string }> = [];
    const seenPrompts: string[] = [];
    const pending: PendingSummaryJob[] = [
      {
        episode_id: "ep-1",
        prompt: "Prebuilt Go summary prompt for ep-1",
      },
    ];

    const client = {
      async listPendingEpisodes() {
        return pending;
      },
      async publishEpisodeSummary(id: string, rawResponse: string) {
        published.push({ id, rawResponse });
      },
    };

    const rawJSON = JSON.stringify({ l1: "Fixed race.", l2: "Brief.", category: "incident" });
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
        episode_id: "ep-aborted",
        prompt: "Prebuilt prompt for ep-aborted",
      },
    ];

    const client = {
      async listPendingEpisodes() {
        return pending;
      },
      async publishEpisodeSummary(id: string) {
        published.push(id);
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
            content: [{ type: "text", text: JSON.stringify({ l1: "Fixed after retry.", l2: "Brief.", category: "change" }) }],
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
