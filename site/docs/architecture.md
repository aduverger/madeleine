# Architecture & Security

Madeleine is designed around narrow, enforced module boundaries, local-first storage, and strict fail-open ergonomics.

## Single-Binary Module DAG

```text
cmd/madeleine            CLI entry point
internal/cli             doctor, status, episode, transcript, history, search, rpc, mcp, hook, summarize
internal/rpc             Protocol v5 JSON-over-stdio dispatch
internal/mcp             Stateless stdio MCP server
internal/harness/agy     AGY hook handlers, transcript parser, detached one-shot summarizer
internal/format          Canonical <madeleine-*> XML renderers & summary prompt/parser
internal/madeleine       Core *Service: 3-tier visibility, salience ranking, rebase/squash landing
internal/store           SQLite WAL persistence & FTS5 queries (sole modernc.org/sqlite owner)
internal/gitcmd          Argument-array git & gh execution (no shell strings)
internal/repopath        Repository-relative path normalization
```

- **Zero background daemon:** Every invocation is short-lived and exits cleanly. Background summarization uses an `flock`-guarded one-shot process that exits as soon as the pending queue is empty.
- **Thin harness adapters:** Both `harnesses/pi` (TypeScript, Protocol v5) and `harnesses/agy` (native plugin) delegate XML rendering, summary prompt/response validation, and Git/rebase/landing inspection to Go. Automated architectural tests (`test/arch`) and `golangci-lint` (`depguard`) enforce the import DAG and exported API snapshot.
- **SQLite WAL with zero-lock read fast path:** `internal/store` uses pure-Go `modernc.org/sqlite` in WAL mode with `foreign_keys=ON` and a 5-second busy timeout, checking `PRAGMA journal_mode` read-only first to avoid unnecessary write locks on concurrent reads.

## Trust Boundary & Privacy

- **Untrusted-data framing:** Every injected `<madeleine-context>` block and tool response (`<madeleine-episode>`, `<madeleine-transcript>`, `<madeleine-history>`, `<madeleine-search>`) is XML-escaped and explicitly marked `trust="untrusted-data"` with non-instruction framing.
- **Sanitized storage:** Madeleine strips file read outputs, edit/write file bodies, model thinking blocks, binary payloads, and recursively injected `<madeleine-context>` blocks before persisting transcript entries.
- **Local-first:** Nothing leaves your machine except your authenticated summary model call and optional `gh api` lookups for GitHub PR landing verification.
- **Fail open everywhere:** Missing binaries, Git errors, SQLite contention, offline `gh`, or summary model failures never block tool calls or session exit.
