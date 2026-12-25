import type { ExtensionAPI, ExtensionContext } from "@earendil-works/pi-coding-agent";

import { registerCommands } from "./commands.ts";
import { registerEpisodeTool } from "./episode-tool.ts";
import { registerHistoryTool } from "./history-tool.ts";
import { MadeleineLifecycle, type LifecycleClient } from "./lifecycle.ts";
import {
  AdapterError,
  binaryInstallMessage,
  type DoctorCheck,
  type HistoryEpisodesRequest,
  type RenderedEpisode,
  type RenderedHistoryResult,
  type RenderedSearchResult,
  type RenderedTranscript,
  RPCClient,
  type SearchEpisodesRequest,
  type StatusSummary,
} from "./rpc.ts";
import { registerSearchTool } from "./search-tool.ts";
import { registerTranscriptTool } from "./transcript-tool.ts";
import { WorkspaceTracker, type GitRunner } from "./workspace.ts";

export interface MadeleineClient extends LifecycleClient {
  doctor(repositoryRoot: string): Promise<DoctorCheck[]>;
  status(): Promise<StatusSummary>;
  getEpisode(episodeID: string, signal?: AbortSignal): Promise<RenderedEpisode>;
  getTranscript(
    episodeID: string,
    options?: { query?: string; offset?: number },
    signal?: AbortSignal,
  ): Promise<RenderedTranscript>;
  historyEpisodes(request: HistoryEpisodesRequest, signal?: AbortSignal): Promise<RenderedHistoryResult>;
  searchEpisodes(request: SearchEpisodesRequest, signal?: AbortSignal): Promise<RenderedSearchResult>;
}

const requiredDoctorChecks = [
  "binary_version",
  "data_directory",
  "application",
  "schema_version",
  "git_executable",
];

export interface RegisterMadeleineOptions {
  git?: GitRunner;
  nowMs?: () => number;
}

export function registerMadeleine(
  pi: ExtensionAPI,
  client: MadeleineClient = new RPCClient(),
  options: RegisterMadeleineOptions = {},
): MadeleineLifecycle {
  let enabled = false;
  let detection: Promise<void> | undefined;

  const detect = async (ctx: ExtensionContext) => {
    let disabledMessage = "Madeleine is disabled for this session.";
    try {
      enabled = doctorPassed(await client.doctor(ctx.cwd));
    } catch (error) {
      enabled = false;
      if (error instanceof AdapterError && error.kind === "unavailable") {
        disabledMessage = binaryInstallMessage;
      }
    }
    if (!enabled) {
      detection = undefined;
      if (ctx.hasUI) {
        ctx.ui.notify(disabledMessage, "warning");
      }
    }
  };

  const ready = async (ctx: ExtensionContext) => {
    detection ??= detect(ctx);
    await detection;
    return enabled;
  };

  const workspace = new WorkspaceTracker(client, options.git);
  const lifecycle = new MadeleineLifecycle(
    client,
    workspace,
    ready,
    () => enabled,
    options.nowMs,
  );

  lifecycle.register(pi);
  registerEpisodeTool(pi, client, () => enabled);
  registerTranscriptTool(pi, client, () => enabled);
  registerHistoryTool(pi, client, workspace, () => enabled, () => lifecycle.currentExternalID());
  registerSearchTool(pi, client, workspace, () => enabled, () => lifecycle.currentExternalID());
  registerCommands(pi, client);
  return lifecycle;
}

function doctorPassed(checks: DoctorCheck[]): boolean {
  const checksByName = new Map(checks.map((check) => [check.name, check.ok]));
  return requiredDoctorChecks.every((name) => checksByName.get(name) === true);
}

export default function madeleineExtension(pi: ExtensionAPI): void {
  registerMadeleine(pi);
}
