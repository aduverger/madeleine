import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";
import { Type } from "typebox";

import { renderEpisode } from "./render.ts";
import { AdapterError, type EpisodeDetail } from "./rpc.ts";

interface EpisodeClient {
  getEpisode(episodeID: string, signal?: AbortSignal): Promise<EpisodeDetail>;
}

export function registerEpisodeTool(
  pi: ExtensionAPI,
  client: EpisodeClient,
  isEnabled: () => boolean,
): void {
  pi.registerTool({
    name: "madeleine_episode",
    label: "Madeleine Episode",
    description:
      "Retrieve the longer L2 implementation brief, commits, and repo-labeled modified paths for a Madeleine Episode ID.",
    parameters: Type.Object(
      {
        episode_id: Type.String({ description: "Episode ID shown in <madeleine-context>" }),
      },
      { additionalProperties: false },
    ),
    async execute(_toolCallID, params, signal) {
      if (!isEnabled()) {
        throw new Error("Madeleine is unavailable for this session.");
      }
      try {
        const episode = await client.getEpisode(params.episode_id, signal);
        return {
          content: [{ type: "text" as const, text: renderEpisode(episode) }],
          details: { episode_id: episode.episode_id, summary_status: episode.summary_status },
        };
      } catch (error) {
        throw new Error(toolErrorMessage(error));
      }
    },
  });
}

function toolErrorMessage(error: unknown): string {
  if (error instanceof AdapterError && error.code === "not_found") {
    return "Episode was not found.";
  }
  return "Madeleine could not retrieve that Episode.";
}
