# Madeleine for Antigravity CLI (`agy`)

Native Antigravity plugin for [Madeleine](https://github.com/aduverger/madeleine). Zero Node.js runtime dependency — everything runs directly through the `madeleine` Go binary.

## Prerequisites

Install the `madeleine` binary on `PATH`:

```sh
go install github.com/aduverger/madeleine/cmd/madeleine@main
madeleine doctor
```

## Install Plugin

From a local clone of this repository:

```sh
agy plugin install ./harnesses/agy
```

Or install globally from GitHub:

```sh
agy plugin install https://github.com/aduverger/madeleine --path harnesses/agy
```

Verify the plugin is active:

```sh
agy plugin list
madeleine status
```

## How It Works

- **Automatic L1 recall on read:** `PostToolUse` (`read_file` / `view_file`) queries Madeleine's 3-tier visibility index and queues unseen L1 summaries; `PostInvocation` injects them as a single `<madeleine-context trust="untrusted-data">` system message.
- **Commit & rebase observation:** `PreInvocation` and `PostToolUse` snapshot worktree `HEAD`s without interfering with `PreToolUse` permissions. On `Stop`, Madeleine checks `HEAD` deltas, persists new Episodes (~20 ms, zero LLM calls), and tracks `git rebase` / `git commit --amend` without creating duplicates.
- **Compaction awareness:** Detecting a `CHECKPOINT` entry from `/compact` in `transcript_full.jsonl` saves any uncommitted pre-compaction edits as a Tier 1 Episode, bumps `compaction_epoch`, and clears per-epoch deduplication.
- **Fast async summarization:** A file-locked, detached one-shot worker (`madeleine summarize --harness agy`) drains pending Episodes using `agy --model gemini-4-hydrogen-low --effort low --output-format json --json-schema ...` with `MADELEINE_SUMMARIZING=1` and cleans up its ephemeral print-mode conversation afterward.
- **MCP drill-down:** `mcp_config.json` exposes `madeleine_episode`, `madeleine_transcript`, and `madeleine_search` over `madeleine mcp`.

## Configuration

- `MADELEINE_SUMMARY_MODEL`: Override the default summary model (`gemini-4-hydrogen-low`).
- `MADELEINE_HOME`: Override the SQLite data directory.
- `PLUGIN_DATA`: Automatically provided by `agy` for per-conversation runtime state (falls back to `$MADELEINE_HOME/agy-state`).
