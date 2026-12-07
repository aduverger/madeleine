# Plan 15 — Antigravity CLI (`agy`) Plugin & Detached One-Shot Summarizer

- **Status:** implemented (PR 3 of 3; depends on [Plan 13](plan13.md))
- **Design authority:** [design.md](design.md) (§7, §9)

## Outcome

A native Antigravity plugin under `harnesses/agy/` installable with `agy plugin install`, powered directly by the `madeleine` Go binary (zero Node.js runtime dependency):
- Automatic L1 injection on file reads (`PostToolUse` + `PostInvocation` `injectSteps`).
- Turn-level commit & rebase observation on `Stop`, extracting sanitized slices from AGY's `transcript_full.jsonl` by `step_index`.
- Compaction awareness via `CHECKPOINT` detection in `transcript_full.jsonl` (creates Tier 1 Episodes for uncommitted pre-compaction edits, bumps `compaction_epoch`, and clears per-epoch dedup).
- Non-blocking L1/L2 summarization via a file-locked detached one-shot worker (`madeleine summarize --harness agy`) invoking `agy --model gemini-4-hydrogen-low --effort low --output-format json --json-schema ... --disable-slash-commands -p <prompt>`.
- `madeleine_episode`, `madeleine_transcript`, and `madeleine_search` exposed via `mcp_config.json` (`madeleine mcp`).

## Step 0 — Feasibility Check (Verified with real `agy` CLI)

Verified in a disposable workspace with real `agy`:
- [x] `agy models` reports `gemini-4-hydrogen-low` (`Gemini 4 Hydrogen (Low)`) as the exact CLI identifier for Hydrogen (Low).
- [x] Hook payload contract verified:
  - `PreToolUse` returning `{}` **denies** the tool call, while returning `{"decision": "allow"}` would bypass user permission prompts for `run_command`. Adjusted design to drop `PreToolUse` completely and snapshot worktree `HEAD`s in `SessionStart`, `PreInvocation` (`invocationNum == 0`), and `PostToolUse` (`edit_file`/`write_file`/`run_command`).
  - `PostToolUse` tool names & args in AGY CLI: `read_file` (`args.Path`), `edit_file` (`args.Path`), `write_file` (`args.Path`), `run_command` (`args.CommandLine`), with `error` (`""` on success) and `transcriptPath` pointing to `transcript_full.jsonl`.
- [x] Confirmed `PostInvocation` returning `{"injectSteps": [{"systemMessage": {"systemMessage": "<madeleine-context>..."}}]}` fires immediately after `PostToolUse` (`read_file`), is injected as a `SYSTEM_MESSAGE` step, and is immediately visible to the model on the next invocation.
- [x] Confirmed `/compact` writes `type: "CHECKPOINT"` steps into `transcript.jsonl` / `transcript_full.jsonl`, enabling automatic compaction-epoch bumping and Tier 1 pre-compaction Episode creation in AGY hooks.
- [x] Verified `MADELEINE_SUMMARIZING=1 agy --model gemini-4-hydrogen-low --effort low --output-format json --json-schema <schema> --disable-slash-commands -p <prompt>` (~2.4 s API / ~4 s wall clock). Note: `-p` takes the prompt as its argument so all flags must precede `-p`. Returns `structured_output: {"l1", "l2"}` and `conversation_id`; `agy conversations clean --yes <conversation_id>` cleans up the ephemeral print-mode conversation afterward.

## Work

### AGY Transcript Parser & Hook Driver (`internal/harness/agy`)
- [x] Implement `transcript.jsonl` / `transcript_full.jsonl` parser (`internal/harness/agy/transcript.go`).
- [x] Implement `madeleine hook agy` (`internal/harness/agy/hook.go`, `state.go`, `render.go`).

### Detached One-Shot Summarizer (`internal/harness/agy/summarize.go`)
- [x] Implement `madeleine summarize --harness agy` with non-blocking `flock`, oldest-first pending drain, `MADELEINE_SUMMARIZING=1`, `MADELEINE_SUMMARY_MODEL` override (default `gemini-4-hydrogen-low`), strict `{l1, l2}` validation, and ephemeral conversation cleanup.
- [x] Add `madeleine reconcile-bg --repo <path>` helper spawned detached by hooks on first worktree discovery.

### Native AGY Plugin Bundle (`harnesses/agy/`)
- [x] Create `harnesses/agy/plugin.json` manifest (`name: "madeleine"`).
- [x] Create `harnesses/agy/hooks.json` at the plugin root wiring `SessionStart`, `PreInvocation`, `PostToolUse`, `PostInvocation`, and `Stop` to `madeleine hook agy` (5 s timeout; no `PreToolUse`).
- [x] Create `harnesses/agy/mcp_config.json` registering `madeleine mcp`.
- [x] Create `harnesses/agy/rules/AGENTS.md`.
- [x] Create `harnesses/agy/README.md` and update root [README.md](../README.md) with both Pi and `agy` v0.2 instructions.

## Validation

- [x] **Transcript parser tests** (`internal/harness/agy/transcript_test.go`).
- [x] **Hook lifecycle & cross-harness tests** (`internal/harness/agy/hook_test.go`).
- [x] **Detached summarizer tests** (`internal/harness/agy/summarize_test.go`).
- [x] **CLI command tests** (`internal/cli/cli_test.go`).
- [x] **`make check`, `go test -race ./...`, `npm --prefix harnesses/pi run check`, `git diff --check`.**
- [ ] Manual smoke test: install `harnesses/agy/` via `agy plugin install`, run an interactive workspace session (edit → commit → read → `madeleine_episode` → `madeleine_transcript` FTS5 query).

## Silent-Spec Decision Ledger (Least Confident First)

1. **Best-effort cleanup of ephemeral `agy -p` summarization conversations via `agy conversations clean --yes <id>`.**
   - *Guess:* Running `agy conversations clean --yes <conversation_id>` (5 s timeout, fail-open) immediately after each summary call prevents background summarization from cluttering `agy conversations list`.
   - *Would ask:* Should summarization conversations be cleaned automatically, or kept for debugging summary quality?
2. **Omitting `PreToolUse` entirely in `harnesses/agy/hooks.json` and snapshotting `HEAD`s in `SessionStart` + `PreInvocation` + `PostToolUse`.**
   - *Guess:* Because `PreToolUse` returning `{}` denies the tool and returning `{"decision": "allow"}` would auto-approve arbitrary `run_command` executions, snapshotting `HEAD` on turn start (`PreInvocation` `invocationNum == 0`) and `PostToolUse` (`edit_file`/`write_file`) is strictly safer. The narrow gap is a shell command running a commit inside a *previously unseen* sibling repo not in `cwd`/`workspacePaths` and not edited by the harness in that turn (which would have no harness edits anyway).
   - *Would ask:* Should we also parse `git -C <dir>` targets from `run_command` args if pure-bash cross-repo commits matter?
3. **Treating all `PLANNER_RESPONSE` mutation `tool_calls` in `transcript_full.jsonl` as `status: "success"`.**
   - *Guess:* `GENERIC` steps in AGY's transcript do not carry `tool_call_id` to correlate parallel call failures back to individual `edit_file`/`write_file` calls, so recording mutations from `PLANNER_RESPONSE` (filtered by Git worktree membership) is the simplest deterministic projection.
   - *Would ask:* Should `PostToolUse` record failed mutation step indices in `$PLUGIN_DATA` state so failed edits are marked `status: "failure"`?
4. **Capping `agy -p` summary evidence at 48 KiB (70% head / 30% tail UTF-8 truncation).**
   - *Guess:* Because `agy -p` requires the prompt as a CLI argument rather than stdin, capping rendered evidence at 48 KiB keeps argv well below Linux/macOS `ARG_MAX` while comfortably covering normal commit-bounded Episodes (~3k–12k tokens).
   - *Would ask:* Should oversized Episodes use a different cap or write a temporary prompt file if `agy` adds stdin support?
5. **Filtering fresh commits on `Stop` with `AuthorDate >= TurnStartedAt - 5s || CommitterDate >= TurnStartedAt - 5s`.**
   - *Guess:* Matches `design.md §5.3` and Pi's `harnesses/pi/lifecycle.ts` so both normal commits and in-session `git commit --amend --no-edit` after new harness edits create linked Episodes while pure rebases without new harness edits fall through to `SyncRebases`.
   - *Would ask:* Should pure-bash turns with untracked uncommitted edits during a rebase need extra path intersection before Episode creation?
