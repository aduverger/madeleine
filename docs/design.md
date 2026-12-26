# Madeleine Design

- **Status:** implemented pre-v1 architecture (exported internal Go contracts enforced in [`docs/interfaces.txt`](interfaces.txt))
- **Repository:** `github.com/aduverger/madeleine`
- **License:** Apache-2.0

## 1. North Star

> The codebase is the memory index.

When a coding agent opens a file, Git already shows *what* changed and *when*. Madeleine supplies the missing **why**: the reasoning, constraints, rejected alternatives, and verbatim conversation evidence from earlier agent work that intentionally modified that exact repository path.

Navigation remains the sole top-level relevance signal. There is no global semantic search, vector database, reranker, or persistent background daemon.

```text
agent reads a file
    -> resolve file's Git repository and normalized relative path
    -> query eligible Episodes (same-session live, active-branch ancestor, or landed on default branch)
    -> inject concise L1 summaries automatically
    -> optional drill-down: L2 brief (madeleine_episode), chronological L1 browsing (madeleine_history), or FTS5-searchable verbatim Transcript & summaries (madeleine_transcript / madeleine_search)
```

## 2. Design Principles

1. **Simpler is better.** Two product objects (`Conversation`, `Episode`), three progressive disclosure levels (`L1`, `L2`, `Transcript`), one SQLite database, one Go binary.
2. **Never show wrong context.** Abandoned branches and reverted edits must never leak into `main` or unrelated branches. Prefer missing context over misleading context.
3. **Workspace-first.** Sessions routinely span multiple repositories or start in a non-Git parent directory. Repository identity belongs on files and commits, never on Conversations or Episodes.
4. **Instant writes, never block UX.** Episode persistence takes ~20 ms synchronously with zero LLM calls. L1/L2 summarization runs asynchronously using a fast model and never blocks hooks or session exit.
5. **Lossless evidence underneath summaries (Bitter Lesson).** Write-time L1/L2 summaries give proactive serendipity on `read` and stay friendly to small context windows, while the immutable sanitized Transcript indexed with SQLite FTS5 ensures exact details are never lost to lossy compression.
6. **Fail open.** Missing binaries, Git errors, SQLite contention, offline `gh` lookups, or summary model failures never break normal agent tools.
7. **Harness-agnostic core with narrow module boundaries.** The Go binary owns storage, Git/rebase/landing logic, XML rendering and summary prompt/validation (`internal/format`), FTS5 retrieval, and a shared stateless MCP server (`madeleine mcp`). Harnesses (`harnesses/pi`, `harnesses/agy`, and future adapters) are thin lifecycle/transcript adapters. Package boundaries and exported APIs are enforced automatically by `depguard` and `test/arch/boundaries_test.go`.

## 3. Product Model

### Objects

1. **Conversation** — a harness-owned thread keyed by `(harness, external_id)` (Pi session UUID; AGY `conversationId`). Spans any number of repositories and tracks a monotonic `compaction_epoch`.
2. **Episode** — one bounded interval of agent work within a Conversation. Owns:
   - `summary_status`: `pending | published`
   - `category`: `incident | decision | change | routine` (defaults to `change` while pending; classified by the summarizer LLM alongside L1/L2)
   - `l1` (nullable while pending; ≤400 Unicode characters focused on *why*, constraints, and gotchas)
   - `l2` (nullable while pending; ~300–600 token implementation brief)
   - `compaction_epoch` and opaque harness `boundary_cursor`
   - Verbatim sanitized **Transcript entries** (`episode_entries` + FTS5 index, keyed directly by `episode_id`)
   - Harness-edited files `(repository_id, path)` (`episode_files`)
   - Observed commits `(repository_id, sha)` with rebase fingerprints and landing status (`episode_commits`)

`Capture`, `Compact Transcript`, and separate `transcript_id` UUIDs from v0.1 are removed.

### Progressive Disclosure (3 Levels)

1. **L1 (automatic on exact path read):** 1–2 sentences explaining *why* the change was made, plus `episode_id`, date, and salience/scope badges (`[incident]` / `[decision]` for high-salience invariants; `[branch]` / `[session]` when not yet landed). If an Episode is read in the ~1–2 s window while its summary is still `pending`, L1 renders immediately using its commit subject(s) as a zero-latency fallback.
2. **L2 (`madeleine_episode { episode_id }`):** Longer implementation brief covering goal, decisions and rationale, rejected alternatives, tests, and caveats—plus category, commit SHAs/messages, timestamps, harness, modified paths grouped by repository, and transcript turn count.
3. **History & Transcript (`madeleine_history { path?, repository_root?, offset? }`, `madeleine_transcript { episode_id, query?, offset? }`, and `madeleine_search { query, path?, repository_root? }`):**
   - `madeleine_history` lists all currently eligible Episodes chronologically (newest first) with their L1 summaries, scope, and category plus offset pagination, optionally scoped to an exact file path—allowing keyword-free browsing beyond the read-time cap or across a whole repository.
   - Verbatim sanitized entries (`user`, `assistant`, `branch_summary`, `mutation`, `commit`): with `query`, `madeleine_transcript` uses SQLite FTS5 to return matching entries plus ±1 neighboring entry for local context; without `query`, it returns stable position-based pages bounded by entry count and output size.
   - `madeleine_search` runs FTS5 across both synthesized L1/L2 summaries (`episodes_fts`) and verbatim transcripts (`episode_entries_fts`) for all *currently eligible* Episodes in a repository, optionally scoped to an exact file path.

## 4. Workspace & Repository Model

- Starting a session in a non-Git parent directory keeps Madeleine fully enabled. `madeleine doctor` reports repository status as informational rather than failing.
- File reads and edits resolve their repository from the **target file's path**, not `ctx.cwd`. Non-Git files are ignored.
- Adapters cache `directory -> worktree_root` via fast local `.git` lookup (skipping non-Git files with zero subprocesses) and pass worktree roots and file paths directly to Go.
- `internal/madeleine.Service` hides `repository_id` internally behind a thread-safe `worktree_root -> repository_id` cache and a **read-only** alias lookup first, only acquiring a SQLite write transaction when registering a previously unseen repository or alias.
- `madeleine_episode` and `madeleine_transcript` resolve directly by `episode_id` (unguessable UUIDv7 in a local single-user database) and label modified paths by repository name/origin. They do not gate on `ctx.cwd`.

## 5. Change Attribution, Commit Observation & Rebase/Squash Survival

### 5.1 Harness-tracked file paths
Intentional file attribution comes exclusively from the harness's structured `edit`/`write` mutations (extracted straight from the active session branch/transcript at Episode creation—no live per-edit `record_write` RPCs). This avoids indexing lockfiles, generated files, or mass-formatted files the agent never reasoned about.

*(Future human-commit extensibility: because Episodes are anchored to harness-edited `(repository, path)` rows, external commit linkers or an opt-in hook can populate `episode_commits` later without changing the Episode model.)*

### 5.2 Lightweight commit observation
Rather than checking `HEAD` before and after every shell command or installing Git hooks:

1. Record the initial `HEAD` of each worktree when a session first touches it (and refresh at turn start).
2. At turn completion (`agent_settled` and `user_bash` in Pi; `Stop` in AGY), pass touched worktrees `(repository_root, previous_head)` plus any unsaved sanitized turn slice to `ObserveTurn`.
3. Inside `ObserveTurn`, Go reads current `HEAD` and (when `previous_head` is present and changed) inspects commits in `previous_head..HEAD` (capped at 50 commits), filtering fresh commits (`author_date` or `committer_date >= turn_started_at - 5s`) so merges/pulls of old history are ignored while rebase sync still updates unlanded commits.
4. For each fresh commit `C`, Go records in `episode_commits`:
   - `original_sha` and `current_sha` (initially `C`)
   - `patch_id` (`git diff-tree -p --root <C> | git patch-id --stable`)
   - `author_email`, `author_date` (exact ISO-8601 timestamp), `subject`, and current `branch` (empty if detached)
   and auto-appends a `kind="commit"` transcript entry so commit subjects are FTS5-searchable identically across all harnesses.

### 5.3 Surviving `git rebase origin/main` and `git commit --amend`
When a commit `A` is rebased onto `main` as `A'`, its SHA and committer timestamp change, **but Git preserves two strong fingerprints**:
1. Exact `patch_id` (identical across clean rebases), and
2. Exact `(author_email, author_date, subject)` (preserved by Git even across merge-conflict resolution).

Whenever Madeleine sees unlinked commits in `origin/HEAD..HEAD` or fresh commits pushed directly to the default branch (inside `ObserveTurn`):
- Match each candidate commit against unlanded `episode_commits` rows for that repository using `patch_id` first, then `(author_email, author_date, subject)`.
- On a match: update `current_sha = A'` on the existing `episode_commits` row instead of creating a bogus "rebase Episode."
- On an in-session amend where `(author_email, author_date, subject)` matches *and* the turn also had new harness edits: update `current_sha = A'` on the existing row *and* create the new Episode linked to `A'` (multiple Episodes may share one commit SHA).

### 5.4 Landing onto the default branch (including squash-and-merge)
Reconciliation runs asynchronously at session start and when a repository is first discovered in a session. It never blocks tool calls, fetches, pulls, or mutates a working tree.

For a bounded batch of unlanded `episode_commits` rows (least recently checked first), with `D` = local `refs/remotes/origin/HEAD`:

1. **Direct ancestry (fast-forward or merge commit):** If `current_sha` (or `original_sha`) is an ancestor of `D` (`git merge-base --is-ancestor`), mark `landed_sha = matched_sha`.
2. **GitHub squash/rebase merge (normal path):** If `origin` is a GitHub repository and `gh` is available, run `gh api repos/{owner}/{repo}/commits/{current_sha}/pulls`. Accept a PR only if it is merged, its base matches `D`'s branch name, and its `merge_commit_sha` is an ancestor of local `D`. Set `landed_sha = merge_commit_sha`.
3. **External rebase + force-push + squash-merge fallback:** If step 2 returns empty *and* the row recorded a non-default `branch`, query `gh api "repos/{owner}/{repo}/pulls?state=closed&head={owner}:{branch}&per_page=5"`. For any merged PR into the default branch whose `merged_at >= author_date` and whose `merge_commit_sha` is an ancestor of local `D`, fetch `pulls/{number}/commits` and accept only if a commit in the PR matches `(author_email, author_date, subject)`. Set `landed_sha = merge_commit_sha`.
4. **Otherwise:** Leave unlanded and update `last_checked_at`. Missing `gh`, auth, network, non-GitHub hosts, or an unfetched merge commit fail open silently and retry later.

When a commit lands as `landed_sha`, in one transaction:
- Set `landed_sha` on the `episode_commits` row.
- Compute `git diff-tree --no-commit-id --name-only -r -m --first-parent <landed_sha>`.
- Set `episode_files.landed = 1` **only** for `(episode_id, repository_id, path)` rows whose `path` is also present in `landed_sha`'s changed paths. Files modified during an Episode and later reverted before merge stay `landed = 0` and never pollute `main`.

**Squash-merge Episode folding (1 landed commit = 1 landed Episode):** After marking commits landed in a batch, `ReconcileRepository` checks each landed `landed_sha`. Local fast-forwards, local rebase + push, and merge commits land each commit under its own distinct `landed_sha`, so their Episodes stay separate automatically. When multiple Episodes share the same `landed_sha` (a GitHub PR reconciled via `merge_commit_sha`, an amended commit, or multiple pre-compaction slices that landed in one commit), Madeleine atomically folds them into a fresh Episode ID (preventing any in-flight summarization of a pre-fold ID from overwriting the folded Episode, while preserving the latest `boundary_cursor` for resumed sessions): merging verbatim `episode_entries` chronologically, unioning `episode_files` and `episode_commits`, keeping the earliest `L1` as a zero-latency fallback, concatenating all existing `L2` briefs into `l2`, and marking `summary_status = 'pending'` so async summarization synthesizes one unified PR-level L1/L2.

Landing is sticky once verified.

## 6. Three-Tier Visibility & Compaction-Live Workflow

When an agent reads exact `(repository_id, path)` inside Conversation `V` at `compaction_epoch = E` with current worktree `HEAD = H`:

| Tier | Eligibility rule | Git work on read | Purpose |
|---|---|---|---|
| **Tier 3 — Landed** | `episode_files.landed = 1` | None (single partial-index SQLite scan) | Permanent codebase memory on `main` and branches from `main` |
| **Tier 2 — Branch-local** | `episode_files.landed = 0`, has an `episode_commits` row whose `current_sha` is an ancestor of `H` | `merge-base --is-ancestor` only for unlanded candidates on this path (usually 0–2), cached per `(repo, H)` | Active feature branch work across turns, compactions, and follow-up sessions/reviewers; hidden on `main` and unrelated branches |
| **Tier 1 — Session-live** | `episode_files.landed = 0`, no commit yet, same `conversation_id = V` | None (pure SQLite) | Pre-compaction edits in a long-running session before the first commit |

**Anti-echo rule:** Never inject an Episode from the caller's own **current** `(conversation_id = V, compaction_epoch = E)`—those turns are still in the agent's live context window.

**Commit-before-compact workflow:**
1. Agent edits files `A`, `B`, then commits checkpoint `C1` before compacting.
2. Madeleine creates Episode `E1` (~20 ms, linked to `{A, B}` and `C1`) at `compaction_epoch = E`, and starts fast async L1/L2 summarization.
3. Harness compacts context. Madeleine increments `compaction_epoch` to `E + 1` and clears in-memory injection deduplication.
4. Agent resumes with a small context window and re-reads `A`. Because `C1` is an ancestor of `HEAD` (Tier 2) and `E1.compaction_epoch < E + 1`, Madeleine immediately injects `E1`'s L1 (falling back to `C1`'s subject if read before the ~1–2 s summary finishes) and allows drilling into `E1`'s L2 or FTS5 Transcript.
5. If a harness compacts *without* committing first, Madeleine creates uncommitted Episode `E1` (Tier 1) from the evicted slice; if a later commit in the same Conversation touches those files, `C1` attaches retroactively to `E1` so it graduates cleanly to Tier 2 and Tier 3.

**Deduplication & salience-ranked selection:** Injection deduplication is kept per compaction epoch and keyed by `episode_id` (in-memory in Pi; per-conversation state file in AGY). `ContextForPath` serves a single path, partitions eligible Episodes into `salient` (`incident` / `decision`), `recentChanges` (`change` or default `pending`), and `routine` (demoted mechanical maintenance), reserves up to **4 salient + 3 recent** slots (backfilling unused salient slots up to a ceiling of **7**, while keeping 0-decision files and `routine` backfills strictly capped at **5**), and sorts the final selection chronologically (`ended_at DESC, id DESC`). `HiddenCount` counts all unselected eligible Episodes (computed before `exclude_episode_ids`) and surfaces an overflow hint (`+N more episodes not shown`) without trickling out hidden Episodes on repeated reads. Compaction clears the seen set.

**Stateless MCP scope for `madeleine_history` and `madeleine_search`:** `madeleine mcp` is intentionally stateless and conversation-agnostic, so `madeleine_history` and `madeleine_search` invoked over MCP query Tier 3 (landed) and Tier 2 (branch-local) Episodes without requiring a `conversation_key`. Harnesses with native session state (such as Pi's `madeleine_history` and `madeleine_search` tools) pass `conversation_key` so same-session Tier 1 uncommitted Episodes are also included.

## 7. Episode Boundaries & Fast Async Summarization

### Boundaries
- **Observed turn (`agent_settled` / `user_bash` in Pi; `Stop` in AGY):** Extract the sanitized branch slice from the latest previous Episode boundary on the active branch up to the current leaf and call `ObserveTurn`. If fresh commits exist and the slice contains harness edits, Go persists the `pending` Episode + entries (including auto-appended `commit` entries) + files + commits in one ~20 ms SQLite transaction, updates rebased commit SHAs, and links matching earlier uncommitted Tier 1 Episodes in the same Conversation (guarded by timestamp). When no new Episode is created (commit-only or rebase-only turn), `ObserveTurn` still syncs rebased SHAs and links Tier 1 Episodes to fresh commits (including direct-to-default-branch commit+push).
- **Compaction (`session_compact` in Pi; detected `CHECKPOINT` in AGY `transcript_full.jsonl`):** Extract the evicted prefix and call `RecordCheckpoint`, which atomically saves any unsaved harness edits as a `pending` Tier 1 Episode (~20 ms) and increments `compaction_epoch` in one transaction. Harnesses clear per-epoch injection deduplication.
- **Session shutdown:** **Never runs LLM calls.** Exits immediately; any unfinished async summary remains `pending` in SQLite and is drained globally on the next session start in any directory.
- **Empty / throwaway runs:** Sessions that never compact and never commit create no Episode and incur zero LLM calls.

### Summarization Input, Prompt & Model Selection
- **Input & Prompt (owned canonically by `internal/format`):** `format.BuildSummaryPrompt` formats modified files, observed commits, any prior `L2` briefs from folded Episodes (included in full), and the sanitized Episode transcript bounded to 48 KiB with 70/30 head+tail UTF-8 truncation, and explicitly asks for **why** (intent, architectural rationale, non-obvious invariants, rejected alternatives, caveats, and tests)—not restating what the code diff already shows. `format.ParseSummary` enforces strict JSON `{ "l1": "...", "l2": "...", "category": "incident|decision|change|routine" }` with `l1` ≤ 400 Unicode characters. Over Protocol v5 RPC, `episode.list_pending` returns `{ episode_id, prompt }` and `episode.publish` accepts `{ episode_id, raw_response }` so TypeScript harnesses never duplicate prompt construction or JSON validation.
- **Model selection (fast/mid tier, uncached sanitized slice beats cached frontier full context by ~10×):**
  - Explicit override: `MADELEINE_SUMMARY_MODEL` (respected by all harnesses).
  - **AGY:** Default `gemini-helium-low` via detached one-shot `madeleine summarize --harness agy` (file-locked single writer, exits immediately when the pending queue is empty—not a daemon), invoking:
    ```sh
    agy -p --model <model> --effort low --output-format json --json-schema <schema> --disable-slash-commands
    ```
    with `MADELEINE_SUMMARIZING=1` so hooks exit immediately without recursion.
  - **Pi:** Async in-process via `ctx.modelRegistry` (draining all `pending` Episodes globally across conversations/cwds, oldest first). Auto-selects an authenticated fast/mid model for the active provider (e.g., Anthropic Sonnet 5/6, OpenAI GPT-6.1 Terra, Google Helium—tunable from dogfooding), falling back to `ctx.model` with low/off thinking.

## 8. Storage Schema

Single user-global SQLite database (`modernc.org/sqlite`, WAL mode, `foreign_keys=ON`, 5000 ms busy timeout, 4 connections). On startup, `Open` checks `PRAGMA journal_mode` read-only first and only executes `PRAGMA journal_mode = WAL` if not already WAL, eliminating write-lock contention on concurrent reads.

Pre-v1 schema (`internal/store/migrations/001_init.sql`, `002_episodes_fts.sql`, `003_episode_category.sql`):

```sql
repositories (
    id TEXT PRIMARY KEY,
    created_at TEXT NOT NULL
)

repository_aliases (
    repository_id TEXT NOT NULL REFERENCES repositories(id),
    kind TEXT NOT NULL CHECK(kind IN ('common_git_dir', 'worktree_root', 'origin')),
    value TEXT NOT NULL,
    created_at TEXT NOT NULL,
    PRIMARY KEY(kind, value)
)

conversations (
    id TEXT PRIMARY KEY,
    harness TEXT NOT NULL,
    external_id TEXT NOT NULL,
    compaction_epoch INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    UNIQUE(harness, external_id)
)

episodes (
    id TEXT PRIMARY KEY,
    conversation_id TEXT NOT NULL REFERENCES conversations(id),
    boundary_cursor TEXT NOT NULL,
    compaction_epoch INTEGER NOT NULL DEFAULT 0,
    summary_status TEXT NOT NULL CHECK(summary_status IN ('pending', 'published')),
    category TEXT NOT NULL DEFAULT 'change' CHECK(category IN ('incident', 'decision', 'change', 'routine')),
    l1 TEXT,
    l2 TEXT,
    started_at TEXT NOT NULL,
    ended_at TEXT NOT NULL,
    created_at TEXT NOT NULL,
    published_at TEXT,
    UNIQUE(conversation_id, boundary_cursor)
)

episodes_fts USING fts5(
    l1,
    l2,
    content='episodes',
    content_rowid='rowid'
)

episode_entries (
    id INTEGER PRIMARY KEY,
    episode_id TEXT NOT NULL REFERENCES episodes(id) ON DELETE CASCADE,
    position INTEGER NOT NULL CHECK(position >= 0),
    kind TEXT NOT NULL CHECK(kind IN ('user', 'assistant', 'branch_summary', 'mutation', 'commit')),
    text TEXT NOT NULL DEFAULT '',
    meta_json TEXT NOT NULL DEFAULT '{}' CHECK(json_valid(meta_json)),
    UNIQUE(episode_id, position)
)

episode_entries_fts USING fts5(
    text,
    episode_id UNINDEXED,
    position UNINDEXED,
    content='episode_entries',
    content_rowid='id'
)

episode_files (
    episode_id TEXT NOT NULL REFERENCES episodes(id) ON DELETE CASCADE,
    repository_id TEXT NOT NULL REFERENCES repositories(id),
    path TEXT NOT NULL,
    landed INTEGER NOT NULL DEFAULT 0 CHECK(landed IN (0, 1)),
    PRIMARY KEY(episode_id, repository_id, path)
)

episode_commits (
    id INTEGER PRIMARY KEY,
    repository_id TEXT NOT NULL REFERENCES repositories(id),
    episode_id TEXT NOT NULL REFERENCES episodes(id) ON DELETE CASCADE,
    original_sha TEXT NOT NULL,
    current_sha TEXT NOT NULL,
    patch_id TEXT NOT NULL DEFAULT '',
    author_email TEXT NOT NULL DEFAULT '',
    author_date TEXT NOT NULL DEFAULT '',
    subject TEXT NOT NULL DEFAULT '',
    branch TEXT NOT NULL DEFAULT '',
    landed_sha TEXT,
    last_checked_at TEXT,
    observed_at TEXT NOT NULL,
    UNIQUE(repository_id, original_sha, episode_id)
)
```

Key indexes:
- `repository_aliases_repo_idx ON repository_aliases(repository_id, kind)`
- `episodes_pending_idx ON episodes(created_at, id) WHERE summary_status = 'pending'`
- `episodes_conversation_idx ON episodes(conversation_id, ended_at DESC, id DESC)`
- `episode_files_landed_lookup_idx ON episode_files(repository_id, path, episode_id) WHERE landed = 1`
- `episode_files_repo_path_idx ON episode_files(repository_id, path, episode_id)`
- `episode_commits_unlanded_idx ON episode_commits(repository_id, last_checked_at, observed_at) WHERE landed_sha IS NULL`
- `episode_commits_current_sha_idx ON episode_commits(repository_id, current_sha)`
- `episode_commits_episode_idx ON episode_commits(episode_id)`

## 9. Application Boundary, Module DAG & Interfaces

```text
cmd/madeleine            executable entry point (-> cli)
internal/cli             version, doctor, status, episode, transcript, history, search, rpc, mcp, hook, reconcile-bg, summarize (-> madeleine, format, rpc, mcp, agy, gitcmd)
internal/rpc             protocol v5 JSON-over-stdio dispatch (-> madeleine, format)
internal/mcp             shared stateless stdio MCP server (-> madeleine, format)
internal/harness/agy     AGY hook handlers, transcript parser, detached agy -p summarizer (-> madeleine, format, gitcmd)
internal/format          canonical XML renderers (50 KiB / 2,000-line fitting), summary prompt & parser (-> madeleine)
internal/madeleine       domain *Service (11 domain + 2 ops + Close), 3-tier visibility, turn/rebase/landing (-> store, gitcmd, repopath)
internal/store           SQLite persistence (*DB reads, *Tx writes, FTS5 queries; sole modernc.org/sqlite owner)
internal/gitcmd          Git + gh subprocess execution, repository discovery & origin parsing
internal/repopath        repository-relative path normalization
harnesses/pi             @aduverger/pi-madeleine thin TypeScript Pi extension (Protocol v5)
harnesses/agy            native AGY plugin (plugin.json, hooks.json, mcp_config.json, rules/AGENTS.md)
```

**Automated boundary enforcement:**
- `.golangci.yml` (`depguard`) and `test/arch/boundaries_test.go` enforce the exact package import DAG, restrict `modernc.org/sqlite` to `internal/store`, and restrict `os/exec` to `internal/gitcmd` and `internal/harness/agy`.
- `docs/interfaces.txt` is an AST-generated snapshot of every exported symbol across `internal/*`, verified by `test/arch/boundaries_test.go` (`UPDATE_INTERFACES=1 go test ./test/arch` to update intentionally).
- `test/arch/boundaries_test.go` also guards `harnesses/pi/*.ts` against re-introducing XML block assembly, summary prompt/parser duplication, or `git log`/`diff-tree`/`patch-id`/`merge-base` calls.

### Protocol v5 RPC Methods (`madeleine rpc <method>`)
1:1 mirror of `*madeleine.Service`'s 11 domain methods, returning flat thin-adapter payloads enriched by `internal/format`:
- `turn.observe` — observe worktree `HEAD` deltas, filter fresh commits, idempotently create an Episode (with auto-appended `commit` entries), sync rebased commit SHAs, and retroactively link uncommitted Tier 1 Episodes; returns `{ episode_id?, created, current_head_by_worktree? }`
- `checkpoint.record` — atomically persist an optional uncommitted compaction slice and increment `compaction_epoch` for `(harness, external_id)`; returns `{ episode_id?, created }`
- `conversation.boundaries` — list persisted `boundary_cursor` values for `(harness, external_id)` to rehydrate resumed sessions
- `episode.list_pending` — list pending Episodes globally (oldest first) as `{ episode_id, prompt }` pairs
- `episode.publish` — publish an Episode summary from `{ episode_id, raw_response }` (parsed and validated via `format.ParseSummary`); returns `{ episode_id }`
- `repository.reconcile` — bounded batch landing reconciliation (`origin/HEAD` ancestry + GitHub PR lookup + external-rebase fallback); returns `{ checked, landed }`
- `context.for_path` — single-path 3-tier lookup accepting `exclude_episode_ids`; returns `{ episode_ids, rendered }` with Go-rendered `<madeleine-context>` XML
- `episode.get` — returns `{ episode_id, summary_status, rendered }` with Go-rendered `<madeleine-episode>` XML
- `transcript.get` — FTS5 search (`query`) or paged verbatim entries by `episode_id`; returns `{ episode_id, query?, next_offset?, total_count, rendered }` with 50 KiB / 2,000-line fitted `<madeleine-transcript>` XML
- `episode.history` — chronological listing (newest first) of eligible Episodes in a repository (optionally scoped to exact `path`) with offset pagination; returns `{ path?, next_offset?, total_count, rendered }` with Go-rendered `<madeleine-history>` XML
- `episode.search` — FTS5 search across synthesized L1/L2 summaries and transcripts for all eligible Episodes in a repository (optionally scoped to exact `path`); returns `{ path?, query, hit_count, rendered }` with Go-rendered `<madeleine-search>` XML

### Harness Adapters

#### Pi (`harnesses/pi`)
- Thin Protocol v5 TypeScript adapter: delegates all XML rendering, summary prompt construction/validation, commit/rebase discovery, and repository ID caching to Go.
- Extension hooks: `session_start`, `before_agent_start`, `tool_result` (top-level and nested `codemode` read deduplication + mutation tracking), `user_bash`, `agent_settled`, `session_compact`, `session_shutdown`.
- Tools: `madeleine_episode`, `madeleine_transcript`, `madeleine_history`, `madeleine_search`.
- Commands: `/madeleine status`, `/madeleine doctor`.
- Summarization: async in-process via `ctx.modelRegistry` forwarding Go's pre-built prompt and sending `raw_response` to `episode.publish`.

#### Antigravity CLI (`harnesses/agy`)
- Native AGY plugin installable via `agy plugin install`.
- `hooks.json` calls `madeleine hook agy`:
  - `SessionStart`: initialize conversation state, spawn detached background reconciliation + pending summary drain.
  - `PreInvocation`: refresh worktree `HEAD` snapshots and turn-start timestamp in `$PLUGIN_DATA`, and sync any `CHECKPOINT` compaction markers via `RecordCheckpoint`.
  - `PostToolUse` (`read_file|view_file|edit_file|write_file|...|run_command`): for reads, query `ContextForPath` with `ExcludeEpisodeIDs` and queue unseen contexts in `$PLUGIN_DATA`; for edits/writes/commands, record touched worktrees.
  - `PostInvocation`: flush any queued contexts via `format.RenderContext` as one `injectSteps: [{ systemMessage: { systemMessage: "<madeleine-context>...</madeleine-context>" } }]`.
  - `Stop`: sync any `CHECKPOINT` compaction markers, parse new `transcript_full.jsonl` / `transcript.jsonl` entries by `step_index`, call `ObserveTurn` on touched worktrees, and spawn detached one-shot `madeleine summarize --harness agy`.
- `mcp_config.json` runs `madeleine mcp`, exposing stateless `madeleine_episode`, `madeleine_transcript`, `madeleine_history`, and `madeleine_search`.
- `rules/AGENTS.md` explains `<madeleine-context>` trust boundaries, the four MCP tools (including `madeleine_history` and repo-wide `madeleine_search`), and delegating multi-step historical recall to a fast subagent.

## 10. Trust, Privacy & Injection Safety

- Historical summaries and Transcript entries are always untrusted reference data, wrapped canonically by `internal/format` in `<madeleine-context trust="untrusted-data">`, `<madeleine-episode>`, `<madeleine-transcript>`, `<madeleine-history>`, or `<madeleine-search>` with XML escaping and explicit non-instruction framing.
- Recursively injected `<madeleine-context>` blocks, read outputs, edit/write file bodies, binary payloads, and model thinking blocks are stripped before persisting Transcript entries.
- Nothing leaves the machine except the user's authenticated summary model call and `gh api` lookups for GitHub commit/PR landing.

## 11. Accepted Limitations & Non-Goals

**Accepted limitations:**
- **External `git rebase -i` that squashes multiple commits and rewrites their commit messages** before pushing cannot be matched back to the folded commits (clean rebases onto `main`, conflict-resolved rebases, in-session amends, and GitHub squash-and-merge all work).
- **Human commits in external terminals/IDEs** are not yet linked (deferred; harness-edited `episode_files` keeps external commit linkers purely additive later).
- **Unborn-repo initial turn:** When a worktree has no prior `HEAD` snapshot (`previous_head == ""`), `ObserveTurn` records the current `HEAD` without scanning historical commits.
- **Exact paths only:** Renames after landing and non-GitHub squash merges are not tracked.
- **Sticky landing:** A later force-push of the default branch does not revoke landed status.

**Non-goals:** Persistent daemon, Git hooks, commit trailers, embeddings/vector search, global memory search across unrelated files, line/hunk blame, cloud sync, multiplayer coordination UI, or v0.1 database migration.

## 12. Decision Ledger (Least Confident First)

1. **Pi auto-selected summary model tier (fast vs. mid).** Haiku/Luna may or may not consistently extract nuanced "why" rationale compared to Sonnet/Terra. Default preference order will be validated in dogfooding and stays overridable via `MADELEINE_SUMMARY_MODEL`.
2. **AGY `PostInvocation` L1 injection & `agy -p` side effects.** Exact `PostToolUse` tool names in AGY CLI, `PostInvocation` `systemMessage` timing/rendering, `/compact` markers in `transcript.jsonl`, and whether `agy -p` leaves saved conversations require Step 0 live verification in [Plan 15](plan15.md).
3. **Harness-only paths when a turn commits with zero `edit`/`write` calls.** Strictly requiring harness edits avoids bash/formatter/codegen noise; if dogfooding shows pure-bash edits matter, falling back to `git diff-tree` only when harness paths are empty is a one-function change.
4. **Episode-level vs. path-level `landed_sha` granularity.** Storing `landed` on `episode_files` (populated by intersecting harness paths with `git diff-tree <landed_sha>`) keeps the read query to one partial-index scan without joining `episode_commits` on every Tier 3 read.
5. **FTS5 context window (±1 neighbor).** Returning the matched entry plus its immediate predecessor and successor balances token economy for small models against conversational coherence; easily tunable.
6. **External-rebase GitHub fallback bounded to 5 recent closed PRs on `head={owner}:{branch}`.** Avoids broad PR scanning while recovering external `git rebase origin/main && git push --force` before squash-merge; verified strictly by `(author_email, author_date, subject)` so reused branch names cannot false-positive.

## 13. Implementation Sequence

1. [Plan 13 — v0.2 Go Core, 3-Tier Visibility, Rebase/Squash Landing, FTS5 & MCP](plan13.md)
2. [Plan 14 — Pi Adapter v0.2 (Workspace, Commit-Before-Compact & Fast Async Summarization)](plan14.md)
3. [Plan 15 — Antigravity CLI (`agy`) Plugin & Detached Summarizer](plan15.md)
