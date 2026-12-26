# How It Works

> **The codebase is the memory index.**

When a coding agent opens a file, `git blame` and `git log` show *what* changed and *when*. Madeleine supplies the missing **why**: the postmortems, architectural tradeoffs, rejected alternatives, compliance policies, and verbatim conversation evidence from earlier agent work that intentionally modified that exact file.

Navigation is the sole top-level relevance signal — there is no vector database, embedding daemon, or global fuzzy retrieval guessing which memories belong in your prompt.

## Two Product Objects

- **Conversation** — a harness-owned thread keyed by `(harness, external_id)` that can span multiple Git repositories and tracks a monotonic `compaction_epoch`.
- **Episode** — one bounded slice of agent work anchored to a commit (or a pre-compaction checkpoint), storing:
  - Harness-edited `(repository, path)` rows (ignoring lockfiles and unedited noise)
  - Observed commits with `git patch-id --stable` and `(author_email, author_date, subject)` rebase fingerprints
  - Concise `L1` summary (≤400 chars), longer `L2` brief (~300–600 tokens), and salience `category`
  - Verbatim sanitized transcript entries indexed with SQLite FTS5

## Progressive Disclosure (3 Levels)

1. **L1 (automatic on exact path read):** Up to 6 salience-ranked summaries injected when a file is read, showing `episode_id`, timestamp, harness, and `[incident]` / `[decision]` / `[branch]` / `[session]` badges. Pending summaries fall back immediately to commit subjects so there is never a cold-read delay.
2. **L2 (`madeleine_episode`):** Full implementation brief covering goal, rationale, rejected alternatives, caveats, commits, and modified files grouped by repository.
3. **Chronological History & Lossless FTS5 (`madeleine_history`, `madeleine_transcript`, `madeleine_search`):** Browse all eligible Episodes chronologically without guessing keywords, search verbatim pre-compaction turns with ±1 neighbor context, or run FTS5 across both summaries (`episodes_fts`) and transcripts (`episode_entries_fts`) for a file or entire repository.

## Episode Salience & Chore-Starvation Resistance

Pure recency ranking breaks on mature files: a few formatting or lint commits push older SEV-1 postmortems out of the proactive window.

During the existing summarization call (zero extra LLM calls), Madeleine classifies every Episode into one of four categories:

| Category | Role | Criteria |
|---|---|---|
| `incident` | **Salient** | Production outage, security finding, deadlock, data corruption, or rollback establishing a non-obvious "do not re-introduce X" invariant. |
| `decision` | **Salient** | Architectural tradeoff, rejected alternative, legal/compliance policy, or cross-module/external contract not obvious from the code. |
| `change` | **Normal** | Standard feature addition or bug fix without hidden cross-cutting traps (default for pending and pre-migration Episodes). |
| `routine` | **Demoted** | Mechanical or non-behavioral maintenance (formatting, imports, renames, lint/docs/comment/test-only cleanup). |

When selecting up to **6** Episodes for `<madeleine-context>`:

1. Reserve up to **3** slots for the newest `incident` / `decision` Episodes.
2. Fill the remaining slots up to **6** with the newest remaining non-routine Episodes (`incident`, `decision`, `change`, or `pending`).
3. Backfill `routine` Episodes only if fewer than 6 non-routine Episodes exist.
4. Sort the selected Episodes chronologically (`ended_at DESC`) for natural reading.

`madeleine_history` stays strictly chronological so you can always inspect the complete timeline.

## Three-Tier Visibility & Git Truth

Abandoned experiments and reverted files must **never** poison `main` or unrelated feature branches:

| Tier | Eligibility | Read Cost | Purpose |
|---|---|---|---|
| **Tier 3 — Landed** | Verified ancestor of `origin/HEAD` (including GitHub squash/rebase-merged PRs, intersected with the landed commit's changed paths) | Pure SQLite (zero `git` calls) | Permanent memory on `main` and all branches from `main` |
| **Tier 2 — Branch-local** | Unlanded commit that is an ancestor of current `HEAD` (survives `git rebase` and `git commit --amend`) | Cached `merge-base --is-ancestor` only for unlanded candidates | Active feature-branch context across turns, compactions, and follow-up sessions |
| **Tier 1 — Session-live** | Uncommitted pre-compaction edits in the same Conversation | Pure SQLite | Preserves pre-compaction reasoning before the first commit |

**Anti-echo rule:** Madeleine never injects Episodes from the caller's own current `(conversation, compaction_epoch)` while those turns are still live in context.

**Squash-merge folding:** When multiple commits from a feature branch are squash-merged into a single commit on `main`, Madeleine folds them into one unified landed Episode (combining transcripts and prior L2 briefs) so one merged PR becomes one clean memory entry.
