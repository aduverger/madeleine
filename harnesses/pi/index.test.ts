import { registerMadeleine, type MadeleineClient } from "./index.ts";
import { healthyDoctorResult } from "./test-helper.ts";

describe("registerMadeleine (v0.2)", () => {
  it("stays enabled in non-Git workspace roots and registers v0.2 tools and commands", async () => {
    const events: string[] = [];
    const tools: string[] = [];
    const commands: string[] = [];
    const handlers = new Map<string, Array<(event: any, ctx: any) => any>>();

    const pi = {
      on: (event: string, handler: any) => {
        events.push(event);
        const list = handlers.get(event) ?? [];
        list.push(handler);
        handlers.set(event, list);
      },
      registerTool: (tool: any) => tools.push(tool.name),
      registerCommand: (name: string) => commands.push(name),
    } as any;

    const client: MadeleineClient = {
      async doctor() {
        return healthyDoctorResult().checks.map((c) =>
          c.name === "repository" ? { ...c, ok: false, detail: "not a Git repository" } : c,
        );
      },
      async status() {
        return {
          repositories: 0,
          conversations: 0,
          published_episodes: 0,
          pending_episodes: 0,
          landed_commits: 0,
          unlanded_commits: 0,
        };
      },
      async reconcileRepository() {
        return { checked: 0, landed: 0 };
      },
      async observeTurn() {
        return { created: false };
      },
      async recordCheckpoint() {
        return { created: false };
      },
      async listConversationBoundaries() {
        return [];
      },
      async listPendingEpisodes() {
        return [];
      },
      async publishEpisodeSummary() {
        throw new Error("unused");
      },
      async contextForPath() {
        return { episode_ids: [], rendered: "" };
      },
      async getEpisode() {
        throw new Error("unused");
      },
      async getTranscript() {
        throw new Error("unused");
      },
      async searchEpisodes() {
        throw new Error("unused");
      },
    };

    registerMadeleine(pi, client);

    expect(tools.sort()).toEqual(["madeleine_episode", "madeleine_search", "madeleine_transcript"]);
    expect(commands).toEqual(["madeleine"]);
    expect(events).not.toContain("session_before_tree");
    expect(events).not.toContain("session_tree");
    expect(events).toContain("session_compact");
    expect(events).toContain("agent_settled");
    expect(events).toContain("user_bash");

    const notifications: string[] = [];
    const ctx = {
      cwd: "/non-git-workspace",
      hasUI: true,
      ui: { notify: (msg: string) => notifications.push(msg) },
      sessionManager: {
        getSessionFile: () => "/tmp/s.jsonl",
        getSessionId: () => "session-1",
        getLeafId: () => null,
        getEntries: () => [],
      },
      model: undefined,
      modelRegistry: { getAvailable: () => [], hasConfiguredAuth: () => false },
    };

    for (const h of handlers.get("session_start") ?? []) {
      await h({ type: "session_start", reason: "startup" }, ctx);
    }
    expect(notifications).toEqual([]);
  });

  it("retries doctor on subsequent session_start after a failed check instead of staying permanently disabled", async () => {
    const handlers = new Map<string, Array<(event: any, ctx: any) => any>>();
    const tools = new Map<string, any>();
    const pi = {
      on: (event: string, handler: any) => {
        const list = handlers.get(event) ?? [];
        list.push(handler);
        handlers.set(event, list);
      },
      registerTool: (tool: any) => tools.set(tool.name, tool),
      registerCommand: () => undefined,
    } as any;

    let doctorCalls = 0;
    const client: MadeleineClient = {
      async doctor() {
        doctorCalls++;
        if (doctorCalls === 1) throw new Error("transient doctor failure");
        return healthyDoctorResult().checks;
      },
      async status() {
        return {
          repositories: 0,
          conversations: 0,
          published_episodes: 0,
          pending_episodes: 0,
          landed_commits: 0,
          unlanded_commits: 0,
        };
      },
      async reconcileRepository() {
        return { checked: 0, landed: 0 };
      },
      async observeTurn() {
        return { created: false };
      },
      async recordCheckpoint() {
        return { created: false };
      },
      async listConversationBoundaries() {
        return [];
      },
      async listPendingEpisodes() {
        return [];
      },
      async publishEpisodeSummary() {
        throw new Error("unused");
      },
      async contextForPath() {
        return { episode_ids: [], rendered: "" };
      },
      async getEpisode(episodeID: string) {
        return { episode_id: episodeID, summary_status: "published", rendered: "<madeleine-episode/>" };
      },
      async getTranscript() {
        throw new Error("unused");
      },
      async searchEpisodes() {
        throw new Error("unused");
      },
    };

    registerMadeleine(pi, client);
    const ctx = {
      cwd: "/workspace",
      hasUI: false,
      ui: { notify: () => undefined },
      sessionManager: {
        getSessionFile: () => "/tmp/s.jsonl",
        getSessionId: () => "session-1",
        getLeafId: () => null,
        getEntries: () => [],
      },
      model: undefined,
      modelRegistry: { getAvailable: () => [], hasConfiguredAuth: () => false },
    };

    for (const h of handlers.get("session_start") ?? []) {
      await h({ type: "session_start", reason: "startup" }, ctx);
    }
    await expect(
      tools.get("madeleine_episode").execute("tc-1", { episode_id: "ep-1" }, undefined, () => undefined, ctx),
    ).rejects.toThrow("Madeleine is unavailable for this session.");

    for (const h of handlers.get("session_start") ?? []) {
      await h({ type: "session_start", reason: "new" }, ctx);
    }
    expect(doctorCalls).toBe(2);
    const ep = await tools.get("madeleine_episode").execute("tc-2", { episode_id: "ep-1" }, undefined, () => undefined, ctx);
    expect(ep.content[0].text).toBe("<madeleine-episode/>");
  });
});
