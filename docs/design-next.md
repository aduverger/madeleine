# Madeleine — session Episodes backed by landed commits

Status: proposed redesign; not implemented. Supersedes the previous multi-Capture
workspace proposal. `design.md` remains the description of the shipped MVP until
this redesign is implemented.

## Purpose

When an agent reads a file, show concise explanations of previous agent work whose
commits have landed in the relevant origin history. Do not automatically surface
sessions merely because they touched the file.

Use successful harness tool events as practical file attribution. Use commit
inclusion as the practical signal that work landed. Do not attempt to prove that
every intermediate edit survived, reconstruct line authorship, or re-summarize
Episodes because commits were squashed.

## Model

```text
Conversation (harness + native session ID)
  └── Episodes (bounded pieces of that conversation)
        ├── L1 / L2 and source evidence references
        ├── files: (repository ID, relative path)
        └── commits: (repository ID, original commit SHA)
                           └── optional PR → landed squash SHA
```

- Conversations, Episodes, and their conversation evidence do NOT belong to one
  repository. One session can modify files and commit in several repositories.
- Repository identity belongs to file and commit associations. The same relative
  filename in two repositories is two distinct lookup keys.
- One Episode may have several original commits. One squash commit may correspond
  to several Episodes. Preserve original commit links when adding squash links.
- No persisted Workspace object and no per-repository Capture lifecycle.
- Git identifies repositories and commits; harnesses identify sessions and tool calls.
- Worktree paths describe where an operation occurred, not Conversation identity.

## Three independent responsibilities

### 1. Record useful session evidence

Use the harness's existing transcript as the source of conversation history. Persist
small references and successful structured mutation facts, not another live copy of
all tool output or filesystem state.

For a mutation record retain harness/session, tool-call or native entry identity,
operation, repository, normalized path, worktree location as needed, and source
position. Replayed events are idempotent. Read events trigger retrieval and need
not be stored as historical activity.

Support native structured edit/write/patch tools. Check actual success, not merely
that a pre-tool event fired. File operations inside Bash, generators, formatters,
manual changes, and unknown custom tools can be missed. That is an explicit scope
limit, not a reason to add shell parsing or filesystem reconciliation.

A non-Git cwd must not disable the session. Resolve repositories from accessed
files through existing Go repository discovery. Do not recursively scan a workspace.
Non-Git files do not participate in the Git-backed history index.

### 2. Create an Episode once

Replace the open/seal/finalize/abandon Capture workflow with idempotent Episode
creation from a bounded native transcript selection, observed paths, and associated
commits. The source selection is branch-aware; it must never summarize unrelated
Pi tree branches as a linear conversation.

Proposed initial boundary: each newly observed session-associated commit creates
an opportunity to summarize the unsummarized evidence on its source branch;
several commits observed together may belong to one Episode. A manual flush may
use the same path. This avoids relying on shutdown and does not require one
Episode per tool call, repository, or prompt. Boundary policy requires confirmation
before PR 1 implementation; the user has not prescribed an exact cadence.

L1/L2 generation uses the harness's authenticated model. Keep existing L1 size,
output validation, context budgeting, sanitization, and untrusted-evidence treatment.
Read native evidence on demand. Store the exact sanitized summary input with the
completed Episode for auditability; do not continuously mirror raw transcripts.
If native evidence is missing before generation, leave the item visibly unresolved,
not fabricated. Old persisted Transcript evidence must remain readable after migration.

A small pending Episode request with fixed source selection is sufficient for
model failures. Retry sequentially on later compatible harness startups, independent
of cwd; no daemon, leases, general-purpose job framework, or new retry command.
Do not synchronously summarize in a Git hook. Episode content does not change when
landing eligibility changes.

### 3. Detect landing and update links

At an agent-created commit, record the actual SHA and originating session identity.
The minimal candidate mechanism is a Git `post-commit` hook receiving explicit
session identity through the committing process environment. It records metadata
only and must never prevent Git work.

This mechanism MUST be verified against real Pi shell execution first: session
identity available to an extension or its own subprocess is not proof it reaches
the built-in shell's Git hooks. Use the actual committing worktree, not Pi cwd.
Do not guess a session from a recent timestamp or an open session in the repository.
Commits made later outside an identified harness remain unassociated for this first
version. Association means session context, not exclusive authorship of every line.

Reconciliation uses locally available origin tracking refs; it does not silently
fetch, pull, push, or modify the checkout. Proposed first reference is
`refs/remotes/origin/HEAD` and its target. The qualifying-ref policy is not yet
confirmed; do not silently assume every origin feature branch means landed.

For a newly encountered commit:

1. If its SHA already has Episode associations, mark those associations landed.
2. Otherwise, if its message identifies a PR and the remote is GitHub, fetch the PR
   metadata and original commits through authenticated `gh api`.
3. Verify repository, merged state, and exact `merge_commit_sha` match.
4. Match the returned original SHAs to recorded Episode associations.
5. Add links to the squash commit. Keep original SHAs as provenance.

Do not regenerate an Episode from the squash diff. Do not compare patches, trace
line survival, or attempt to remove every abandoned intermediate idea from a summary.
A PR can contain discarded edits; the accepted first-approach signal is that the
associated work's commits were included in the merged PR.

Concrete verified example: `Emidat/emidat-api` PR #4932 exposes six original commits
via `GET /repos/Emidat/emidat-api/pulls/4932/commits`, and its `merge_commit_sha` is
`a94f0376135b3de6b7f62cfe1bbd302878109d20`. This provides a usable squash bridge,
not a universal guarantee for every host or rewritten branch history.

## Read-time retrieval stays simple

Reuse `episode_files` and `context.for_paths`. Extend file keys to include repository
identity directly, since the Episode no longer has one owning repository.

```text
(repository, path) → existing Episode IDs
                          + qualifying landed association in that repository
```

For the first version, an Episode is eligible for a file when it has observed that
file and a landed associated commit in the same repository that changes that path.
Compute/store commit changed-path facts once during reconciliation. This is an
exact-path gate, not hunk matching or proof every sentence survived. In particular,
a commit landing in repository A must not make repository B's paths eligible.

Read-time work is repository resolution plus an indexed SQLite query, at most five
newest eligible L1s, and existing per-session deduplication. No Git history walk,
GitHub request, or model call during a read. Preserve chronological ordering by
qualifying landing commit date with a stable tie-breaker, not API fetch time.

Full L2/evidence may describe several repositories. A repository-scoped lookup
checks the Episode has an eligible association in that repository, then returns
its complete explanation with explicit repository labels. This is local historical
context, not repository-level confidentiality isolation. Do not invent global
ID-only retrieval as a workaround for multi-repository ownership.

## Reconciliation triggers and incremental work

- Session startup reconciles already known repositories without blocking tools.
- First discovery of another repository schedules its reconciliation outside the
  read's critical path. The first read can miss newly eligible history.
- An optional installed Git `post-merge` hook can trigger metadata reconciliation
  after merge-based pulls, including fast-forwards. Git has no universal post-pull
  hook; startup remains the fallback for rebase pulls and missed hooks.
- Persist a processed tip per repository/ref; scan only newly reachable commits
  on normal fast-forwards. A changed/non-fast-forward ref requires membership
  revalidation outside the read path, not a permanent sticky landed boolean.
- Persist unresolved PR lookups for retry. An offline API failure must not be lost
  merely because the Git scan cursor advanced.
- Reconciliation is idempotent, including concurrent startup/hook invocations.
- If Episode generation finishes after its commits were reconciled, derive
  eligibility from existing commit mappings without rescanning history.

## Storage and boundaries

Keep Go, `database/sql`, `modernc.org/sqlite`, WAL, short transactions, busy timeout,
and the existing one-shot versioned RPC boundary. No alternate database or daemon.

Logical relations (implementation names may reuse existing tables):

- Conversations keyed by `(harness, external session ID)`.
- Native evidence references and idempotent structured mutation events.
- Episodes and fixed pending summary requests.
- Episode files keyed by `(episode ID, repository ID, path)`.
- Original Episode commit associations keyed by repository and full Git object ID.
- Original-to-landed commit links, with optional host/PR provenance.
- Commit changed paths and reconciliation progress/unresolved PR lookups.

Do not add ULIDs for commits, embeddings, FTS, a generic provenance graph, or a
separate tracking backend interface. Git object IDs identify commits within their
repository; existing generated IDs remain appropriate for Episodes/Conversations.

## Migration and rollout

The MVP is released and contains real data. No destructive reset.

- Preserve old Episode IDs, summaries, and persisted Transcripts.
- Fold repository-scoped Conversations sharing the same harness/session identity
  into one Conversation while retaining all associations and evidence.
- Move repository identity onto file/commit relationships.
- Old Episodes without commit associations become unverified, not automatically
  landed. Keep them inspectable explicitly; do not inject them as landed history.
- Translate unfinished state where source boundaries/evidence are usable; otherwise
  retain a visible legacy unresolved record. Never discard it silently.
- Keep a narrowly scoped migration reader for released Pi state; write the new state
  afterward. Do not continue the old runtime state machine indefinitely.
- Land the PRs in order, but do not claim the redesigned product complete or publish
  an intermediate release that silently changes provenance guarantees.

## Non-goals

Delta/cloud synchronization; `/ship` dependency; filesystem watching; shell parsing;
line/hunk attribution; universal rewrite recovery; automatic human-commit attribution;
new search/context tools; new adapters for every harness in this sequence.

## Decisions requiring confirmation before implementation

1. Episode cadence: commit-driven bounded requests as proposed, versus another
   explicit session boundary. This is product behavior, not just an implementation detail.
2. Qualifying history: origin default branch as proposed, versus another upstream
   policy. This controls what counts as landed.
3. Hook installation: opt-in per repository, preserve/chains existing hooks and
   `core.hooksPath`; never overwrite them. Confirm distribution policy before setup.

## Decision ledger — least-confident first

1. Proposed commit-driven Episode boundaries remove shutdown/tree choreography;
   exact cadence was unspecified. I would ask which user-visible unit an Episode represents.
2. Proposed origin default-branch eligibility avoids abandoned pushed feature
   branches. I would ask whether release branches and current HEAD membership matter.
3. Proposed explicit environment-to-Git-hook binding remains a feasibility gate,
   not an established capability. I would ask which commit execution routes must work first.
4. Proposed exact-path intersection with landed commit files prevents unrelated
   files in an Episode from becoming eligible. I would ask whether coarser whole-Episode
   landing is acceptable; no edit-survival analysis is proposed.
5. Proposed on-demand native evidence plus stored final summary input removes live
   transcript duplication while preserving auditability. I would ask about native
   transcript retention and old raw-evidence UX.
6. GitHub is the first squash provider, using `gh` authentication. Other hosts keep
   direct-SHA eligibility but no guessed squash mapping. I would ask which host follows.

## Implementation plans

1. [Plan 13: simplify Capture lifecycle and session ownership](plan13.md)
2. [Plan 14: harness-tool attribution and commit association](plan14.md)
3. [Plan 15: landing eligibility and PR squash reconciliation](plan15.md)
