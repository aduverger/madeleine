# Plan 13 — simplify Capture lifecycle and session ownership

Status: proposed, first PR of the redesign. Replaces the superseded proposal for
multiple per-repository Captures. No implementation has begun.

Design authority: [design-next.md](design-next.md).

## Outcome

One harness Conversation can span repositories. Episodes are bounded conversation
explanations, not the products of a repository-owned Capture state machine.
Repository ownership moves to file/commit associations.

## Existing flow to replace

`harnesses/pi/lifecycle.ts` currently coordinates singleton open Captures,
shutdown sealing, manual rollover, `/tree` source/fallback/destination Captures,
state reattachment, and pending-summary recovery. `state.ts` persists a Capture ID.
`summary.ts` loads persisted evidence using `ctx.cwd`. Core/store Capture methods
own transitions, while Episode publication requires a sealed Capture.

This PR should delete choreography, not rename Capture into another identical
open/sealed/abandoned state machine.

## Work

- [ ] Confirm Episode boundary policy in the design before implementing it.
- [ ] Remove repository ownership from Conversations, Episodes, and new conversation
      evidence; preserve repository-qualified file associations from day one.
- [ ] Add a numbered migration preserving existing IDs, summaries, raw/compact
      evidence, and unresolved work. Coalesce repository-specific Conversations
      sharing a harness/session key without losing their children.
- [ ] Replace Capture-driven publication with an idempotent Episode request using
      fixed native source cursors/entry selection and observed mutation references.
      Keep only pending-summary state needed to retry an interrupted model call.
- [ ] Use native transcripts on demand; reuse the canonical sanitizer and bounded
      summary generator. Store exact final sanitized summary evidence on success.
- [ ] Handle unavailable native evidence explicitly. Never guess another branch,
      substitute a compaction summary, or recreate deleted source content.
- [ ] Remove mandatory shutdown summarization and tree cancellation/fallback
      Captures. Tree navigation changes branch selection; reload does not create an
      Episode. Retain source identity so later requests cannot mix incompatible branches.
- [ ] Refactor summary recovery to process fixed pending requests across sessions,
      independent of cwd, sequentially with the existing authenticated model.
      No permanent worker, lease subsystem, or recursive retry infrastructure.
- [ ] Replace Capture-based Pi state with minimal session/source progress and
      injection deduplication. Read released state only for migration/restoration.
- [ ] Adapt status/capture/abandon commands to the new pending-request model;
      `capture` can request a manual Episode without starting a replacement Capture.
      Explain unverified vs eligible status rather than suggesting summarization means landed.
- [ ] Preserve direct explicit access to legacy evidence and update RPC consumers
      together. Version incompatible protocol changes deliberately; do not quietly
      reinterpret released parameters.
- [ ] Retain existing event-based path recording while migrating it; PR 2 extends
      routing and adds commit binding. Do not add GitHub reconciliation in this PR.

## Multi-repository invariant

Never add per-repository Episode or Conversation instances to work around a scalar
`repository_id`. A multi-repository Episode has one identity and summary, with
repository labels on its files. Retrieval can validate a repository association
without claiming all Episode evidence belongs exclusively to that repository.

## Validation

- [ ] Migration fixture with real MVP schema: published, pending, open, abandoned,
      plus the same external session ID represented in two repositories.
- [ ] Repeated Episode request/publication is idempotent; model failure retains
      the same evidence selection for retry on a later session in a different cwd.
- [ ] Reload, crash, fork, and `/tree` do not create duplicate Episodes or block Pi.
- [ ] Missing transcript fails visibly; old persisted Transcript remains retrievable.
- [ ] A two-repository Episode round-trips without a single owning repository.
- [ ] Existing sanitization, summary limits, tool-result fail-open behavior, and
      SQLite transaction guarantees remain covered.
- [ ] `make check`, Pi `npm run check`, `make pack-check`, affected Go race tests,
      and `git diff --check` pass.

## Review criteria

Show removed runtime states/hooks and their replacements. Tests should focus on
fixed evidence requests and retries, not preserve obsolete fallback-Capture logic.
Do not claim landed-only retrieval is complete before Plan 15. Intermediate PRs
are staging work, not authorization to publish an incomplete release.

## Decision ledger — least-confident first

1. Episode cadence is still a product decision; the design proposes commit-driven
   boundaries, activated by PR 2. I would ask this before implementing PR 1.
2. Preserve commands where useful but redefine them around Episode requests rather
   than deleting all user controls. I would ask whether manual capture remains wanted.
3. Preserve old raw Transcripts while avoiding new continuous transcript copies.
   I would ask whether long-term raw native-transcript retention is required.
4. Multi-repository schema lands here to avoid simplifying around an ownership
   assumption we already know is wrong. Runtime file routing follows in PR 2.
