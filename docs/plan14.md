# Plan 14 — landing and eligibility

Status: proposed, second of two PRs. Depends on [Plan 13](plan13.md).
Design authority: [design-next.md](design-next.md) §5.3 and §5.4.

## Outcome

Commits recorded by Plan 13 are checked against the local origin default branch
and, for GitHub, against the merged PR that contains them. When a commit lands,
its Episode becomes eligible for exactly the landed paths in that repository.
The read path is unchanged.

```text
Episode → original commit A, B ──(ancestor of origin default)──────────► landed A, B
                               ──(GitHub: commit → merged PR → squash S)─► landed S
```

## Work

- [ ] Core operation `reconcile repository`: bounded batch of unlanded commits,
      least recently checked first; apply design §5.3 rules; one transaction per
      landed commit that sets the landed SHA and inserts `episode_files`.
      Idempotent and safe under concurrent invocations.
- [ ] Git helpers: resolve `refs/remotes/origin/HEAD`, ancestry check, origin URL
      → GitHub `owner/repo` (HTTPS and SSH forms; anything else = not GitHub).
- [ ] GitHub lookup through `gh api repos/{owner}/{repo}/commits/{sha}/pulls`
      as an argument-array child process with timeout and bounded output.
      Accept only: merged, base = default branch, `merge_commit_sha` present
      locally and an ancestor of the default branch. No token storage.
- [ ] Squash/rebase landings: intersect the original commit's paths with the
      landed commit's changed paths before inserting `episode_files`.
- [ ] Pi adapter: trigger reconciliation in the background at `session_start`
      and on first discovery of a repository; never await it in a tool path.
- [ ] `context.for_paths`: route by the read file's repository; confirm the query
      needs no change and still uses the `(repository_id, path)` index.
- [ ] `madeleine_episode` / `madeleine_transcript`: authorize by commit or file
      row in the caller's repository; label paths by repository in L2 output.
- [ ] `status`: show unlanded vs landed counts and why lookups are skipped
      (no `origin/HEAD`, no `gh`, not GitHub).
- [ ] Replace `design.md` with the implemented design and remove
      `design-next.md`; update READMEs.

## Fixture

`Emidat/emidat-api#4932`, squash `a94f0376135b3de6b7f62cfe1bbd302878109d20`,
original commits include `c6f56c5c58ead7ec85cdcf509d45c6a9e82f4b2c` and
`b633b548a0ebdec9426e5ab46e043f6a69b12b84`. Use it only as the recorded API
shape: tests use a local synthetic repository and a fake `gh` on `PATH`.
No live organization access or private code in CI.

## Validation

- [ ] Direct landing (fast-forward and merge commit) without `gh`.
- [ ] Squash landing; two Episodes landing through one squash commit.
- [ ] File changed then reverted inside the PR is not indexed.
- [ ] Unmerged PR, PR into a non-default base, merge SHA not fetched yet,
      several PRs returned for one commit: only a verified one lands; others stay
      unlanded and are retried.
- [ ] Missing `gh`, auth failure, timeout, non-GitHub remote, missing
      `origin/HEAD`: fail open, retried later, visible in `status`.
- [ ] Episode spanning A and B: landing in A exposes no B paths.
- [ ] Commit lands before its summary is published: context appears once published.
- [ ] Unlanded and unassigned commits never appear in read context.
- [ ] Concurrent reconciliation creates no duplicate rows.
- [ ] Read path test asserts no Git-history, `gh`, or model invocation; query
      plan check on a realistic fixture.
- [ ] Full vertical slice: Bash commit → Episode → fake squash → reconcile →
      read shows L1 → L2 and Transcript retrievable.
- [ ] `make check`, Pi `npm run check`, `make pack-check`, Go race tests,
      `git diff --check`.

Manual, reported separately: live `gh` lookup against a real merged PR;
authenticated Pi smoke test; Linux/macOS CI.

## Out of scope

Release branches, non-GitHub squash detection, revoking eligibility after
default-branch rewrites, rename following, Git hooks to trigger reconciliation.
