<p align="center">
  <img src="./assets/madeleine-logo.png" alt="Madeleine" width="760">
</p>

<p align="center">
  <strong>Historical context for agents, attached to the files they explore.</strong>
</p>

> A famous example of involuntary memory is when, in his book In Search of Lost Time, Marcel Proust is reminded of his childhood by the taste of a madeleine cake dunked in tea.

Madeleine is a local-first memory layer for agents. When an agent reads a
file, Madeleine retrieves Episodes from earlier agent work that intentionally
modified that file. Navigation remains the sole top-level
relevance signal: there is no embedding search, vector database, reranker, or
persistent background daemon.

Madeleine ships as one standalone Go binary + SQLite database with native
adapters for [Pi](./harnesses/pi) and [Antigravity CLI (`agy`)](./harnesses/agy),
plus a shared stdio MCP server (`madeleine mcp`). Episodes created in one
harness are immediately readable from the other.

## Install

Install the Go binary first (requires `madeleine` on `PATH`, or `MADELEINE_BIN`
for Pi):

```sh
go install github.com/aduverger/madeleine/cmd/madeleine@latest
madeleine doctor
```

### Pi

```sh
pi install npm:@aduverger/pi-madeleine
```

Requires Node.js 22.19 or newer and an authenticated Pi model. Verify inside Pi
with `/madeleine doctor` or `/madeleine status`.

### Antigravity CLI (`agy`)

```sh
agy plugin install ./harnesses/agy
```

Zero Node.js dependency. Hooks, detached summarization, and MCP tools run
directly through the `madeleine` binary. See [`harnesses/agy/README.md`](./harnesses/agy/README.md)
for details.

## How it works

Madeleine has two product objects and three progressive disclosure levels:

- **Conversation** — a harness-owned thread keyed by `(harness, external_id)`
  that can span multiple repositories and tracks a monotonic `compaction_epoch`.
- **Episode** — one bounded interval of agent work anchored to a commit (or a
  pre-compaction slice), storing harness-edited `(repository, path)` rows,
  observed commits with rebase fingerprints, L1/L2 summaries, and a sanitized
  verbatim Transcript indexed with SQLite FTS5.

### Progressive disclosure

1. **L1 (automatic on exact path read):** 1–2 sentences focused on *why*,
   constraints, and gotchas (salience-ranked: up to 5 Episodes by default,
   expanding up to 7 on files with multiple `[incident]`/`[decision]`
   invariants via 4 salient + 3 recent reserved slots while demoting `routine`
   maintenance, deduplicated per compaction epoch). Pending summaries fall back
   immediately to commit subjects.
2. **L2 (`madeleine_episode`):** Concise implementation brief covering goal,
   rationale, rejected alternatives, tests, caveats, commits, and modified
   files grouped by repository.
3. **Transcript (`madeleine_transcript` / `madeleine_search`):** Verbatim
   sanitized entries (`user`, `assistant`, `branch_summary`, `mutation`,
   `commit`) with SQLite FTS5 search (±1 neighbor context) or stable paging.

### Three-tier visibility & rebase/squash survival

- **Tier 3 — Landed:** Verified ancestors of `origin/HEAD` (direct merges,
  fast-forwards, or GitHub squash/rebase-merged PRs via `gh api`, intersected
  with the landed commit's changed paths so reverted files stay hidden). Pure
  SQLite on read with zero `git` calls.
- **Tier 2 — Branch-local:** Unlanded commits that are ancestors of current
  `HEAD`, surviving `git rebase origin/main` and `git commit --amend` via
  `git patch-id --stable` and `(author_email, author_date, subject)`.
- **Tier 1 — Session-live:** Uncommitted pre-compaction edits in the same
  Conversation, retroactively graduating to Tier 2 when committed.
- **Anti-echo:** Episodes from the caller's own current `(conversation, compaction_epoch)`
  are never echoed back while still live in context.

## CLI & Tools

Shell commands:

```sh
madeleine doctor
madeleine status [--json]
madeleine episode <episode-id>
madeleine transcript <episode-id> [--query <q>] [--offset <n>]
madeleine history [--path <file>] [--repo <dir>] [--offset <n>]
madeleine search <query> [--path <file>] [--repo <dir>]
madeleine mcp
```

Pi slash commands:

```text
/madeleine status
/madeleine doctor
```

Tools (native in Pi; stdio MCP in `agy` via `madeleine mcp`):

```text
madeleine_episode    { episode_id }
madeleine_transcript { episode_id, query?, offset? }
madeleine_history    { path?, repository_root?, offset? }
madeleine_search     { query, path?, repository_root? }
```

## Storage and configuration

- `MADELEINE_HOME` overrides Madeleine's data directory (default:
  `~/Library/Application Support/madeleine` on macOS;
  `$XDG_DATA_HOME/madeleine` or `~/.local/share/madeleine` on Linux).
- `MADELEINE_SUMMARY_MODEL` overrides the fast/mid summary model across both Pi
  and `agy` (AGY default: `gemini-helium-low`).
- `MADELEINE_BIN` overrides Go binary discovery for Pi.

SQLite runs in WAL mode with foreign keys enabled, a 5-second busy timeout, and
FTS5 full-text indexing.

## Trust and privacy

Madeleine stores locally only harness-edited paths, commit metadata, generated
L1/L2 summaries, and sanitized conversation slices (`user`, `assistant`,
`branch_summary`, `mutation`, `commit`). It strips read outputs, edit/write
file bodies, thinking blocks, binary payloads, and recursively injected
`<madeleine-context>` blocks. All injected and tool-returned history is framed
as untrusted reference data (`trust="untrusted-data"`).

All harness integrations fail open and never run LLM calls on session exit.

## Development

```sh
make check
npm --prefix harnesses/pi ci
npm --prefix harnesses/pi run check
make pack-check
```

See [`docs/design.md`](./docs/design.md) for the v0.2 architecture and
[`docs/plan13.md`](./docs/plan13.md), [`docs/plan14.md`](./docs/plan14.md), and
[`docs/plan15.md`](./docs/plan15.md) for the implementation plans.

## License

Madeleine is licensed under the [Apache License 2.0](./LICENSE).
