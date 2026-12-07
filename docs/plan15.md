# Plan 15 — Antigravity CLI (`agy`) Plugin & Detached One-Shot Summarizer

- **Status:** proposed (PR 3 of 3; depends on [Plan 13](plan13.md))
- **Design authority:** [design.md](design.md) (§7, §9)

## Outcome

A native Antigravity plugin under `harnesses/agy/` installable with `agy plugin install`, powered directly by the `madeleine` Go binary (zero Node.js runtime dependency):
- Automatic L1 injection on file reads (`PostToolUse` + `PostInvocation` `injectSteps`).
- Turn-level commit & rebase observation on `Stop`, extracting sanitized slices from AGY's `transcript.jsonl` by `step_index`.
- Non-blocking L1/L2 summarization via a file-locked detached one-shot worker (`madeleine summarize --harness agy`) invoking `agy -p --model Hydrogen --effort low --output-format json --json-schema ...`.
- `madeleine_episode`, `madeleine_transcript`, and `madeleine_search` exposed via `mcp_config.json` (`madeleine mcp`).

## Step 0 — Feasibility Check (before coding)

In a disposable workspace with real `agy` CLI, verify:
- [ ] Run `agy models` and record the exact CLI model identifier for `Hydrogen`.
- [ ] Run a minimal test hook in `.agents/hooks.json` and log the exact `toolCall.name` and `toolCall.args` keys sent to `PreToolUse` / `PostToolUse` for file reads (`read_file` vs `view_file`), edits (`edit_file`, `write_file`), and shell commands (`run_command`).
- [ ] Confirm `PostInvocation` returning `{"injectSteps": [{"systemMessage": {"systemMessage": "<madeleine-context>..."}}]}` runs right after tool calls, is visible to the model on the next step, and renders acceptably in the CLI TUI.
- [ ] Inspect a real `transcript.jsonl` after running `/compact` to see whether AGY writes a compaction step entry (enabling compaction-epoch detection in hooks).
- [ ] Test `MADELEINE_SUMMARIZING=1 agy -p --model <Hydrogen> --effort low --output-format json --json-schema ... --disable-slash-commands` for latency, JSON output shape, and whether it creates an entry in `agy conversations list` (and whether `--settings` or cleanup is needed).

If any contract differs, adjust the AGY hook/summarizer wiring before implementing.

## Work

### AGY Transcript Parser & Hook Driver (`internal/harness/agy`)
- [ ] Implement `transcript.jsonl` parser (`internal/harness/agy/transcript.go`):
  - Read entries strictly after `last_step_index` up to `current_step_index`.
  - `USER_INPUT`: extract inner `<USER_REQUEST>...</USER_REQUEST>` body (stripping `<ADDITIONAL_METADATA>` and `<USER_SETTINGS_CHANGE>`).
  - `PLANNER_RESPONSE`: extract visible `content` as `assistant` entry (omit `thinking`), and extract `edit_file` / `write_file` (plus IDE/App edit tool names if present) tool calls—handling stringified JSON `args` values cleanly.
  - Omit `GENERIC` read/command outputs, binary payloads, and recursive `<madeleine-context>` blocks.
  - Detect compaction entries if confirmed in Step 0 and bump `compaction_epoch` + clear per-conversation dedup state.
- [ ] Implement `madeleine hook agy` (`internal/harness/agy/hook.go`):
  - Immediately emit `{}` and exit `0` when `MADELEINE_SUMMARIZING=1` (prevents hook recursion).
  - Maintain tiny per-conversation runtime state file under `$PLUGIN_DATA` (or `$MADELEINE_HOME/agy-state/<conversation_id>.json`): cached worktree `HEAD`s, queued L1 blocks for the next `PostInvocation`, in-epoch `injected_episode_ids`, and `last_step_index`.
  - `SessionStart`: initialize state, spawn detached `madeleine reconcile-bg` and `madeleine summarize --harness agy`, return `{}` in <20 ms.
  - `PreToolUse` (`run_command`): snapshot initial worktree `HEAD`s for touched repos in this turn (no-op if already snapshotted this turn).
  - `PostToolUse` (read matcher verified in Step 0): resolve file's repo (cached), call `ContextForPaths`, dedup by `episode_id`, append unseen L1 entries to the per-conversation pending-injection queue, and return `{}` (never setting `overwriteResult`).
  - `PostToolUse` (edit/write matcher): record the file's worktree as touched this turn so `Stop` checks its `HEAD`.
  - `PostInvocation`: drain any queued L1 blocks from state, render one combined `<madeleine-context trust="untrusted-data">` block, and emit `injectSteps` with `systemMessage`.
  - `Stop`: on `NO_TOOL_CALL` (or `USER_CANCELED` if commits were made), check `HEAD` deltas on touched worktrees, run `CreateEpisode` (or `SyncRebases`), clear turn `HEAD` snapshots, spawn detached `madeleine summarize --harness agy`, and return `{}` in <30 ms.

### Detached One-Shot Summarizer (`internal/harness/agy/summarize.go`)
- [ ] Implement `madeleine summarize --harness agy`:
  - Acquire a non-blocking lock file (`$MADELEINE_HOME/summarize.lock`); if another worker already holds it, exit `0` immediately.
  - Loop over `ListPendingEpisodes` (oldest first, at most one attempt per Episode per invocation):
    - Render the sanitized Episode transcript + commit messages + modified paths using the shared prompt template.
    - Execute `agy -p --model <model> --effort low --output-format json --json-schema <l1_l2_schema> --disable-slash-commands` (model from `MADELEINE_SUMMARY_MODEL` or default `Hydrogen`) with `MADELEINE_SUMMARIZING=1` and a 30 s timeout.
    - Validate `{l1, l2}` (non-empty, `l1` ≤ 400 Unicode chars) and call `PublishEpisodeSummary`.
  - Exit cleanly as soon as the queue is drained (never stays resident).
- [ ] Add `madeleine reconcile-bg --repo <path>` helper spawned detached by `SessionStart` so landing reconciliation never blocks synchronous AGY hooks.

### Native AGY Plugin Bundle (`harnesses/agy/`)
- [ ] Create `harnesses/agy/plugin.json` manifest (`name: "madeleine"`).
- [ ] Create `harnesses/agy/hooks.json` at the plugin root wiring `SessionStart`, `PreToolUse`, `PostToolUse`, `PostInvocation`, and `Stop` to `madeleine hook agy` with short timeouts (e.g., 5 s).
- [ ] Create `harnesses/agy/mcp_config.json` registering the `madeleine` stdio MCP server (`madeleine mcp`).
- [ ] Create `harnesses/agy/rules/AGENTS.md` (concise instructions explaining `<madeleine-context>` untrusted reference blocks and when to call `madeleine_episode`, `madeleine_transcript`, and `madeleine_search`).
- [ ] Create `harnesses/agy/README.md` and update root [README.md](file:///home/ubuntu/code/aduverger/madeleine/README.md) with both Pi and `agy` installation instructions.

## Validation

- [ ] **Transcript parser tests:** real sanitized fixture modeled on AGY's `transcript.jsonl` (`USER_INPUT` `<USER_REQUEST>` extraction, `PLANNER_RESPONSE` prose + stringified-arg `edit_file`/`write_file`, `thinking` and `GENERIC` stripped, recursive `<madeleine-context>` stripped, incremental `step_index` cursor).
- [ ] **Hook lifecycle tests (real `madeleine` binary + temp Git repos + temp `PLUGIN_DATA`):**
  - `PostToolUse` on read never emits `overwriteResult`, queues L1s, and `PostInvocation` emits one deduped `injectSteps` `systemMessage`.
  - Reading 3 files from one Episode injects its L1 once; subsequent `PostInvocation` emits `{}`.
  - `MADELEINE_SUMMARIZING=1` short-circuits every hook to `{}`.
  - `Stop` after a commit creates an Episode, tracks `git rebase origin/main` without duplicates, and returns in <50 ms.
  - Missing `madeleine` data dir or Git error fails open with `{}`.
- [ ] **Detached summarizer tests (fake `agy` binary on `PATH`):**
  - Single-instance lock prevents concurrent duplicate workers.
  - Drains multiple pending Episodes oldest-first and exits cleanly.
  - Invalid JSON, timeout, or non-zero exit leaves the Episode `pending` for the next run.
- [ ] **Cross-harness test:** Episode created in Pi is surfaced on `read` in `agy` (and vice versa) against the same SQLite DB.
- [ ] **`make check`, `go test -race ./...`, `git diff --check`.**
- [ ] Manual smoke test: install `harnesses/agy/` via `agy plugin install`, run a real workspace session (edit → commit → read → `madeleine_episode` → `madeleine_transcript` FTS5 query).
