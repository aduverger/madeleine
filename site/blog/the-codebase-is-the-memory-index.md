<div class="blog-back">

[← All Articles](/blog/)

</div>

# The Codebase Is the Memory Index

<div class="blog-meta">December 26, 2026 · Benchmarking Madeleine v0.5.1 vs. Mem0, claude-mem, MEMORY.md, and Raw SQL</div>

Most agent memory systems start from the same assumption: treat past conversations like a pile of documents, extract facts or embeddings into a vector database, and hope the agent searches for the right keywords before making a mistake.

For coding agents, that assumption is backwards.

A coding agent does not wander in the dark; it navigates a **Git repository**. Every time it opens `payout.go` or `ledger.go`, it has already told you the exact scope it cares about. Git already records *what* changed and *when*. The only missing piece is **why**: the SEV-1 postmortem behind a weird sequential loop, the compliance rule forbidding hard-deletes, or the partner-bank constraint that ruled out an obvious refactor six months ago.

That is the bet behind **[Madeleine](/)**: **the codebase itself is the memory index.** One Go binary, one local SQLite file, zero background daemon, zero vector database.

To see whether that bet holds up (and where it breaks), we ran **240 real coding-agent evaluations** comparing Madeleine head-to-head against **Mem0 (`2.2.1`)**, **claude-mem (`17.20.8`)**, a continuously maintained **`MEMORY.md`**, and **raw SQLite session logs** ("Bitter Lesson" baselines).

---

## The Benchmark Setup (No Toy Trivia)

Most memory benchmarks test conversational trivia (*"What did the user say their favorite coffee was?"*). Coding agents fail in much nastier ways. We built two complementary suites where **every single arm received the 100% identical, unhinted user prompt** and was graded deterministically with `go test`:

1. **Suite A: `paycore` (20 tasks, 12-month B2B payments codebase):**
   - 8 Go modules, **37 landed sessions** (including a real 4-commit squash-merged PR) plus **7 newer abandoned/reverted branches** arguing for dangerous ideas (16-worker payout parallelism, hard-deleting GDPR rows, banker's rounding) that never merged to `main`.
   - 17 tasks testing outage/optimization traps, abandoned-branch poisoning, multi-stage policy drift, deep hot-file history (13 episodes on `payout.go` and `ledger.go`), and cross-module contracts, plus **3 negative-control tasks** where history isn't needed (measuring wasted latency and tool calls).
2. **Suite B: Real OSS `prometheus/client_golang` (10 real Dec 2026 PRs):**
   - Seeded with **30 real merged PRs** (actual GitHub descriptions, review comments, and merge commits strictly before `2026-12-08`) plus **7 real closed/abandoned PRs**.
   - Evaluated on 10 real subsequent PRs checked out at `merge_commit^1` and graded against the exact upstream `*_test.go` files.

Every arm used the **exact same solver model (`gemini-4-hydrogen-medium`)** and **exact same write-time summarizer (`gemini-helium-low`)**. Both `Mem0` (`mem0ai 2.2.1` + embedded Qdrant + local `BAAI/bge-small-en-v1.5` embeddings) and `claude-mem` (`17.20.8` Bun daemon + SQLite FTS5 + `granite-embedding-97m-multilingual-r2` semantic search + `/api/context/inject`) ran as real local installations, not synthetic mocks.

---

## Results: Suite A (`paycore`, 20 Tasks)

| Memory Layer | Decision Tasks (17) | Mean Latency | Mean Query Tokens | Neg-Control Overhead | Write-Time Tokens *(LLM calls)* | Runtime Footprint |
|---|---:|---:|---:|---|---:|---|
| **No memory** | 6/17 *(35.3%)* | 44.8s | 43.6k | n/a | **0** | None |
| **Mem0** *(2.2.1)* | **16/17** *(94.1%)* | 53.0s | 49.3k | 2 wasted queries *(2/3)* | 1,103k *(44)* | Python + Qdrant + FastEmbed |
| **claude-mem** *(17.20.8)* | **16/17** *(94.1%)* | 46.3s | 46.0k | 0 queries *(5.9 KB index)* | 2,463k *(132)* | Bun daemon + SQLite + local embeddings |
| **Madeleine v0.5.0** *(recency)* | 15/17 *(88.2%)* | 48.5s | 48.1k | 0 queries | 856k *(45)* | 1 Go binary + 1 SQLite file |
| **Madeleine v0.5.1** *(salience)* | **16/17** *(94.1%)* | **44.9s** | **45.6k** | **0 queries** | **857k** *(45)* | **1 Go binary + 1 SQLite file** |
| *`MEMORY.md` (92 lines, landed only)* | *17/17 (100%)* | *43.0s* | *46.7k* | *0 queries* | *271k (13)* | *Flat file (capped at 200 lines)* |
| *Raw SQL (neutral hint)* | *17/17 (100%)* | *51.2s* | *50.1k* | *0 queries* | *0* | *SQLite log (see caveat below)* |
| *Raw SQL (forced every turn)* | *17/17 (100%)* | *53.8s* | *52.0k* | *7 wasted queries (3/3)* | *0* | *SQLite log* |

## Results: Suite B (Real `prometheus/client_golang`, 10 PRs)

| Memory Layer | Resolved (10) | Mean / Med Latency | Mean Query Tokens | Live Memory Usage | Write-Time Tokens *(LLM calls)* |
|---|---:|---:|---:|---|---:|
| **No memory** | 6/10 | 109.5s / 111.8s | 90.9k | n/a | **0** |
| **Mem0** *(2.2.1)* | 6/10 | 142.7s / 145.2s | 91.7k | 6 queries *(6/10 PRs)* | 1,001k *(37)* |
| **claude-mem** *(17.20.8)* | 6/10 | 133.2s / 140.3s | 86.2k | 5.4 KB `SessionStart` index, 0 queries | 2,241k *(111)* |
| **Madeleine v0.5.0** | 6/10 | 116.7s / 117.3s | 91.0k | 9/10 auto-injected on read | 778k *(37)* |
| **Madeleine v0.5.1** | 6/10 | **100.4s / 95.7s** | 88.1k | **9/10 auto-injected on read** | **771k** *(37)* |
| *`MEMORY.md` (136 lines)* | *6/10* | *113.5s / 112.5s* | *86.6k* | *Static prompt* | *216k (10)* |
| *Raw SQL (neutral hint)* | *6/10* | *103.1s / 107.9s* | *86.5k* | ***0 queries** (0/10 PRs)* | *0* |
| *Raw SQL (forced every turn)* | *6/10* | *96.8s / 103.7s* | *79.1k* | *11 queries (10/10 PRs)* | *0* |

*(One upstream PR, `#2245`, added a new unexported helper referenced directly by its upstream test file, so all arms capped at 6/9 = 66.7% on solvable PRs.)*

---

## What the Benchmark Actually Proved

When **Madeleine v0.5.1**, **Mem0**, and **claude-mem** all tie at **16/17 (94.1%)** on company decisions and **6/10** on real Prometheus PRs, the architectural tradeoffs stop being theoretical. Four things jump right off the table.

### 1. Proactive file-anchored recall beats both "dump everything at startup" and "hope the agent searches"

Look at Suite B (`prometheus/client_golang`):

- **Raw SQL (neutral hint)** ran **0 queries across all 10 PRs**. Without a push cue, agents working on normal bug fixes simply don't stop to query an external memory database.
- **claude-mem** solved that by injecting a **5.4–5.9 KB global project timeline at `SessionStart`**, even when the session only touches one file or needs no history at all. On Suite B, that extra noise slowed mean solve time to **133.2s**.
- **Mem0** required manual vector searches, adding tool round-trips that pushed Suite B latency to **142.7s** and triggered unnecessary queries on 2 of 3 negative controls in Suite A.
- **Madeleine** injected exact-path context automatically on **9/10 Prometheus PRs** the moment the agent opened a file, cutting Suite B latency to **100.4s** (**25% faster than claude-mem, 30% faster than Mem0, and faster than no memory at all**), while keeping Suite A negative controls at **zero extra tool calls** and the **lowest query tokens (`45.6k`)** of any memory layer.

### 2. Write-time simplicity compounds fast

Because `claude-mem` captures and summarizes observations across multiple hook stages plus a local embedding backfill worker (`granite-embedding-97m`), seeding 44 sessions took **132 LLM calls and 2.46M tokens** (**2.9× Madeleine's write cost** of `857k` tokens and 45 calls) and **531 seconds** of observer compute.

`Mem0` took **1.10M tokens** (`1.3×` Madeleine) and compressed all 44 sessions down into just **20 atomic facts** with no verbatim transcript underneath. Once a nuance gets dropped during fact deduplication (like the monotonic-timestamp audit invariant in `dh1_ledger_audit_verify`), it is gone forever.

Madeleine runs **one fast summary call per Episode** and stores the sanitized verbatim transcript in SQLite FTS5 underneath. Even when an L1 summary omits a detail, `madeleine_transcript` and `madeleine_search` can still recover the exact original reasoning.

### 3. The bug our own benchmark caught: "Chore Starvation"

Notice the jump between **Madeleine v0.5.0 (`15/17`)** and **Madeleine v0.5.1 (`16/17`)**.

Our first benchmark run exposed a real blind spot in pure recency ranking (`ORDER BY ended_at DESC LIMIT 5`). On 13-episode hot files like `payout.go`, five routine Q4 cleanup commits (`tidy imports`, `align struct fields`, `document Err* vars`) completely filled the top-5 slots, pushing a January SEV-1 bank-deadlock postmortem out of sight. Seeing five mundane chores gave the agent false confidence to skip `madeleine_history` and re-introduce the exact deadlock.

The fix in **v0.5.1** cost **zero extra LLM calls** and **+0.1% write tokens**:

- The existing summary prompt now assigns one discrete category: `incident`, `decision`, `change`, or `routine`.
- On real `paycore` history, `gemini-helium-low` classified all 34 landed episodes with textbook accuracy (`4 incident`, `9 decision`, `12 change`, `9 routine`), and on real Prometheus PRs showed zero category inflation (`7 decision`, `23 change`, `0 incident`, `0 routine`).
- Read-time `<madeleine-context>` reserves **3 slots for the newest `[incident]` / `[decision]` invariants**, fills the remaining **3 slots** with the newest non-routine work (cap 6), and demotes `routine` maintenance to backfill-only.

That single change fixed the SEV-1 payout trap on first read, cut Suite A latency from `48.5s` to **`44.9s`**, and cut Suite B latency by **14%** (`116.7s` → **`100.4s`**).

### 4. Where Madeleine's real moat lives: Git truth

Every general memory system (`Mem0`, `claude-mem`, and flat `MEMORY.md` files) treats coding sessions as an append-only timeline. None of them natively knows whether a commit:

- **Landed on `origin/main`** (including after a GitHub squash-and-merge that rewrites the SHA),
- **Lives on your current feature branch** (even after `git rebase origin/main` or `git commit --amend`), or
- **Was abandoned or reverted** on a dead experiment branch.

Madeleine's 3-tier visibility model tracks `git patch-id --stable`, commit fingerprints, and `origin/HEAD` landing reconciliation (intersected with the landed commit's changed files). Reverted files never become landed memory; squashed PR commits fold into one clean Episode; and Tier-3 reads on `main` run in pure SQLite with zero `git` subprocesses.

---

## Honest Caveats (What Still Wins in Narrow Regimes)

A good benchmark should make you uncomfortable, not just validate your pitch:

- **Small-scale `MEMORY.md` is surprisingly strong (`17/17`, `43.0s`).** When a repo only has ~35 clean landed sessions and no abandoned-branch noise, a 92-line hand- or auto-curated `MEMORY.md` fits effortlessly into every prompt. It only starts breaking down as repos grow past the ~200-line ceiling or accumulate unmerged experimental sessions.
- **Raw SQL with a clean schema is a serious baseline.** In Suite A, our linear landed commits happened to carry `branch = 'main'` while abandoned experiments used `branch = 'feat/exp-*'`, giving SQL an easier filter than real PR workflows where merged PRs *also* start on `feat/*`. Even so, **Raw SQL (neutral hint)** proved that frontier models self-regulate remarkably well when given raw SQLite access, *provided* they realize history matters (which happened 17/17 times on Suite A, and 0/10 times on Suite B).
- **Dense multi-decision files still need drill-down.** In Suite A, `ledger.go` accumulated 6 distinct policy decisions plus 4 newer changes. Under `3+3` (cap 6), the 4th-oldest decision sat in `(+7 more episodes not shown)`. That caused our one miss (`dh2_ledger_safe_batch_reverse`), while `madeleine_history` remains one tool call away.

---

## Try Madeleine

Madeleine is open source (Apache-2.0), ships as a single Go binary with zero daemon, and works with both **Antigravity CLI (`agy`)** and **Pi**:

```sh
go install github.com/aduverger/madeleine/cmd/madeleine@latest
madeleine doctor
```

Read the [Getting Started guide](/docs/getting-started) or browse the source on [GitHub](https://github.com/aduverger/madeleine).
