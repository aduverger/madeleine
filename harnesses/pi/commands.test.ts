import { registerCommands } from "./commands.ts";

describe("/madeleine commands (v0.2)", () => {
  it("supports status and doctor and rejects removed capture/abandon commands", async () => {
    let handler: any;
    const pi = {
      registerCommand: (_name: string, cmd: any) => {
        handler = cmd.handler;
      },
    } as any;

    const notifications: Array<{ message: string; level: string }> = [];
    const ctx = {
      cwd: "/workspace",
      ui: {
        notify: (message: string, level: string) => notifications.push({ message, level }),
      },
    };

    const client = {
      async status() {
        return {
          repositories: 2,
          conversations: 3,
          published_episodes: 5,
          pending_episodes: 1,
          landed_commits: 4,
          unlanded_commits: 2,
        };
      },
      async doctor() {
        return [{ name: "repository", ok: true, detail: "workspace mode (not a Git repository)" }];
      },
    };

    registerCommands(pi, client);

    await handler("status", ctx);
    expect(notifications.at(-1)?.message).toContain("Episodes: 5 published, 1 pending");
    expect(notifications.at(-1)?.message).toContain("Commits: 4 landed, 2 unlanded");

    await handler("doctor", ctx);
    expect(notifications.at(-1)?.message).toContain("workspace mode");

    await handler("capture", ctx);
    expect(notifications.at(-1)?.message).toBe("Usage: /madeleine status | doctor");

    await handler("abandon cap-1", ctx);
    expect(notifications.at(-1)?.message).toBe("Usage: /madeleine status | doctor");
  });
});
