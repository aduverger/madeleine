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
            summary_status: "published" as const,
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
