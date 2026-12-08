import {
  fitTranscriptPage,
  renderEpisode,
  renderFileContext,
  renderFileContexts,
  renderSearchResult,
  renderTranscriptView,
} from "./render.ts";

describe("Pi v0.2 renderers", () => {
  it("renders scope badges for non-landed episodes and escapes XML", () => {
    const rendered = renderFileContext({
      path: "src/a.ts",
      episodes: [
        {
          episode_id: "ep-1",
          ended_at: "2026-01-02T00:00:00Z",
          harness: "pi",
          summary_status: "pending",
          scope: "branch",
          l1: "feat: escape <xml> & quotes",
        },
        {
          episode_id: "ep-2",
          ended_at: "2026-01-01T00:00:00Z",
          harness: "agy",
          summary_status: "published",
          scope: "landed",
          l1: "Landed summary.",
        },
      ],
    });
    expect(rendered).toContain("[branch]");
    expect(rendered).toContain("escape &lt;xml&gt; &amp; quotes");
    expect(rendered).not.toContain("[landed]");
  });

  it("renders multi-path madeleine-context blocks with path sections", () => {
    expect(renderFileContexts([])).toBeUndefined();

    const multi = renderFileContexts([
      {
        path: "src/a.ts",
        episodes: [
          {
            episode_id: "ep-1",
            ended_at: "2026-01-02T00:00:00Z",
            harness: "pi",
            summary_status: "published",
            scope: "landed",
            l1: "First summary",
          },
        ],
      },
      {
        path: "src/b.ts",
        episodes: [
          {
            episode_id: "ep-2",
            ended_at: "2026-01-03T00:00:00Z",
            harness: "agy",
            summary_status: "published",
            scope: "branch",
            l1: "Second summary",
          },
        ],
      },
    ]);
    expect(multi).toContain('<madeleine-context trust="untrusted-data">');
    expect(multi).toContain("\npath: src/a.ts\n- ep-1 | 2026-01-02T00:00:00Z | pi\n  First summary");
    expect(multi).toContain("\npath: src/b.ts\n- ep-2 | 2026-01-03T00:00:00Z | agy [branch]\n  Second summary");
  });

  it("renders repo-labeled files, commits, and pending notice in madeleine_episode", () => {
    const output = renderEpisode({
      episode_id: "ep-1",
      conversation_id: "c1",
      conversation_key: { harness: "pi", external_id: "ext-1" },
      harness: "pi",
      summary_status: "pending",
      l1: "feat: retry",
      l2: "",
      files: [{ repository_id: "r1", repository_label: "github.com/acme/app", path: "a.ts", landed: true }],
      commits: [{ repository_id: "r1", repository_label: "github.com/acme/app", original_sha: "1234567890abcdef", current_sha: "1234567890abcdef", subject: "feat: retry", branch: "feat/retry" }],
      entry_count: 12,
      started_at: "2026-01-01T00:00:00Z",
      ended_at: "2026-01-01T00:05:00Z",
    });
    expect(output).toContain("Transcript entries: 12");
    expect(output).toContain("[github.com/acme/app] a.ts [landed]");
    expect(output).toContain("(branch: feat/retry)");
    expect(output).toContain("summary pending");
  });

  it("fits whole paged transcript entries within Pi's 50KB limit and renders search hits", () => {
    const entries = Array.from({ length: 6 }, (_, i) => ({
      position: i,
      kind: "assistant" as const,
      text: "x".repeat(15 * 1024),
    }));
    const fitted = fitTranscriptPage({
      episode_id: "ep-1",
      entries,
      total_count: 6,
    });
    expect(fitted.entries).toHaveLength(3);
    expect(fitted.next_offset).toBe(3);

    const rendered = renderTranscriptView(fitted);
    expect(rendered).toContain("Next offset: 3");
    expect(rendered).not.toContain("truncated to Pi's");

    const search = renderSearchResult({
      repository_id: "r1",
      path: "a.ts",
      query: "retry",
      hits: [
        {
          episode_id: "ep-1",
          ended_at: "2026-01-02T00:00:00Z",
          harness: "pi",
          scope: "branch",
          l1: "Added retry.",
          entries: [{ position: 2, kind: "assistant", text: "Using retry backoff", matched: true }],
        },
      ],
    });
    expect(search).toContain('<madeleine-search trust="untrusted-data" path="a.ts" query="retry">');
    expect(search).toContain("[2] assistant [match]:");
  });
});
