# Plan 13 — session-scoped, commit-anchored Episodes

Status: proposed, first of two PRs. No implementation has begun.
Design authority: [design-next.md](design-next.md) — read it fully first
(§5.1, §5.2, §5.5–5.7 are implemented here).

## Outcome

A Pi session, in any cwd, that makes commits through its Bash tool produces one
Episode per settled agent run. The Episode has a stored Transcript, L1/L2, and
commit rows with changed paths, across any number of repositories. The Capture
lifecycle is gone. Nothing new is injected on reads until Plan 14.

## Read before changing

- `harnesses/pi/lifecycle.ts`, `state.ts`, `recovery.ts`, `summary.ts`,
  `transcript.ts`, `commands.ts`, `index.ts` — current choreography.
- `internal/madeleine/{capture,episode,context,repository,types}.go`,
  `internal/store/migrations/00{1,2,3}_*.sql`, `internal/rpc/methods.go`.
- Pi docs `docs/extensions.md`: `tool_call`, `tool_result`, `agent_settled`,
  `session_start`, parallel tool mode.

## Step 0 — feasibility check (before any schema work)

In a disposable repository with real Pi, confirm:

- [ ] `tool_call` for `bash` fires before execution and `tool_result` after, for
      success, non-zero exit, timeout, and abort.
- [ ] `agent_settled` fires once per user prompt after retries/compaction, and
      also for an aborted run.
- [ ] `git commit`, `git -C other commit`, `cd other && git commit`, and
      `git commit --amend` are each seen as a `HEAD` change in a known worktree.
- [ ] `git pull` / `git checkout other-branch` in a Bash call yield no observed
      commits (committer-time filter).

If any fails, stop and report; do not substitute heuristics.

## Work

Storage and core (Go):

- [ ] Numbered migration to the logical schema in design §5.5, following §5.6.
      SQLite table rebuilds are expected; run with foreign keys handled per
      SQLite's documented rebuild procedure. Preserve every existing ID.
- [ ] Core operations (each one short transaction, idempotent):
      record observed commits with paths; create Episode request (store
      Transcript + assign unassigned commits + boundary); publish summary;
      list pending requests; list unassigned commits for a conversation.
- [ ] Git helpers through existing `gitcmd`: worktree root + repository identity
      for a path, `HEAD`, commits in `old..new` with committer time, changed paths.
- [ ] RPC: add methods for the above, plus repository resolution for a path.
      Remove Capture methods. Bump the protocol version; the adapter and binary
      ship together at one version, so no compatibility shim.
- [ ] `doctor`/`status` report conversations, pending requests, commits
      (unassigned / unlanded / landed), and legacy counts.

Pi adapter:

- [ ] Session enabled regardless of cwd being a Git repository. Known-worktree
      cache fed by cwd and `read`/`edit`/`write` paths.
- [ ] Bash window observer (design §5.1). Fail-open: any error records nothing
      and never affects the tool result.
- [ ] `agent_settled` handler (design §5.2); also run the same check at
      `session_start` for commits left unassigned by a crash.
- [ ] Reuse the Transcript builder, sanitizer, and summary pipeline unchanged in
      behavior: authenticated Pi model, fresh UUIDv7 call IDs,
      `cacheRetention: "none"`, 30 s timeout, strict `{l1,l2}`, 400-character L1,
      hierarchical budgeting.
- [ ] Recovery: retry any pending request from stored Transcript, independent of
      session and cwd; keep oldest-first, one attempt per runtime, cancellation.
- [ ] Delete lifecycle choreography listed in design §5.7. Replace persisted
      extension state with: conversation ID and injection deduplication only.
      Read released state once for restoration.
- [ ] Commands: keep `status`, `doctor`; remove `capture`, `abandon`.
- [ ] Update `design.md` only when this PR's behavior is real; keep `README`s
      accurate about what is and is not injected until Plan 14.

## Validation

- [ ] Migration test on a fixture with the released schema: published,
      pending, open, abandoned Captures, and one external session ID present in
      two repositories. IDs, summaries, Transcripts intact; old Episode still
      returned by `context.for_paths`.
- [ ] Bash window: commit, amend, two commits in one call, commits in two
      repositories in one call, pull/checkout produce none, >50 produce none,
      parallel sibling calls record once, failing command after a commit records it.
- [ ] Two Conversations racing on one commit: exactly one owner.
- [ ] Settle with no commits creates nothing. Settle twice creates one Episode.
- [ ] Summary failure → retried and published from a different cwd/session.
- [ ] Crash before settle → next start of the same session creates the Episode.
- [ ] `/tree` to another branch then commit: evidence contains only that branch.
- [ ] Non-Git cwd with repositories A and B: one Conversation, one Episode,
      commits and paths labeled per repository; identical relative paths do not collide.
- [ ] Real Go/SQLite/Git vertical slice in `test/e2e`, concurrency test updated.
- [ ] `make check`, Pi `npm run check`, `make pack-check`, Go race tests,
      `git diff --check`.

Manual, reported separately: authenticated Pi smoke test of Step 0 scenarios;
Linux/macOS CI.

## Review criteria

The diff should be net-negative in adapter lifecycle code. No renamed Capture
state machine, no hook installer, no path recording from tool results.
