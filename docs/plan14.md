# Plan 14 — Pi Adapter v0.2 (Workspace, Commit-Before-Compact & Fast Async Summarization)

- **Status:** implemented (PR 2 of 3; depends on [Plan 13](plan13.md))
- **Design authority:** [design.md](design.md) (§4–§7, §9)

## Outcome

`@aduverger/pi-madeleine` is drastically simpler and works seamlessly across multi-repo workspaces, non-Git workspace roots, long-running compacted sessions, and commit-before-compact workflows:
- Zero `Capture` lifecycle, zero `/tree` fallback choreography, zero blocking LLM calls on `session_shutdown`.
- Fast per-file repo resolution cached in memory; `episode_id`-keyed injection dedup cleared on `session_compact`.
- Turn-level commit observation (`agent_settled` + `user_bash` dirty flush on `before_agent_start`/`session_compact`) with rebase tracking, plus `session_compact` evicted-slice Episodes (`prev_boundary .. parent(firstKeptEntryId)`).
- Fast async in-process summarization (provider-aware fast/mid model with default no/low thinking, `MADELEINE_SUMMARY_MODEL` override, cross-session global drain on startup).
- Updated tools: `madeleine_episode`, `madeleine_transcript` (with FTS5 `query`), and `madeleine_search`.

## Step 0 — Feasibility Check (before coding)

Verified against installed `@earendil-works/pi-coding-agent@0.84.4` and `@earendil-works/pi-ai@0.84.4`:
- [x] `session_compact` fires after manual `/compact` and auto-compaction (`threshold`/`overflow`), and delivers `event.compactionEntry` directly with `firstKeptEntryId`.
- [x] `agent_settled` fires once per prompt after retries/compaction settle; **`user_bash` fires *before* execution** (not after), so `user_bash` marks worktrees dirty and flushes `HEAD` deltas on the next `before_agent_start` / `session_compact` / `agent_settled`.
- [x] `ctx.modelRegistry` exposes `getAvailable()`, `hasConfiguredAuth()`, and `complete()` (which runs without provider-specific thinking options by default).

## Work

### Cleanup & Protocol v2 Client (`harnesses/pi`)
- [x] Delete `Capture` lifecycle choreography (`CaptureLifecycle` open/seal/finalize/abandon, `/tree` source/fallback/destination handling, live `recordMutation` RPCs, `madeleine-state-v1` JSONL persistence, and `/madeleine capture` / `/madeleine abandon` commands).
- [x] Update `rpc.ts` to protocol v2 methods (`repository.resolve`, `conversation.bump_compaction`, `episode.create`, `episode.sync_rebases`, `episode.list_pending`, `episode.publish`, `repository.reconcile`, `context.for_paths`, `episode.get`, `transcript.get`, `path.search`).
- [x] Remove `repository` from `requiredDoctorChecks` in `index.ts` so non-Git workspace roots stay enabled.

### Workspace Cache & Fast Read Path (`harnesses/pi/workspace.ts`, `index.ts`)
- [x] Implement lightweight in-memory workspace tracker:
  - Fast local `.git` upward walk (cached by directory) to skip non-Git files with zero subprocesses.
  - Cache `worktree_root -> { repository_id, last_head }` per session via `repository.resolve`.
  - Track `touchedWorktreesThisTurn` (fed by `edit`/`write`/`bash`/`user_bash` activity) and trigger background `repository.reconcile` the first time each repository is seen in a session.
- [x] Update `enrichRead` (`tool_result` for `read`):
  - Resolve the **read file's** worktree/repository (not `ctx.cwd`).
  - Call `context.for_paths` with `(repository_id, repository_root, paths, conversation_key)` (omitting `head_sha` so Tier 3 does zero Git calls and Tier 2 always uses live `HEAD`).
  - Deduplicate in memory by `episode_id` (not persisted to Pi JSONL); reset dedup set on `session_compact`.
  - Render `<madeleine-context>` showing L1 (or commit subject fallback when `summary_status === "pending"`) and scope badge (`[branch]` / `[session]`) for non-landed Episodes.

### Lifecycle, Commit Observation & Compaction (`harnesses/pi/lifecycle.ts`, `transcript.ts`)
- [x] Extract canonical branch slices directly from session entries:
  - Extract `user`, `assistant`, `branch_summary`, and `mutation` (`edit`/`write`) entries; strip thinking blocks, read outputs, file bodies, and recursive `<madeleine-context>` blocks.
  - Boundary is always the latest previous Episode `boundary_cursor` that is an ancestor of the slice end (else branch start), so `/tree` navigation never mixes branches without needing any `/tree` hooks!
- [x] On `session_start`:
  - Register conversation ID (Pi session UUID), reconcile cwd repo (if any) in the background, and kick off background drain of all globally `pending` Episodes.
- [x] On `agent_settled` and post-`user_bash` (`before_agent_start` / `session_compact`):
  - Check `HEAD` of touched worktrees against turn-start `HEAD`s.
  - If `HEAD` moved: call `episode.create` (if the turn produced new commits + harness edits) or `episode.sync_rebases` (if `HEAD` moved due to `git rebase origin/main` or a commit-only turn after compaction).
  - Kick off async in-process summarization for the newly created Episode without blocking Pi.
- [x] On `session_compact`:
  - Locate the `compaction` entry's `firstKeptEntryId`; walk the evicted prefix `(prev_boundary .. parent(firstKeptEntryId)]`.
  - If the evicted prefix contains unsaved harness edits, call `episode.create` (Tier 1 uncommitted Episode) and kick off async summarization.
  - Call `conversation.bump_compaction` and clear the in-memory `injectedEpisodeIDs` set so post-compaction reads can immediately retrieve pre-compaction Episodes.
- [x] On `session_shutdown`:
  - Abort any in-flight background promises cleanly and return immediately (**zero LLM calls on shutdown**).

### Fast Async Summarizer (`harnesses/pi/summary.ts`)
- [x] Simplify `summary.ts`: remove the 150-line multi-level hierarchical chunking loop (replace with a single bounded head+tail safety cap if an extreme slice ever exceeds the model window).
- [x] Rewrite the summary prompt to emphasize **why** (intent, rationale, invariants, rejected alternatives, tests, caveats) over restating diffs, including commit messages and modified paths as structured context.
- [x] Implement model selection:
  1. `MADELEINE_SUMMARY_MODEL` override if set,
  2. Authenticated fast/mid model for the active provider (`ctx.modelRegistry`),
  3. Fallback to `ctx.model` / first authenticated model.
- [x] Run a single sequential in-process queue draining newly created Episodes + global `pending` Episodes from any prior session/cwd (one attempt per Episode per runtime, fail-open).

### Tools & Commands (`harnesses/pi/*-tool.ts`, `commands.ts`, `render.ts`)
- [x] Update `madeleine_episode { episode_id }` (no `ctx.cwd` repo gate; render repo-labeled paths, commits, L2, and transcript turn count).
- [x] Update `madeleine_transcript { episode_id, query?, offset? }` (drop `transcript_id` and `compact`/`raw` view split; support FTS5 `query` and stable `offset` paging).
- [x] Add `madeleine_search { path, query }` (resolves path's repository and searches eligible Episodes via FTS5).
- [x] Update `/madeleine status` to show global pending/published Episode and unlanded/landed commit counts; remove `/madeleine capture` and `/madeleine abandon`.

## Validation

- [x] **Non-Git multi-repo workspace:** Pi launched in a parent directory containing repos A and B stays enabled; edits/commits in A and B produce one Episode; `read` routes by file repo; `madeleine_episode` works from the non-Git cwd.
- [x] **Commit-before-compact live recall:** Agent edits `a.ts`, commits `C1`, compacts (`session_compact`), then reads `a.ts` → immediately receives `E1` L1 (and `madeleine_transcript` FTS5 query returns pre-compaction turns); reading `a.ts` *before* compaction does not echo `E1`.
- [x] **Compaction without commit (Tier 1 → Tier 2 → Tier 3):** Agent edits `a.ts`, compacts (creates Tier 1 Episode `E1`), reads `a.ts` (sees `E1` in same conversation, hidden from another session), later commits `C1` (retroactively links `E1`), then lands on `origin/HEAD` (visible to all sessions).
- [x] **`git rebase origin/main` in Pi:** Rebase updates `current_sha` with zero bogus Episodes and preserves Tier 2 + Tier 3 landing.
- [x] **Instant exit & cross-session recovery:** Killing/quitting Pi while a summary is in flight exits immediately; starting a *new* Pi session in a *different* cwd drains the pending Episode in the background.
- [x] **Deduplication:** Reading multiple files from the same Episode injects its L1 once; compaction resets dedup so re-reading after compaction re-injects.
- [x] **`/tree` branching:** Navigating to another branch and committing includes only that branch's entries (zero `/tree` hooks needed).
- [x] **E2E & checks:** Updated `test/e2e/pi_mvp.test.ts` running against the real compiled `madeleine` binary, `npm --prefix harnesses/pi run check`, `make pack-check`, `git diff --check`.
- [ ] Manual smoke check with real Pi interactive TUI (live dogfooding of fast summary model quality on Haiku/Luna vs. Sonnet/Terra/Hydrogen — requires user's live API credentials and Pi binary).

## Silent-Spec Decision Ledger (Least Confident First)

1. **`user_bash` pre-execution timing workaround.**
   - *Where guessed:* Step 0 revealed Pi's `user_bash` event fires *before* the `!` shell command runs, not after.
   - *What was chosen:* Mark worktrees dirty in `user_bash` and flush `HEAD` deltas at the start of the next `before_agent_start`, `session_compact`, or `agent_settled` rather than wrapping Pi's `BashOperations`.
   - *What we would have asked:* Is flushing `!git commit` on the next prompt/compaction sufficient, or do you want a custom `BashOperations` wrapper to observe `!git commit` immediately when the shell command returns?
2. **Provider model preference order in `selectSummaryModel`.**
   - *Where guessed:* Exact model IDs for Anthropic/OpenAI/Google vary by provider catalog and your preference between mid vs. fast tier (Sonnet/Terra/Hydrogen vs. Haiku/Luna) is pending dogfooding.
   - *What was chosen:* Ordered substring match preferring mid-fast first (`claude-sonnet-4` → `claude-haiku-4`, `terra` → `gpt-5-mini`/`gpt-4.1-mini`/`gpt-4o-mini` → `luna`, `hydrogen` → `gemini-2.5-flash`/`gemini-2.0-flash`), always overridable via `MADELEINE_SUMMARY_MODEL`.
   - *What we would have asked:* Should Haiku/Luna be preferred over Sonnet/Terra by default for cost/speed, or keep mid-tier first until dogfooded?
3. **Commit filtering by `committerDate` OR `authorDate` (`>= turnStart - 5s`).**
   - *Where guessed:* `git commit --amend` preserves an old `authorDate` while advancing `committerDate`, whereas `git pull` imports old `committerDate`s.
   - *What was chosen:* Accept commits where `committerDate >= turnStart - 5s` OR `authorDate >= turnStart - 5s` when paired with new harness edits; if there are no new harness edits (e.g., `git rebase origin/main`), route strictly to `episode.sync_rebases`.
   - *What we would have asked:* Should an in-session rebase + new edit in the same turn attach all rebased commits or only newly authored ones?
4. **Omitting `head_sha` in `enrichRead`'s `context.for_paths` call.**
   - *Where guessed:* Passing cached `lastHeadSHA` from memory could go stale after an external terminal `git checkout`, while Go `ContextForPaths` already skips `git rev-parse HEAD` entirely on Tier 3 reads with no unlanded candidates.
   - *What was chosen:* Omit `head_sha` so Tier 3 reads remain zero-git-call and Tier 2 reads always evaluate against live `HEAD`.
   - *What we would have asked:* None — strictly safer with zero Tier 3 overhead.
5. **Tolerating optional Markdown ` ```json ` fences in `validateSummary`.**
   - *Where guessed:* Fast models occasionally wrap strict JSON output in triple backticks despite prompt instructions.
   - *What was chosen:* Strip an optional outer ` ```json ... ``` ` fence before `JSON.parse` while keeping strict `{l1, l2}` schema and 400-rune `l1` checks.
   - *What we would have asked:* None — strictly improves fast-model reliability.
