# Plan 15 — landed-history eligibility and PR squash reconciliation

Status: proposed, third PR. Depends on Plans 13 and 14.
Design: [design-next.md](design-next.md).

## Outcome

Reuse existing Episodes and path lookup. Detect when original associated commits
land directly or through a GitHub PR squash. Update relationships, not summaries.

```text
Episode → original commit A/B → PR #4932 → landed squash S
```

Keep original provenance. Several Episodes can link to S, and a single Episode can
link to landed commits in several repositories. Eligibility is evaluated for the
queried repository/path, never as one global Episode boolean.

## Work

- [ ] Confirm qualifying origin-ref policy before coding; proposed default is the
      locally tracked origin default branch. No automatic fetch or checkout mutation.
- [ ] Add indexed repository-qualified original/landed commit associations and
      changed-file facts. Reuse `episode_files` rather than creating a parallel index.
- [ ] Persist reconciliation progress per repository/ref and walk newly reachable
      commits on a fast-forward. Handle initial scans outside read calls.
- [ ] Detect ref rewrites and revalidate membership so old unreachable commits do
      not remain eligible forever. Do not perform line-survival or patch matching.
- [ ] Mark directly matching original SHAs as landed without GitHub access.
- [ ] For GitHub remotes and commit-message PR references, call authenticated `gh api`
      for PR metadata and its original commit list. Verify merged state, repository,
      and exact merge SHA before accepting the mapping. Handle pagination and API
      limits visibly; do not claim a truncated list is complete.
- [ ] Associate matching original SHAs with the squash SHA idempotently. Exclude
      unrelated branch commits that have no recorded Episode association.
- [ ] Do not regenerate L1/L2 or attempt to remove every superseded intermediate
      decision. This is practical commit-inclusion detection, not perfect provenance.
- [ ] Keep unresolved API lookups retryable independently of the scan cursor.
      Missing `gh`, auth, network, PR metadata, or unsupported hosts fail open.
- [ ] Reconcile on harness startup and first discovery of another repository without
      blocking reads. Optional `post-merge` hook accelerates merge-based pulls;
      startup covers missed hooks/rebase pulls. No pretend universal post-pull hook.
- [ ] Resolve late-arriving Episode associations against stored commit mappings so
      reconciliation-before-summary is as correct as summary-before-reconciliation.
- [ ] Make `context.for_paths` filter by the canonical eligibility predicate: an
      observed Episode path plus a landed associated commit changing that path in
      the same repository. Return newest qualifying results with stable ordering.
- [ ] Keep read-time work SQLite-only after repository resolution: no history scans,
      host API calls, or summarization. Preserve five-result limit and deduplication.
- [ ] Keep old/unassociated Episodes inspectable explicitly but not automatically
      eligible. Do not fabricate commit provenance for migrated data.

## GitHub example fixture

PR: `Emidat/emidat-api#4932`
Squash: `a94f0376135b3de6b7f62cfe1bbd302878109d20`
Original commits observed through GitHub API:

```text
c6f56c5c58ead7ec85cdcf509d45c6a9e82f4b2c
1d7052f2799507f338b2eccea789d61cb98a2e6b
97ed59dea229857037f1e491b6da0adc644f35ff
d6bebdf096b9fdde77bf3563c9ed0b1891f32d3e
50ad7246e511834f7c5c536c7846f23f2cfc99b0
b633b548a0ebdec9426e5ab46e043f6a69b12b84
```

Use a sanitized equivalent local fixture and recorded API shape for deterministic
tests. No live organization access, credentials, or private source code in CI.

## Validation

- [ ] Direct landing, squash landing, and multiple Episodes in one squash.
- [ ] One Episode spans A/B; landing A does not expose its B paths.
- [ ] Observed but uncommitted/unlanded paths do not appear automatically.
- [ ] No PR number, false number, unmerged PR, or mismatched merge SHA creates a link.
- [ ] API pagination, documented result limits, offline retry, and missing auth.
- [ ] Duplicate/concurrent reconciliation produces no duplicate associations.
- [ ] Cursor advancement cannot strand a failed PR lookup.
- [ ] Associations added after reconciliation become eligible without a full rescan.
- [ ] Ref rewrite removes obsolete eligibility; normal fast-forwards remain incremental.
- [ ] Read-time test asserts no Git-history or GitHub calls and uses the existing
      bounded exact-path lookup. Check SQLite query plan against a realistic fixture.
- [ ] Full real Git/SQLite/Pi vertical slice: tool edit → associated commit → Episode
      → simulated GitHub squash → reconciliation → read context and L2.
- [ ] All standard validation passes. Live GitHub and authenticated Pi smoke tests
      remain explicitly separate from deterministic automated tests.

## Decision ledger — least-confident first

1. Origin default branch is proposed, not a settled policy. I would ask whether
   release/upstream branches should qualify before implementing eligibility.
2. Exact-path intersection is proposed to avoid exposing files never changed by
   landed associated commits. I would ask whether whole-Episode eligibility is enough.
3. GitHub PR numbers in commit messages are discovery hints, verified by API merge
   SHA. No heuristic fallback is planned when a mapping cannot be established.
4. `gh api` reuses existing authentication; no token store or generic provider
   framework. I would ask which non-GitHub host matters next.
5. Hooks are optional acceleration; startup is the canonical fallback. Context may
   appear only after background reconciliation, rather than delaying the first read.
