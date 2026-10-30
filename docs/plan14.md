# Plan 14 — harness-tool attribution across repositories

Status: proposed, second PR. Depends on Plan 13.
Design: [design-next.md](design-next.md).

## Outcome

Record successful native file operations and explicit session-created commits.
One Pi session and Episode can involve multiple repositories, with no file watcher,
shell parser, snapshots, or `/ship` integration.

Pi already records typed edit/write successes. Reuse that path rather than building
a competing tracker. This PR simplifies its storage/routing and establishes the
commit association needed by Plan 15.

## Feasibility gate: session identity at commit time

Before building the association layer, demonstrate with a disposable repository
that a Git `post-commit` hook launched by Pi's real built-in shell can receive the
correct session ID and native evidence locator. Verify two concurrent Pi sessions,
`git -C` in a second repository, and a human terminal without that identity.

Use documented harness environment integration if available. Environment visible
to an extension's own RPC subprocess is not sufficient. If the real execution path
cannot carry identity, stop and propose the smallest supported alternative; do not
invent a reliable association from timing or parse arbitrary shell text.

## Work

- [ ] Inspect current Pi documentation, supported events, native transcript ordering,
      and shell execution environment. Pin the supported harness version in tests.
- [ ] Expose existing Go repository resolution through RPC; normalize native paths
      once and route reads/mutations by the file, never just `ctx.cwd`.
- [ ] Permit non-Git workspace startup while retaining binary/schema/Git health checks.
      Ignore non-Git files without disabling the other repositories.
- [ ] Persist only successful structured edit/write/patch facts, with stable native
      event identities for deduplication. Preserve success/failure semantics and
      partial-success behavior of each supported tool explicitly.
- [ ] Keep native transcript references and branch/entry boundaries; failed tool
      attempts may remain evidence but cannot establish changed-file associations.
- [ ] Resolve repository identity independently of Conversation ownership. Retain
      actual operation cwd/worktree for normalization; same relative paths in different
      repositories cannot collide. Do not share scalar worktree state across operations.
- [ ] Implement the proven commit-time association mechanism: record full actual
      commit SHA, repository, session, and source position. Do not run a model in a hook.
- [ ] Install hooks only through explicit setup. Preserve existing hooks and
      `core.hooksPath`; a conflict must produce guidance, not overwrite user tooling.
- [ ] Leave human/unidentified commits unassociated; no claim that session binding
      proves authorship of every staged line.
- [ ] Feed newly associated commits into fixed Episode requests from Plan 13.
      Multiple original commits can link to one Episode; multiple repositories
      remain one conversation model. Preserve original links through later reconciliation.
- [ ] Route existing read enrichment through repository-qualified exact-path lookup.
      Partition deduplication by repository/path, not Capture identity.
- [ ] Adapt Episode/evidence retrieval and status to multi-repository associations;
      show repository labels and preserve explicit repository validation.

## Scope limits

Only Pi ships in this sequence. Claude Code, Codex, Cursor, Gemini CLI, and OpenCode
have documented hook/plugin surfaces, but their tool names, success payloads,
subagent identity, and transcript formats require separate adapters and validation.
Do not build a speculative adapter framework or assume all hooks mean success.

Shell mutations, manual edits, custom tools without an adapter, and missed hooks
remain coverage gaps. File reads through shell commands do not automatically receive
context. No new search or context lookup tool is included.

## Validation

- [ ] Real Pi built-in-shell → Git hook → SQLite association, including `git -C`.
- [ ] Two sessions committing in separate worktrees do not share identity.
- [ ] Human terminal commit has no invented session association.
- [ ] Hook failure does not prevent a commit; repeated hook delivery is idempotent.
- [ ] Non-Git parent with repositories A/B: interleaved reads/writes and commits
      produce one Conversation and repository-qualified paths/commit associations.
- [ ] Identical path names, nested repositories, symlinks, new files, Unicode/spaces,
      and explicit paths outside cwd retain existing path-safety rules.
- [ ] Failed tools, shell changes, and replayed tool events do not create false paths.
- [ ] Crash/reload and branch changes preserve source selection and avoid duplicates.
- [ ] Standard Go/Pi/package checks and affected integration/race tests pass.

## Decision ledger — least-confident first

1. Explicit Git-hook environment identity is a proposal pending a real Pi test.
   I would ask which fallback is acceptable if the harness cannot supply it.
2. Hook setup is opt-in and per repository; no global hook takeover. I would ask
   whether automatic setup in newly accessed repositories is ever desired.
3. Missing human/shell attribution is accepted rather than repaired heuristically.
   I would ask which concrete missed workflow should be supported next.
4. Pi first, with shared core records but no universal plugin abstraction. Other
   harnesses should follow only with actual consumer requirements.
