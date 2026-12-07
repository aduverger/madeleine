# Plan 13 — v0.2 Go Core, 3-Tier Visibility, Rebase/Squash Landing, FTS5 & MCP

- **Status:** implemented (PR 1 of 3)
- **Design authority:** [design.md](design.md) (§3–§9)

## Outcome

A clean v0.2 Go application and SQLite store with:
- Two core objects (`Conversation`, `Episode`) and zero `Capture` tables or RPCs.
- Fast read path (read-only repository alias lookup + read-first WAL verification, no write lock on reads).
- 3-tier exact-path visibility (session-live → branch-local `HEAD` ancestor → landed on `origin/HEAD`) with anti-echo compaction-epoch filtering and pending-summary fallback.
- Rebase-resilient commit tracking (`git patch-id --stable` + `(author_email, author_date, subject)`) and GitHub squash-merge landing (including external-rebase branch fallback and landed-diff path intersection).
- SQLite FTS5 verbatim transcript search (`transcript.get` with `query` and `path.search`).
- Shared stdio MCP server (`madeleine mcp`) exposing `madeleine_episode`, `madeleine_transcript`, and `madeleine_search`.
- Clean schema reset (no v0.1 migration baggage).

## Work

### Storage & Schema (`internal/store`)
- [x] Replace `001_store.sql`–`003_episodes.sql` with a clean `001_init.sql` implementing the v0.2 schema (`repositories`, `repository_aliases`, `conversations`, `episodes`, `episode_entries`, `episode_entries_fts` with FTS5 triggers, `episode_files`, `episode_commits`) and partial indexes from [design.md](design.md) §8.
- [x] Update `Open` in `internal/store/database.go` to check `PRAGMA journal_mode` read-only first and only issue `PRAGMA journal_mode = WAL` when not already WAL.
- [x] Implement read-only `FindRepositoryIDByAlias` (no `BEGIN IMMEDIATE` write lock on cache hit) and `PersistRepository` write path on miss.
- [x] Delete all `Capture` store methods and records (`internal/store/capture.go`, `internal/store/transcript.go`).
- [x] Implement store queries for:
  - `UpsertConversation`, `BumpCompactionEpoch`
  - `CreateEpisode` (atomic insert of `episodes`, `episode_entries`, `episode_files`, `episode_commits`, idempotent on `(conversation_id, boundary_cursor)`)
  - `LinkCommitToEpisodes` / `UpdateCommitCurrentSHA` (for rebase tracking and retroactive Tier 1 linking)
  - `ListPendingEpisodes` (global oldest-first, returning episode metadata + entries + files + commits in one query)
  - `PublishEpisodeSummary` (set `l1`, `l2`, `summary_status = 'published'`, `published_at`)
  - `ListUnlandedCommits` (bounded batch per repo, least recently checked first) and `MarkCommitLanded` (atomic update of `landed_sha` + `episode_files.landed = 1` for intersected paths)
  - `EligibleEpisodesForPaths` (Tier 3 landed partial-index query + Tier 1/2 unlanded candidates)
  - `GetEpisodeDetail` (by `episode_id`, with paths labeled by repository)
  - `SearchEpisodeEntriesFTS` and `PageEpisodeEntries` (with ±1 neighbor expansion for FTS5 matches)
  - `SearchEligiblePathsFTS` (FTS5 restricted to a given set of eligible `episode_id`s)
  - `StatusSummary` (counts of conversations, pending/published episodes, unlanded/landed commits).

### Git & GitHub Helpers (`internal/gitcmd`)
- [x] Add argument-array helpers (no shell interpolation, bounded output, timeouts):
  - `HeadSHA(worktree)`, `CurrentBranch(worktree)`, `OriginDefaultRef(worktree)` (`refs/remotes/origin/HEAD`)
  - `CommitsBetween(worktree, oldSHA, newSHA, limit)` returning `(sha, author_email, author_date, subject)`
  - `PatchID(worktree, sha)` via piped `git diff-tree -p --root <sha>` → `git patch-id --stable`
  - `ChangedPaths(worktree, sha)` via `git diff-tree --root --no-commit-id --name-only -r -m --first-parent -z <sha>`
  - `IsAncestor(worktree, ancestorSHA, descendantRef)` via `git merge-base --is-ancestor`
  - `OriginGitHubRepo(origin)` parsing HTTPS/SSH GitHub URLs into `(owner, repo)` (anything else = non-GitHub).
- [x] Add `gh api` helper (argument-array `exec.CommandContext`, timeout, bounded stdout, fail-open):
  - `FindMergedPRForCommit(owner, repo, sha, defaultBranch)` → `repos/{owner}/{repo}/commits/{sha}/pulls`
  - `FindMergedPRForBranchCommit(owner, repo, branch, defaultBranch, authorEmail, authorDate, subject)` → closed PRs on `head={owner}:{branch}` (max 5) + `pulls/{number}/commits` fingerprint match.

### Application Service (`internal/madeleine`)
- [x] Delete `capture.go` and `transcript.go` legacy logic; implement clean v0.2 `Service` operations matching [design.md](design.md) §9:
  - `ResolveRepository` (read-first lookup, write tx only on miss)
  - `BumpCompactionEpoch`
  - `CreateEpisode` (normalizes multi-repo paths via `repopath`, computes commit fingerprints when commits are passed, runs local rebase matching, retroactively links matching uncommitted Tier 1 Episodes in the same Conversation)
  - `SyncRebases` (checks `origin/HEAD..HEAD` against unlanded `episode_commits`, updates `current_sha` on `patch_id` or `(author_email, author_date, subject)` match)
  - `ListPendingEpisodes`, `PublishEpisodeSummary`
  - `ReconcileRepository` (bounded batch, 3-step landing: direct ancestry → `commits/{sha}/pulls` → branch fallback, path intersection with `ChangedPaths(landed_sha)`)
  - `ContextForPaths` (3-tier visibility: Tier 3 direct SQLite, Tier 2 `IsAncestor` on unlanded candidates cached per call, Tier 1 same-conversation; anti-echo suppression for current `(conversation_id, compaction_epoch)`; newest 5; pending fallback to commit subject)
  - `GetEpisode`, `GetTranscript` (FTS5 query or paged), `SearchPath` (resolves path's repo + eligible Episodes, runs FTS5).

### CLI, RPC v2 & Shared MCP Server (`internal/rpc`, `internal/mcp`, `internal/cli`)
- [x] Bump RPC protocol to version 2 and wire the 11 methods in [design.md](design.md) §9; remove all `capture.*` methods.
- [x] Update `madeleine doctor` so missing Git repo at `--repo` is informational (`workspace mode`), never a failure.
- [x] Add `madeleine status [--json]` showing episode counts (published/pending), commit counts (unlanded/landed), and repository count.
- [x] Implement `madeleine mcp` (`internal/mcp`): minimal stdio JSON-RPC 2.0 MCP server (zero extra dependencies) exposing:
  - `madeleine_episode { episode_id }`
  - `madeleine_transcript { episode_id, query?, offset? }`
  - `madeleine_search { path, query, repository_root? }`
  with consistent untrusted-data XML wrapping and output-size bounds.

## Validation

- [x] **Schema & FTS5:** creating an Episode indexes `episode_entries_fts`; FTS5 query returns matched turns + ±1 neighbor; deleting/cascading cleans up FTS5 cleanly.
- [x] **3-tier visibility & anti-echo:**
  - Same-session uncommitted Episode is hidden in its own `compaction_epoch`, immediately visible after `BumpCompactionEpoch`, and hidden from other Conversations.
  - Branch-local committed Episode is visible when `commit_sha` is an ancestor of `HEAD` (including in a *different* Conversation on the same branch) and hidden on `main` or sibling branches.
  - Landed Episode is visible via pure SQLite (test asserts zero `git` calls on Tier 3 read with no unlanded candidates).
  - Pending Episode read immediately after compaction returns commit-subject fallback; once published, returns `l1`.
- [x] **Rebase & squash-merge survival (real local Git repos + fake `gh` on `PATH`):**
  - `git rebase origin/main` (clean rebase → `patch_id` match) updates `current_sha`, creates no duplicate Episode, preserves Tier 2 visibility, and lands after fake GitHub squash-merge.
  - Conflict-resolved `git rebase origin/main` (`patch_id` differs → `(author_email, author_date, subject)` match) updates `current_sha` and lands.
  - In-session `git commit --amend` with new edits links both old and new Episodes to the amended SHA.
  - External rebase + force-push + GitHub squash-merge (where `SyncRebases` never ran) lands via the `head={owner}:{branch}` + PR commit fingerprint fallback.
  - Reused branch name with a different author/date/subject does **not** false-positive.
  - File modified in an Episode and later reverted before PR merge stays `landed = 0` after squash landing.
  - Missing `gh`, auth failure, timeout, non-GitHub origin, and missing `origin/HEAD` fail open silently.
- [x] **Multi-repo workspace:** one Episode spanning repos A and B stores independent `(repo_id, path)` rows; landing in A exposes no B paths; `episode.get` labels paths by repo without needing a cwd repo.
- [x] **MCP server:** stdio initialize, `tools/list`, and `tools/call` for all three tools with escaping and pagination tests.
- [x] **Concurrency & quality gates:** updated `test/e2e/concurrency_test.go` (concurrent Tier 3 reads + Episode creation + landing reconciliation), `go test -race ./...`, `make check` (Go), `git diff --check`.

## Silent-Spec Decision Ledger (Least Confident First)

1. **Retroactive Tier 1 linking in `SyncRebases` via optional `conversation_key`.**
   - *Where guessed:* Plan 13 specified retroactive Tier 1 linking in `CreateEpisode`, but a post-compaction turn can run `git commit` with zero new harness edits.
   - *What was chosen:* Added optional `conversation_key` on `SyncRebasesRequest` so commit-only turns can also graduate overlapping uncommitted Tier 1 Episodes.
   - *What we would have asked:* Should commit-only turns after compaction graduate Tier 1 Episodes via `SyncRebases`, or should adapters always pass them through `CreateEpisode`?
2. **Auto-quoting FTS5 queries (`BuildFTSQuery`).**
   - *Where guessed:* Plan 13 required FTS5 search without specifying raw vs. sanitized FTS5 syntax.
   - *What was chosen:* Quote whitespace-delimited tokens (preserving `"quoted phrases"` and infix `OR`) so code tokens like `origin/HEAD` or `circuit-breaker` never cause FTS5 syntax errors.
   - *What we would have asked:* Do you want raw FTS5 operators (`NOT`, `NEAR`, prefix `foo*`) exposed instead of auto-quoting?
3. **Concurrent `episode.publish` conflict handling.**
   - *Where guessed:* Plan 13 did not specify behavior when two async workers race to summarize the same pending Episode with different wording.
   - *What was chosen:* Identical `(l1, l2)` is idempotent; different `(l1, l2)` returns `ErrConflict` (harnesses fail open).
   - *What we would have asked:* Should a losing concurrent summarizer receive `ErrConflict` or silently succeed while keeping the first published summary?
4. **Pending Tier 1 L1 fallback string (no commits yet).**
   - *Where guessed:* Plan 13 specified commit-subject fallback for pending Episodes, leaving uncommitted pre-commit compaction Episodes unspecified.
   - *What was chosen:* Return `"(summary pending)"` until `episode.publish` lands.
   - *What we would have asked:* Would you prefer a truncated snippet of the Episode's first user turn instead of `"(summary pending)"`?
5. **MCP output cap (50 KiB / 2,000 lines) and `madeleine_search` optional `repository_root`.**
   - *Where guessed:* Plan 13 required output-size bounds without a specific limit and omitted how relative paths resolve in workspace mode.
   - *What was chosen:* Aligned with Pi's built-in 50 KiB / 2,000-line cap (and lossless whole-entry fitting with adjusted `next_offset` on paged `madeleine_transcript`), plus optional `repository_root` on `madeleine_search` (absolute paths auto-resolve their repo via upward `.git` lookup).
   - *Resolved:* User confirmed mirroring Pi's 50 KiB / 2,000-line truncation.
6. **Read-only migration check on `Open` and `--root` in `ChangedPaths`.**
   - *Where guessed:* Minor implementation details around startup locking and root-commit landing.
   - *What was chosen:* Check `schema_migrations` read-only before starting any migration write transaction, and pass `--root` to `git diff-tree` so root commits intersect modified paths properly.
   - *What we would have asked:* None — purely correctness and contention hygiene.
