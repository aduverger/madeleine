import { registerEpisodeTool } from "./episode-tool.ts";
import { AdapterError } from "./rpc.ts";

describe("madeleine_episode tool", () => {
  it("fetches pre-rendered episode directly by episode_id without gating on cwd", async () => {
    let registered: any;
    const pi = {
      registerTool: (tool: any) => {
        registered = tool;
      },
    } as any;

    const client = {
      async getEpisode(episodeID: string) {
        if (episodeID === "missing") throw new AdapterError("remote", "not found", "not_found");
        return {
          episode: {
            id: episodeID,
            conversation_id: "c1",
            conversation_key: { harness: "pi", external_id: "e1" },
            harness: "pi",
            boundary_cursor: "b1",
            compaction_epoch: 0,
            summary_status: "published" as const,
            l1: "L1 rationale",
            l2: "L2 detailed brief",
            files: [{ repository_label: "repo-a", path: "a.ts", landed: true }],
            entry_count: 4,
            started_at: "2026-01-01T00:00:00Z",
            ended_at: "2026-01-01T00:02:00Z",
            created_at: "2026-01-01T00:02:00Z",
          },
          rendered: '<madeleine-episode trust="untrusted-data" episode_id="ep-1">\n[repo-a] a.ts [landed]\nL2 detailed brief\n</madeleine-episode>',
        };
      },
    };

    registerEpisodeTool(pi, client, () => true);
    const result = await registered.execute("tc-1", { episode_id: "ep-1" }, undefined);
    expect(result.content[0].text).toContain("L2 detailed brief");
    expect(result.content[0].text).toContain("[repo-a] a.ts [landed]");
    expect(result.details).toEqual({ episode_id: "ep-1", summary_status: "published" });

    await expect(registered.execute("tc-2", { episode_id: "missing" }, undefined)).rejects.toThrow(
      "Episode was not found.",
    );
  });
});
