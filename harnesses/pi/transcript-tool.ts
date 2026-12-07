import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";
import { Type } from "typebox";

import { fitTranscriptPage, renderTranscriptView } from "./render.ts";
import { AdapterError, type TranscriptView } from "./rpc.ts";

interface TranscriptClient {
  getTranscript(
    episodeID: string,
    options?: { query?: string; offset?: number },
    signal?: AbortSignal,
  ): Promise<TranscriptView>;
}

export function registerTranscriptTool(
  pi: ExtensionAPI,
  client: TranscriptClient,
  isEnabled: () => boolean,
): void {
  pi.registerTool({
    name: "madeleine_transcript",
    label: "Madeleine Transcript",
    description:
      "Read or FTS5-search the verbatim sanitized Transcript of a Madeleine Episode. Pass query to retrieve matching turns with +/-1 neighbor context, or offset to page sequentially.",
    parameters: Type.Object(
      {
        episode_id: Type.String({ description: "Episode ID shown in <madeleine-context> or madeleine_episode" }),
        query: Type.Optional(Type.String({ description: "Optional FTS5 search query within the Episode transcript" })),
        offset: Type.Optional(Type.Integer({ minimum: 0, description: "Optional starting entry position for paging" })),
      },
      { additionalProperties: false },
    ),
    async execute(_toolCallID, params, signal) {
      if (!isEnabled()) throw new Error("Madeleine is unavailable for this session.");
      try {
        const transcript = await client.getTranscript(
          params.episode_id,
          { query: params.query, offset: params.offset },
          signal,
        );
        const visiblePage = fitTranscriptPage(transcript);
        return {
          content: [{ type: "text" as const, text: renderTranscriptView(visiblePage) }],
          details: {
            episode_id: visiblePage.episode_id,
            query: visiblePage.query,
            next_offset: visiblePage.next_offset,
            total_count: visiblePage.total_count,
          },
        };
      } catch (error) {
        throw new Error(toolErrorMessage(error));
      }
    },
  });
}

function toolErrorMessage(error: unknown): string {
  if (error instanceof AdapterError && error.code === "not_found") {
    return "Episode transcript was not found.";
  }
  return "Madeleine could not retrieve that Transcript.";
}
