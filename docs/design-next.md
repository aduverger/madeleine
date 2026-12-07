# Madeleine — commit-anchored Episodes

Status: proposed redesign; NOT implemented. `design.md` describes the shipped MVP
and stays authoritative for current behavior until Plans 13 and 14 land.
This document is self-contained: an implementer needs this file, the two plans,
and the code.

Supersedes two earlier proposals (per-repository Capture workspaces; a three-PR
design based on tool-event attribution, Git hooks, and origin history scanning).

## 1. Problem

Agents read code without knowing why it is the way it is. The reasoning existed in
the agent conversation that produced the change, and is lost when that session ends.

The shipped MVP recovers it: it records a session as a *Capture*, summarizes it
into an *Episode* (short L1, longer L2, stored Transcript), indexes the files the
session edited, and injects matching L1s when a later agent reads one of those files.

Real use exposed four problems:

1. **Wrong ownership.** Conversations, Captures, and Episodes belong to exactly one
   repository (the session cwd). Real sessions edit and commit in several
   repositories, and can start in a non-Git parent directory, which disables Madeleine.
2. **Fragile lifecycle.** A Capture is open for the whole session and must be
   sealed at shutdown, rolled over manually, and split around `/tree` navigation,
   with recovery for each interrupted step. The real database shows the result:
   of 11 Captures, 1 became an Episode, 6 were abandoned, 3 remained open.
3. **No relation to what shipped.** Context is injected for any file a session
   edited, including work that was reverted, never committed, or never merged.
4. **Attribution gaps.** Only successful `edit`/`write` tool calls are indexed.
   Changes made through Bash, formatters, and generators are invisible.

## 2. Intent

> When an agent reads a file, show it concise explanations from the conversations
> that produced commits which changed that file and have landed on the default branch.

Priorities, in order:

1. **Never show wrong context.** A missing explanation is acceptable; an
   explanation attached to the wrong code, or to work that never landed, is not.
   When a fact cannot be established, record nothing. Never infer from timing
   alone, path overlap, or message similarity.
2. **Simplicity.** No daemon, Git hooks, filesystem watcher, shell parsing,
   history scanning, line-level attribution, or new model-facing tool.
3. **Read path stays trivial.** One indexed SQLite query. No Git history walk,
   network call, or model call when a file is read.
4. **Local-first.** Nothing leaves the machine except the existing summary call
   to the user's authenticated model and GitHub API lookups of commit SHAs.
5. **Preserve released data.** IDs, summaries, and Transcripts survive migration.

## 3. Key insight

Git already knows, exactly, which paths a commit changed and whether a commit is
in a branch. The only fact Madeleine must supply is
**which conversation segment produced which commit**. Everything else is derived:

| Question | Source of truth |
|---|---|
| Which conversation produced this commit? | Madeleine observes commits appearing during the session's own Bash tool calls |
| Which files does an Episode explain? | `git diff-tree` of its commits — not tool events |
| Did the work land? | `git merge-base --is-ancestor`, or GitHub commit → PR → merge commit |
| Why was the change made? | The conversation segment before the commit (L1/L2/Transcript) |

Consequences:

- Tool-event path tracking is no longer the file index. Bash, formatter, and
  generator changes are covered because they are in the commit.
- No Git hook and no session identity in the process environment are needed. The
  harness adapter sees `HEAD` before and after its own tool call.
- Landing is a forward lookup from a small set of known commits, not a scan of
  origin history. No cursors, PR-number parsing, or ref-rewrite revalidation.
- Sessions that never commit produce no Episode and cost no model call.

## 4. Model

```text
Conversation (harness, native session ID)             — no repository
  └── Episode (one settled agent run that produced commits)
        ├── L1, L2, Transcript (stored once, immutable)
        ├── commits: (repository, original SHA) → changed paths
        │                └── landed SHA once landed (same SHA, or squash/rebase SHA)
        └── episode_files: (repository, path)   — written ONLY when a commit lands
```

- A Conversation and an Episode can span repositories. Repository identity lives
  only on commit and file rows. Never create per-repository Episode copies.
- A commit belongs to at most one Episode. An Episode can have many commits.
  Several Episodes can land through the same squash commit.
- The *Capture* concept and its state machine are removed. Legacy rows remain
  readable.

## 5. Design

### 5.1 Observing commits (Pi adapter)

A *known worktree* is the Git worktree containing the session cwd (if any) or any
path passed to a `read`/`edit`/`write` tool in this session. Resolve through the
existing Go repository discovery; cache per session. Never scan directories.

For every agent `bash` tool call:

1. `tool_call`: record start time and `HEAD` of each known worktree.
2. `tool_result` (success **or** error — `git commit && false` still commits):
   read `HEAD` again. For each worktree whose `HEAD` changed, the observed
   commits are those that are
   - reachable from the new `HEAD` and not from the old `HEAD`,
   - have a committer timestamp ≥ call start (excludes pulled, checked-out, and
     merged-in history), and
   - at most 50 (otherwise record nothing for that call).
3. Record each `(conversation, repository, SHA, changed paths, native entry ID)`
   idempotently in SQLite. Changed paths come from `git diff-tree` against the
   first parent, repository-relative, using existing path-safety rules.

Pi runs sibling tool calls concurrently; overlapping windows in one session
observe the same commits and the insert is idempotent. A commit already recorded
for another Conversation is not reassigned (first writer wins).

Not observed, by design: commits from the user's `!` commands, other terminals,
IDEs, or a worktree the session never touched through a path tool. They get no
Episode. Do not add timing-based attribution to cover them.

### 5.2 Creating an Episode

At `agent_settled` (Pi will not continue automatically), if the Conversation has
observed commits not yet assigned to an Episode:

1. Select evidence: entries on the current session branch after the latest
   previous Episode boundary that is an ancestor of the current leaf (else from
   the session start), up to the current leaf. Never mix tree branches.
2. Build the semantic Transcript with the existing builder and sanitizer.
3. In one transaction: store the Transcript, create the Episode request (pending
   summary), assign the unassigned commits to it, store the boundary entry ID.
   The request ID derives from `(conversation, boundary entry ID)` so repeats are no-ops.
4. Generate L1/L2 in the background with the existing summary pipeline and publish.

Because the Transcript is stored at step 3, a failed or interrupted summary can
be retried by **any** later session in any cwd without the native session file.
Retry stays as today: oldest first, one attempt per runtime, fail-open.

No Episode at shutdown, on `/tree`, on reload, or for runs without commits.
An aborted run that produced commits still creates its Episode on settle. If the
process dies before settle, the next settle or `session_start` of that same
session picks up the unassigned commits (the native file is then available).

`/madeleine capture` is removed: without a commit there is nothing to anchor to.

### 5.3 Landing

Runs in the background at `session_start` and when a repository first becomes
known in a session. Never blocks a tool, never fetches, pulls, or changes a checkout.

For each unlanded commit of that repository (bounded batch, least recently
checked first), with `D` = the local `refs/remotes/origin/HEAD` target:

1. If the SHA is an ancestor of `D` → landed, landed SHA = original SHA.
2. Else if the remote is GitHub and `gh` works:
   `gh api repos/{owner}/{repo}/commits/{sha}/pulls`. Accept a PR only if it is
   merged, its base is the default branch, and its `merge_commit_sha` is an
   ancestor of local `D`. Landed SHA = that merge commit.
   Verified live: both sampled original commits of `Emidat/emidat-api#4932`
   return PR 4932 with `merge_commit_sha a94f0376135b3de6b7f62cfe1bbd302878109d20`.
3. Otherwise leave it unlanded and update its last-checked time. Missing `gh`,
   auth, network, non-GitHub host, missing `origin/HEAD`, or a merge commit not
   yet fetched all mean "try again later", silently.

On landing, in one transaction: store the landed SHA and insert
`episode_files (episode, repository, path)` for the commit's changed paths.
For case 2, keep only paths also changed by the landed commit
(`git diff-tree` on it), which drops files changed and then reverted inside the PR.

If the Episode summary is still pending when its commit lands, the rows are
inserted anyway; lookup already requires a published Episode.

Landing is sticky. No summary is regenerated, no patch is compared.

### 5.4 Reading

Unchanged in shape: `context.for_paths` resolves the repository of the read path
and queries `episode_files` by `(repository, path)` joined to published Episodes;
newest five L1s; existing per-session deduplication. Eligibility is entirely
expressed by the existence of `episode_files` rows, so there is one predicate.

The read is routed by the **file's** repository, not `ctx.cwd`. A session whose
cwd is not a Git repository stays enabled. Non-Git files are ignored.

`madeleine_episode` / `madeleine_transcript` keep their repository-scoped contract:
allowed when the Episode has a commit or file row in the caller's repository.
L2 output labels paths by repository.

### 5.5 Storage

Keep Go, `database/sql`, `modernc.org/sqlite`, WAL, foreign keys,
`_txlock=immediate`, 5000 ms busy timeout, four connections, short transactions,
and the one-shot versioned JSON RPC. Logical target (names may follow existing code):

- `conversations`: unique `(harness, external_id)`; no repository.
- `episodes`: conversation, transcript, summary status, L1/L2, boundary entry ID;
  no repository; legacy `source_capture_id` nullable.
- `transcripts` / `transcript_entries`: unchanged content; no required Capture or repository.
- `episode_commits`: `(repository_id, sha)` primary key, conversation, nullable
  episode, native entry ID, observed time, nullable landed SHA, last-checked time.
- `commit_paths`: `(repository_id, sha, path)`.
- `episode_files`: unchanged; now written only by landing.
- `captures`, `capture_paths`: legacy, read-only.

### 5.6 Migration

- Coalesce Conversations sharing `(harness, external_id)` across repositories;
  repoint children.
- Existing published Episodes keep their `episode_files` rows and stay eligible
  (grandfathered: they predate commit anchoring; there is one in the real database).
- Legacy `pending_summary` Captures already have a stored Transcript: convert to
  pending Episode requests and let retry finish them. Their paths are published
  as grandfathered `episode_files`.
- Legacy `open` Captures are marked abandoned with a distinct legacy reason;
  their rows are kept. They are not summarized.
- Released Pi extension state (`state.ts`) is read once for restoration, then
  replaced by the new minimal state.

### 5.7 Removed

Capture open/seal/finalize/abandon transitions and their RPC methods; shutdown
sealing; `/tree` source/fallback/destination Captures; `/madeleine capture` and
`/madeleine abandon`; `tool_result` mutation recording into `capture_paths`;
same-session-only recovery.

## 6. Accepted limitations

- Work committed outside the session's own Bash tool calls is not captured.
- Two sessions running Bash in the same worktree at the same moment: the first
  to record a commit owns it. Use separate worktrees for concurrent agents.
- A commit amended/rebased *inside* a later observed Bash call is observed as a
  new commit (fine). One rewritten outside the session before push is never
  matched and never lands.
- Only the origin default branch counts as landed. Release branches, stacked PRs
  merged into non-default branches, and non-GitHub squash merges are not detected
  (non-GitHub fast-forward and merge-commit landings are, via ancestry).
- Landing is noticed at the next session start after the user fetched.
- A later force-push of the default branch does not revoke eligibility.
- An L1 may mention ideas abandoned during the conversation. It is not rewritten.
- Paths are exact; renames after landing are not followed.

## 7. Non-goals

Git hooks or Trace2; Git Notes; line/hunk attribution; cloud sync; `/ship`
coupling; other harness adapters; new search or context tools; a generic
provenance graph or job framework.

Prior art reviewed and deliberately not adopted: Git AI (Trace2 daemon,
snapshots, per-line notes migrated across rewrites — solves a stronger problem),
Delta (cloud edit DAG). Borrowed from Git AI: fail closed, never use timestamps
or messages *alone* as ownership proof, treat commit SHAs as the only stable anchor.

## 8. Decision ledger — least confident first

Decisions taken without explicit user confirmation.

1. **Commit observation by `HEAD` window around Bash calls** instead of Git
   hooks. The committer-time filter narrows an already bounded range; it is not
   used alone. Would ask: do concurrent sessions ever share one worktree?
2. **Commits from `!` and external terminals are unassociated.** Would ask
   whether "agent edits, human commits" is a workflow that must be covered; the
   cheap extension is treating `user_bash` like agent Bash.
3. **One Episode per settled run with commits; none otherwise.** Would ask
   whether valuable non-committing sessions (design discussions) should be kept.
4. **Legacy open Captures are abandoned, not summarized.** Would ask whether the
   three real open Captures matter.
5. **Existing Episodes stay eligible without commit provenance.**
6. **Default branch only; sticky landing.** Would ask about release branches.
7. **Transcript stored at Episode creation** (duplicates that segment of the
   native transcript) in exchange for session-independent retries and immutability.
8. **Squash path filter** by the landed commit's changed paths: one extra Git
   call per landing to avoid indexing reverted files.
9. **`/madeleine capture` and `abandon` removed** rather than redefined.

## 9. Implementation plans

1. [Plan 13: session-scoped, commit-anchored Episodes](plan13.md)
2. [Plan 14: landing and eligibility](plan14.md)

Do not publish a release between them: after Plan 13 new Episodes exist but are
not yet eligible for injection.
