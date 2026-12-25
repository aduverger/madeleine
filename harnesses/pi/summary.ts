import { type Api, type Model, uuidv7 } from "@earendil-works/pi-ai";
import type { ExtensionContext } from "@earendil-works/pi-coding-agent";

import type { PendingSummaryJob } from "./rpc.ts";

export const summaryTimeoutMs = 30_000;
export const summaryMaxTokens = 1_200;

const providerModelPreferences: Record<string, string[]> = {
  anthropic: ["claude-sonnet-6", "claude-sonnet-5-5", "claude-sonnet-5", "claude-sonnet-4", "sonnet", "haiku"],
  openai: ["gpt-6.1-terra", "terra", "gpt-5-mini", "gpt-4.1-mini", "gpt-4o-mini", "luna", "mini"],
  "openai-codex": ["gpt-6.1-terra", "terra", "gpt-5-mini", "gpt-4.1-mini", "gpt-4o-mini", "luna", "mini"],
  "azure-openai-responses": ["gpt-6.1-terra", "terra", "gpt-5-mini", "gpt-4.1-mini", "gpt-4o-mini", "luna", "mini"],
  google: ["helium", "hydrogen", "gemini-2.5-flash", "gemini-2.0-flash", "flash"],
  "google-vertex": ["helium", "hydrogen", "gemini-2.5-flash", "gemini-2.0-flash", "flash"],
  "google-ai-ultra": ["helium", "hydrogen", "gemini-2.5-flash", "gemini-2.0-flash", "flash"],
};

export interface SummaryClient {
  listPendingEpisodes(limit?: number, signal?: AbortSignal): Promise<PendingSummaryJob[]>;
  publishEpisodeSummary(episodeID: string, rawResponse: string, signal?: AbortSignal): Promise<void>;
}

export class SummaryQueue {
  private readonly attemptedEpisodeIDs = new Set<string>();
  private controller: AbortController | undefined;
  private queue: Promise<void> = Promise.resolve();

  constructor(
    private readonly client: SummaryClient,
    private readonly env: NodeJS.ProcessEnv = process.env,
  ) {}

  enqueueDrain(ctx: ExtensionContext): void {
    const controller = this.controller ?? new AbortController();
    this.controller = controller;
    if (controller.signal.aborted) return;

    const task = async () => {
      if (controller.signal.aborted) return;
      let pending: PendingSummaryJob[];
      try {
        pending = await this.client.listPendingEpisodes(20, controller.signal);
      } catch {
        return;
      }

      for (const item of pending) {
        if (controller.signal.aborted) return;
        const episodeID = item.episode_id;
        if (this.attemptedEpisodeIDs.has(episodeID)) continue;
        this.attemptedEpisodeIDs.add(episodeID);

        try {
          const rawResponse = await completeSummaryPrompt(item.prompt, ctx, controller.signal, this.env);
          await this.client.publishEpisodeSummary(episodeID, rawResponse, controller.signal);
        } catch {
          if (controller.signal.aborted) {
            this.attemptedEpisodeIDs.delete(episodeID);
          }
          // Fail open: episode remains pending and will be retried in a future session.
        }
      }
    };

    this.queue = this.queue.then(task, task);
  }

  stop(): void {
    this.controller?.abort();
    this.controller = undefined;
    this.attemptedEpisodeIDs.clear();
  }

  async waitForIdle(): Promise<void> {
    await this.queue;
  }
}

export function selectSummaryModel(
  ctx: ExtensionContext,
  env: NodeJS.ProcessEnv = process.env,
): Model<Api> | undefined {
  const available = typeof ctx.modelRegistry.getAvailable === "function"
    ? ctx.modelRegistry.getAvailable()
    : [];

  const override = env.MADELEINE_SUMMARY_MODEL?.trim();
  if (override) {
    const matchedOverride = matchModelOverride(override, available, ctx.model);
    if (matchedOverride && ctx.modelRegistry.hasConfiguredAuth(matchedOverride)) {
      return matchedOverride;
    }
  }

  const activeProvider = ctx.model?.provider;
  if (activeProvider && available.length > 0) {
    const providerModels = available.filter(
      (model) => model.provider === activeProvider && ctx.modelRegistry.hasConfiguredAuth(model),
    );
    const preferred = pickPreferredModel(activeProvider, providerModels);
    if (preferred) return preferred;
  }

  if (ctx.model && ctx.modelRegistry.hasConfiguredAuth(ctx.model)) {
    return ctx.model;
  }
  return available.find((model) => ctx.modelRegistry.hasConfiguredAuth(model));
}

export async function completeSummaryPrompt(
  prompt: string,
  ctx: ExtensionContext,
  lifecycleSignal?: AbortSignal,
  env: NodeJS.ProcessEnv = process.env,
): Promise<string> {
  const model = selectSummaryModel(ctx, env);
  if (!model) {
    throw new Error("No authenticated Pi summary model is available");
  }

  const timeout = summaryAbortSignal(lifecycleSignal);
  try {
    const response = await ctx.modelRegistry.complete(
      model,
      {
        messages: [{
          role: "user",
          content: [{ type: "text", text: prompt }],
          timestamp: Date.now(),
        }],
      },
      {
        signal: timeout.signal,
        cacheRetention: "none",
        sessionId: uuidv7(),
        maxTokens: summaryMaxTokens,
      },
    );
    if (response.stopReason !== "stop") {
      throw new Error(response.errorMessage || `Summary model stopped with ${response.stopReason}`);
    }
    return response.content
      .filter((block): block is { type: "text"; text: string } => block.type === "text")
      .map((block) => block.text)
      .join("\n");
  } finally {
    timeout.cleanup();
  }
}

function matchModelOverride(
  override: string,
  available: Model<Api>[],
  activeModel: Model<Api> | undefined,
): Model<Api> | undefined {
  const lower = override.toLowerCase();
  const slashIndex = lower.indexOf("/");
  if (slashIndex > 0) {
    const provider = lower.slice(0, slashIndex);
    const modelID = lower.slice(slashIndex + 1);
    const exact = available.find(
      (m) => m.provider.toLowerCase() === provider && m.id.toLowerCase() === modelID,
    );
    if (exact) return exact;
    if (
      activeModel &&
      activeModel.provider.toLowerCase() === provider &&
      activeModel.id.toLowerCase() === modelID
    ) {
      return activeModel;
    }
  }
  const exactID = available.find(
    (m) => m.id.toLowerCase() === lower || m.name.toLowerCase() === lower,
  );
  if (exactID) return exactID;
  if (
    activeModel &&
    (activeModel.id.toLowerCase() === lower || activeModel.name.toLowerCase() === lower)
  ) {
    return activeModel;
  }
  return available.find(
    (m) => m.id.toLowerCase().includes(lower) || m.name.toLowerCase().includes(lower),
  );
}

function pickPreferredModel(provider: string, models: Model<Api>[]): Model<Api> | undefined {
  const preferences = providerModelPreferences[provider.toLowerCase()];
  if (!preferences) return undefined;
  for (const needle of preferences) {
    const match = models.find(
      (m) => m.id.toLowerCase().includes(needle) || m.name.toLowerCase().includes(needle),
    );
    if (match) return match;
  }
  return undefined;
}

function summaryAbortSignal(lifecycleSignal?: AbortSignal): {
  signal: AbortSignal;
  cleanup(): void;
} {
  const controller = new AbortController();
  const abort = () => controller.abort();
  const timer = setTimeout(abort, summaryTimeoutMs);
  if (lifecycleSignal?.aborted) abort();
  else lifecycleSignal?.addEventListener("abort", abort, { once: true });

  return {
    signal: controller.signal,
    cleanup() {
      clearTimeout(timer);
      lifecycleSignal?.removeEventListener("abort", abort);
    },
  };
}
