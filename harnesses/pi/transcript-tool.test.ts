import { registerTranscriptTool } from "./transcript-tool.ts";
import { AdapterError } from "./rpc.ts";

describe("madeleine_transcript tool", () => {
  it("supports FTS5 query and sequential offset paging by episode_id", async () => {
    let registered: any;
    const pi = {
      registerTool: (tool: any) => {
        registered = tool;
      },
    } as any;

    const calls: Array<{ episodeID: string; options: any }> = [];
    const client = {
      async getTranscript(episodeID: string, options: any = {}) {
        calls.push({ episodeID, options });
        if (episodeID === "missing") throw new AdapterError("remote", "missing", "not_found");
        return {
          transcript: {
            episode_id: episodeID,
            query: options.query,
            entries: [
              { position: 4, kind: "user" as const, text: "neighbor" },
              { position: 5, kind: "assistant" as const, text: "matched backoff detail", matched: true },
            ],
            total_count: 10,
            next_offset: options.query ? undefined : 6,
          },
          rendered: '<madeleine-transcript trust="untrusted-data" episode_id="ep-1">\n[5] assistant [match]:\nmatched backoff detail\n</madeleine-transcript>',
        };
      },
    };

    registerTranscriptTool(pi, client, () => true);

    const queryResult = await registered.execute("tc-1", { episode_id: "ep-1", query: "backoff" }, undefined);
    expect(queryResult.content[0].text).toContain("[5] assistant [match]:");
    expect(calls[0]).toEqual({ episodeID: "ep-1", options: { query: "backoff", offset: undefined } });

    const pageResult = await registered.execute("tc-2", { episode_id: "ep-1", offset: 4 }, undefined);
    expect(pageResult.details.next_offset).toBe(6);

    await expect(registered.execute("tc-3", { episode_id: "missing" }, undefined)).rejects.toThrow(
      "Episode transcript was not found.",
    );
  });
});
