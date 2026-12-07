import type {
  ExtensionAPI,
  ExtensionCommandContext,
} from "@earendil-works/pi-coding-agent";

import {
  AdapterError,
  binaryInstallMessage,
  type DoctorCheck,
  type StatusSummary,
} from "./rpc.ts";

const usage = "Usage: /madeleine status | doctor";

interface CommandClient {
  doctor(repositoryRoot: string): Promise<DoctorCheck[]>;
  status(): Promise<StatusSummary>;
}

export function registerCommands(pi: ExtensionAPI, client: CommandClient): void {
  pi.registerCommand("madeleine", {
    description: "Show Madeleine status or run doctor checks",
    handler: async (argumentsText, ctx) => {
      const argumentsList = argumentsText.trim().split(/\s+/).filter(Boolean);
      switch (argumentsList[0]) {
        case "status":
          if (argumentsList.length !== 1) return showUsage(ctx);
          return showStatus(client, ctx);
        case "doctor":
          if (argumentsList.length !== 1) return showUsage(ctx);
          return showDoctor(client, ctx);
        default:
          return showUsage(ctx);
      }
    },
  });
}

async function showStatus(client: CommandClient, ctx: ExtensionCommandContext): Promise<void> {
  try {
    const summary = await client.status();
    const lines = [
      `Repositories: ${summary.repositories}`,
      `Conversations: ${summary.conversations}`,
      `Episodes: ${summary.published_episodes} published, ${summary.pending_episodes} pending`,
      `Commits: ${summary.landed_commits} landed, ${summary.unlanded_commits} unlanded`,
    ];
    ctx.ui.notify(lines.join("\n"), "info");
  } catch (error) {
    const message = error instanceof AdapterError && error.kind === "unavailable"
      ? binaryInstallMessage
      : "Madeleine status is unavailable.";
    ctx.ui.notify(message, "error");
  }
}

async function showDoctor(client: CommandClient, ctx: ExtensionCommandContext): Promise<void> {
  try {
    const checks = await client.doctor(ctx.cwd);
    const lines = checks.map(
      (check) => `${check.ok ? "ok" : "failed"}: ${check.name} — ${check.detail}`,
    );
    ctx.ui.notify(lines.join("\n"), checks.every((check) => check.ok) ? "info" : "warning");
  } catch (error) {
    const message = error instanceof AdapterError && error.kind === "unavailable"
      ? binaryInstallMessage
      : "Madeleine doctor is unavailable.";
    ctx.ui.notify(message, "error");
  }
}

function showUsage(ctx: ExtensionCommandContext): void {
  ctx.ui.notify(usage, "info");
}
