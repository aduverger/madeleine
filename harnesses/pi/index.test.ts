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
        // Even if repository check were false, Madeleine stays enabled in workspace mode.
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
      async resolveRepository(path) {
        return { id: "r1", worktree_root: path, git_common_dir: `${path}/.git` };
      },
      async reconcileRepository() {
        return { repository_id: "r1", checked: 0, landed: 0 };
      },
      async bumpCompaction(externalID) {
        return {
          id: "c1",
          conversation_key: { harness: "pi", external_id: externalID },
          compaction_epoch: 1,
          created_at: "2026-01-01T00:00:00Z",
          updated_at: "2026-01-01T00:00:00Z",
        };
      },
      async listConversationBoundaries() {
        return [];
      },
      async createEpisode() {
        throw new Error("unused");
      },
      async syncRebases() {
        return { repository_id: "r1", updated_commits: 0 };
      },
      async listPendingEpisodes() {
        return [];
      },
      async publishEpisode() {
        throw new Error("unused");
      },
      async contextForPaths() {
        return [];
      },
      async getEpisode() {
        throw new Error("unused");
      },
      async getTranscript() {
        throw new Error("unused");
      },
      async searchPath() {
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
});
