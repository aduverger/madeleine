# Plan 14 — Pi Adapter v0.2 (Workspace, Commit-Before-Compact & Fast Async Summarization)

- **Status:** proposed (PR 2 of 3; depends on [Plan 13](plan13.md))
- **Design authority:** [design.md](design.md) (§4–§7, §9)

## Outcome

`@aduverger/pi-madeleine` is drastically simpler and works seamlessly across multi-repo workspaces, non-Git workspace roots, long-running compacted sessions, and commit-before-compact workflows:
- Zero `Capture` lifecycle, zero `/tree` fallback choreography, zero blocking LLM calls on `session_shutdown`.
- Fast per-file repo resolution cached in memory; `episode_id`-keyed injection dedup cleared on `session_compact`.
- Turn-level commit observation (`agent_settled` + `user_bash`) with rebase tracking, plus `session_compact` evicted-slice Episodes (`prev_boundary .. parent(firstKeptEntryId)`).
- Fast async in-process summarization (provider-aware fast/mid model with low/no thinking, `MADELEINE_SUMMARY_MODEL` override, cross-session global drain on startup).
- Updated tools: `madeleine_episode`, `madeleine_transcript` (with FTS5 `query`), and `madeleine_search`.

## Step 0 — Feasibility Check (before coding)

In a disposable workspace with real Pi, confirm:
- [ ] `session_compact` fires after `/compact` and auto-compaction, and the active branch contains the `compaction` entry with `firstKeptEntryId`.
- [ ] `agent_settled` fires once per prompt after retries/compaction (including aborted runs), and `user_bash` fires for `!git commit`.
- [ ] `ctx.modelRegistry` exposes available authenticated models for the active provider so Madeleine can pick a fast/mid summary model (and pass low/off thinking without provider errors).

If any event contract differs from expectations, adjust the adapter wiring before implementing.

## Work

### Cleanup & Protocol v2 Client (`harnesses/pi`)
- [ ] Delete `Capture` lifecycle choreography (`CaptureLifecycle` open/seal/finalize/abandon, `/tree` source/fallback/destination handling, live `recordMutation` RPCs, `madeleine-state-v1` JSONL persistence, and `/madeleine capture` / `/madeleine abandon` commands).
- [ ] Update `rpc.ts` to protocol v2 methods (`repository.resolve`, `conversation.bump_compaction`, `episode.create`, `episode.sync_rebases`, `episode.list_pending`, `episode.publish`, `repository.reconcile`, `context.for_paths`, `episode.get`, `transcript.get`, `path.search`).
- [ ] Remove `repository` from `requiredDoctorChecks` in `index.ts` so non-Git workspace roots stay enabled.

### Workspace Cache & Fast Read Path (`harnesses/pi/workspace.ts`, `index.ts`)
- [ ] Implement lightweight in-memory workspace tracker:
  - Fast local `.git` upward walk (cached by directory) to skip non-Git files with zero subprocesses.
  - Cache `worktree_root -> { repository_id, last_head }` per session via `repository.resolve`.
  - Track `touchedWorktreesThisTurn` (fed by `read`/`edit`/`write`/`bash` activity) and trigger background `repository.reconcile` the first time each repository is seen in a session.
- [ ] Update `enrichRead` (`tool_result` for `read`):
  - Resolve the **read file's** worktree/repository (not `ctx.cwd`).
  - Call `context.for_paths` with `(repository_id, path, conversation_key, compaction_epoch, current_head)`.
  - Deduplicate in memory by `episode_id` (not persisted to Pi JSONL); reset dedup set on `session_compact`.
  - Render `<madeleine-context>` showing L1 (or commit subject fallback when `summary_status === "pending"`) and scope badge (`[branch]` / `[session]`) for non-landed Episodes.

### Lifecycle, Commit Observation & Compaction (`harnesses/pi/lifecycle.ts`, `transcript.ts`)
- [ ] Extract canonical branch slices directly from `ctx.sessionManager.getBranch()`:
  - Extract `user`, `assistant`, `branch_summary`, and `mutation` (`edit`/`write` with normalized `(repo, path)`) entries; strip thinking blocks, read outputs, file bodies, and recursive `<madeleine-context>` blocks.
  - Boundary is always the latest previous Episode `boundary_cursor` that is an ancestor of the slice end (else branch start), so `/tree` navigation never mixes branches without needing any `/tree` hooks!
- [ ] On `session_start`:
  - Register conversation ID (Pi session UUID), restore `compaction_epoch` from SQLite if resuming, reconcile cwd repo (if any) in the background, and kick off background drain of all globally `pending` Episodes.
- [ ] On `agent_settled` and `user_bash`:
  - Check `HEAD` of touched worktrees against turn-start `HEAD`s.
  - If `HEAD` moved: call `episode.create` (if the turn produced new commits + harness edits, or retroactive Tier 1 links) or `episode.sync_rebases` (if `HEAD` only moved due to `git rebase origin/main`).
  - Kick off async in-process summarization for the newly created Episode without blocking Pi.
- [ ] On `session_compact`:
  - Locate the new `compaction` entry's `firstKeptEntryId`; walk the evicted prefix `(prev_boundary .. parent(firstKeptEntryId)]`.
  - If the evicted prefix contains unsaved harness edits, call `episode.create` (Tier 1 uncommitted Episode) and kick off async summarization.
  - Call `conversation.bump_compaction` and clear the in-memory `injectedEpisodeIDs` set so post-compaction reads can immediately retrieve pre-compaction Episodes.
- [ ] On `session_shutdown`:
  - Abort any in-flight background promises cleanly and return immediately (**zero LLM calls on shutdown**).

### Fast Async Summarizer (`harnesses/pi/summary.ts`)
- [ ] Simplify `summary.ts`: remove the 150-line multi-level hierarchical chunking loop (replace with a single bounded safety cap if an extreme slice ever exceeds the model window).
- [ ] Rewrite the summary prompt to emphasize **why** (intent, rationale, invariants, rejected alternatives, tests, caveats) over restating diffs, including commit messages and modified paths as structured context.
- [ ] Implement model selection:
  1. `MADELEINE_SUMMARY_MODEL` override if set,
  2. Authenticated fast/mid model for the active provider (`ctx.modelRegistry` — e.g. Anthropic Sonnet/Haiku, OpenAI Terra/Luna, Google Hydrogen/Flash),
  3. Fallback to `ctx.model` with low/off thinking.
- [ ] Run a single sequential in-process queue draining newly created Episodes + global `pending` Episodes from any prior session/cwd (one attempt per Episode per runtime, fail-open).

### Tools & Commands (`harnesses/pi/*-tool.ts`, `commands.ts`, `render.ts`)
- [ ] Update `madeleine_episode { episode_id }` (no `ctx.cwd` repo gate; render repo-labeled paths, commits, L2, and transcript turn count).
- [ ] Update `madeleine_transcript { episode_id, query?, offset? }` (drop `transcript_id` and `compact`/`raw` view split; support FTS5 `query` and stable `offset` paging).
- [ ] Add `madeleine_search { path, query }` (resolves path's repository and searches eligible Episodes via FTS5).
- [ ] Update `/madeleine status` to show global pending/published Episode and unlanded/landed commit counts; remove `/madeleine capture` and `/madeleine abandon`.

## Validation

- [ ] **Non-Git multi-repo workspace:** Pi launched in a parent directory containing repos A and B stays enabled; edits/commits in A and B produce one Episode; `read` routes by file repo; `madeleine_episode` works from the non-Git cwd.
- [ ] **Commit-before-compact live recall:** Agent edits `a.ts`, commits `C1`, compacts (`session_compact`), then reads `a.ts` → immediately receives `E1` L1 (and `madeleine_transcript` FTS5 query returns pre-compaction turns); reading `a.ts` *before* compaction does not echo `E1`.
- [ ] **Compaction without commit (Tier 1 → Tier 2 → Tier 3):** Agent edits `a.ts`, compacts (creates Tier 1 Episode `E1`), reads `a.ts` (sees `E1` in same conversation, hidden from another session), later commits `C1` (retroactively links `E1`), then lands on `origin/HEAD` (visible to all sessions).
- [ ] **`git rebase origin/main` in Pi:** Rebase updates `current_sha` with zero bogus Episodes and preserves Tier 2 + Tier 3 landing.
- [ ] **Instant exit & cross-session recovery:** Killing/quitting Pi while a summary is in flight exits immediately; starting a *new* Pi session in a *different* cwd drains the pending Episode in the background.
- [ ] **Deduplication:** Reading 5 files from the same Episode injects its L1 once; compaction resets dedup so re-reading after compaction re-injects.
- [ ] **`/tree` branching:** Navigating to another branch and committing includes only that branch's entries (zero `/tree` hooks needed).
- [ ] **E2E & checks:** Updated `test/e2e/pi_mvp.test.ts` running against the real compiled `madeleine` binary, `npm --prefix harnesses/pi run check`, `make check`, `make pack-check`, `git diff --check`.
- [ ] Manual smoke check with real Pi (Step 0 + commit-before-compact + fast summary model quality check on Haiku/Luna vs. Sonnet/Terra/Hydrogen).
