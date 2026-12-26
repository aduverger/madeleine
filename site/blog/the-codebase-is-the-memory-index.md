<div class="blog-back">

[← All Articles](/blog/)

</div>

# The Codebase Is the Memory Index

<div class="blog-meta">December 26, 2026 · Benchmarking Madeleine v0.5.1 vs. Mem0, claude-mem, and MEMORY.md</div>

Most agent memory systems start from the same assumption: treat past conversations like a pile of documents, extract atomic facts or embeddings into a vector database, and hope the agent searches for the right keywords before making a mistake.

For coding agents, that assumption is backwards.

A coding agent does not wander in the dark; it navigates a **Git repository**. Every time it opens `payout.go` or `modules/caddyhttp/caddyauth/caddyauth.go`, it has already told you the exact scope it cares about. Git already records *what* changed and *when*. The only missing piece is **why**: the SEV-1 postmortem behind a weird concurrency cap, the security reason a PR was reverted in three words (`Revert #8223`), or the review thread that picked a new placeholder namespace instead of reusing an existing one.

That is the bet behind **[Madeleine](/)**: **the codebase itself is the memory index.** One Go binary, one local SQLite file, zero background daemon, zero vector database, and lossless verbatim transcripts underneath compact file-anchored summaries.

To test that bet rigorously (and see where each memory architecture breaks on real software-engineering tasks), we ran **125 full head-to-head coding-agent evaluations** (plus a 12-PR real-OSS pre-screen) comparing **Madeleine (`v0.5.1`)** against **Mem0 (`2.2.1`)**, **claude-mem (`17.20.8`)**, a 200-line **`MEMORY.md`**, and **No memory** across two Go coding suites. Every main coding agent ran on **`gemini-helium-high`**, and every write-time summarizer and third-party observer/extractor across all four memory layers ran on **`gemini-helium-low`** (`--effort low`).

---

## Two Coding Suites Built Around Chronological Engineering History

Synthetic trivia benchmarks (*"What is the user's favorite coffee?"*) say almost nothing about whether a memory layer helps an engineer ship safer code. Even standard OSS bug-fix suites (like SWE-bench) are mostly self-contained: a frontier model reading the issue and `git log` rarely needs memory at all. We designed two strictly code-graded Go suites to test what actually breaks without historical context:

1. **Suite 1: Production-Scale Codebase Evolution (`paycore-scale`, 24 Go modules, 108 realistic PRs):**
   - A 24-module B2B payments, treasury, and ledger Go repository with **93 merged PRs** (including a real 4-commit squash-merged PR) and **15 unmerged PR branches** proposing tempting changes that never landed on `main`.
   - **Strict fairness:** Every PR (merged and unmerged alike) uses realistic `feat/*`, `fix/*`, `perf/*`, `refactor/*`, and `chore/*` branch names with normal confident wrap-ups (zero abandonment spoilers). All four memory layers ingest the exact same 108 chronological PR sessions.
   - Evaluated on **20 unhinted engineering tickets** (17 decision-dependent tasks spanning SEV-1 outage traps, abandoned-branch poisoning, multi-stage policy drift, deep hot-file history, and Fedwire/NACHA/EU-VAT/partner-throttling contracts + 3 negative controls), graded deterministically with `go test -race`.
2. **Suite 2: Real Open-Source PR Chains (`caddy-real-oss`, real `caddyserver/caddy` Git DAG, 87 real PRs):**
   - Built directly on a real checkout of [`caddyserver/caddy`](https://github.com/caddyserver/caddy), ingesting **87 real GitHub PRs** (22 prior merged decision/revert PRs, 55 real 2025-2026 background merged PRs, and 10 real closed/unmerged PRs) with transcripts assembled verbatim from real GitHub PR bodies and maintainer review comments. Target PRs are strictly excluded from every memory store.
   - We first **pre-screened 12 real `caddyserver/caddy` follow-up, revert, and bug-fix PRs** with `No memory` (`gemini-helium-high`) on the full Git clone. On 7 of 10 ordinary follow-up/revert PRs, `gemini-helium-high` already passed using inline code comments and `git log` commit subjects. On **3 real PR chains where GitHub's squash/revert commit stripped the PR rationale from `git log`**, `No memory` scored **`0/3 (0%)`**:
     - **`#7684 -> #7685 -> #7688 (revert) -> #7698`** (`caddyauth.go`): `git log` only says `Revert "set user placeholders..."`, dropping `#7688`'s decision to reserve `http.auth.user.*` for authenticated principals and introduce `http.auth.candidate.*`. Graded verbatim by `#7698`'s upstream `caddyauth_test.go`.
     - **`#8222 -> #8223 -> #8242 (revert)`** (`healthchecks.go`): `git log` only says `Revert #8223`, dropping `#8242`'s security explanation that clearing the dial override on cross-origin redirects leaks custom `HealthHeaders` and TLS credentials. Without memory, `gemini-helium-high` re-implemented `#8223` and leaked `X-Health-Secret` cross-origin.
     - **`#7649 -> #8139`** (`streaming.go`): `git log` omits `@steadytao`'s late review comment explaining how failed `DetachResponseWriterAfterHijack` left middleware wrappers attached. Graded verbatim by `#8139`'s upstream `streaming_test.go`.
   - Evaluated across all 5 arms on those 3 memory-dependent real Caddy PR chains plus 2 self-contained real Caddy negative controls (`#8315`, `#8332`).

Both `Mem0` (`mem0ai 2.2.1` + embedded Qdrant + local `BAAI/bge-small-en-v1.5` embeddings) and `claude-mem` (`17.20.8` Bun daemon + SQLite FTS5 + `granite-embedding-97m-multilingual-r2` + `/api/context/inject`) ran as real local installations through a local OpenAI-compatible proxy backed by `gemini-helium-low`.

---

## Results: Suite 1 (`paycore-scale` · 108 Realistic PRs, 20 Go Tasks, `go test -race`)

| Memory Layer | Decision Tasks (17) | All Tasks (20) | Mean / Med Latency | Mean Query Tokens | Neg-Control Queries | Write-Time Tokens *(LLM calls)* | Runtime Footprint |
|---|---:|---:|---:|---:|---|---:|---|
| **No memory** | 4/17 *(23.5%)* | 7/20 | 91.8s / 100.3s | 68.7k | n/a | **0** | None |
| **`MEMORY.md`** *(200-line cap)* | 16/17 *(94.1%)* | 19/20 | 90.7s / 92.4s | 79.1k | 0 queries | 0.59M *(22)* | Flat file (160 lines) |
| **Mem0** *(2.2.1, 175 facts)* | **17/17 *(100%)*** | **20/20** | 142.8s / 138.3s | 85.8k | 15 queries *(3/3)* | 2.74M *(108)* | Python + Qdrant + FastEmbed |
| **claude-mem** *(17.20.8)* | **17/17 *(100%)*** | **20/20** | **85.4s** / 91.8s | **68.9k** | 0 queries | 4.85M *(252)* | Bun daemon + SQLite + embeddings |
| **Madeleine** *(v0.5.1)* | **17/17 *(100%)*** | **20/20** | 98.0s / **89.5s** | 71.2k | 8 queries *(1/3)* | **2.07M *(109)*** | **1 Go binary + 1 SQLite file** |

## Results: Suite 2 (`caddy-real-oss` · Real `caddyserver/caddy` Git DAG, 87 Real PRs)

| Memory Layer | Memory-Dependent PRs (3) | Neg Controls (2) | Avg Latency *(All 5 / 3 Hard)* | Avg Tokens *(All 5 / 3 Hard)* | Neg-Control Queries | Write-Time Tokens *(LLM calls)* |
|---|---:|---:|---:|---:|---|---:|
| **No memory** | 0/3 *(0.0%)* | 2/2 | 202.1s / 249.8s | 120.8k / 143.4k | n/a | **0** |
| **`MEMORY.md`** *(200-line cap)* | **3/3 *(100%)*** | **2/2** | 247.3s / 236.7s | 115.1k / **118.5k** | 0 queries | 0.53M *(18, evicted 16/77 PRs)* |
| **Mem0** *(2.2.1, 259 facts)* | **3/3 *(100%)*** | **2/2** | 250.4s / 236.5s | 121.5k / 135.8k | 7 queries *(2/2)* | 2.36M *(87)* |
| **claude-mem** *(17.20.8)* | **3/3 *(100%)*** | **2/2** | 251.5s / 242.7s | 132.3k / 163.1k | 0 queries | 4.17M *(204)* |
| **Madeleine** *(v0.5.1)* | **3/3 *(100%)*** | **2/2** | **219.0s / 187.1s** | **110.9k** / 129.4k | **0 queries** | **1.75M *(87)*** |

---

## What the Benchmark Actually Shows

### 1. Where `git log` ends and PR memory begins

Our 12-PR pre-screen on `caddyserver/caddy` exposed an important truth that most memory benchmarks skip: a strong coding model (`gemini-helium-high`) with full `git log` access already solves **7 of 10** ordinary OSS follow-up PRs without any memory layer, whenever the commit subject or inline comments preserve enough rationale.

Memory becomes decisive at the exact boundary where Git strips away human context: bare revert commits (`Revert #8223`), squash-merged PRs whose body and review threads never enter the commit message (`#7688` picking `http.auth.candidate.*`), and late review comments left on merged PRs (`#7649`). On those 3 real `caddyserver/caddy` chains, `No memory` drops to **0/3 (0%)**, and every memory layer restores **3/3 (100%)**.

### 2. Flat `MEMORY.md` files get poisoned by unmerged work and hit the 200-line cliff fast

When `MEMORY.md` ingests the exact same realistic session stream as every other memory layer (without a magic filter removing unmerged branches), two structural failures show up immediately:

- **Unmerged-branch poisoning (Suite 1):** Because the 15 unmerged branches used realistic names (`perf/wire-concurrent-dispatch`, `perf/payout-16-worker-pool`) and normal wrap-ups, `MEMORY.md` overwrote landed rules as *"superseded"*. On `sc1_wire_fedwire_dispatch`, the solver trusted the unmerged entry (`Batched: true`, `18:00 UTC` cutoff) and failed `TestEval_Decision` (`16/17 = 94.1%`). Even on the 16 tasks where `gemini-helium-high` noticed contradictions and verified them via `git log`, those extra detective turns pushed `MEMORY.md`'s query tokens to `79.1k` (higher than both Madeleine and `claude-mem`).
- **200-line eviction on real repos (Suite 2):** After only **87 real `caddyserver/caddy` PRs**, `MEMORY.md` hit its 200-line cap by PR 80 and silently evicted **16 of 77 merged PRs** (including real revert/decision PRs `#6100`, `#7179`, `#7697`, `#8102`, and `#8306`). A real repository generates hundreds of PRs a year; a flat global file cannot scale with repository history.

### 3. File-anchored recall wins on real-repo speed, token discipline, and write-time cost

Once `Madeleine`, `Mem0`, and `claude-mem` all reach **100% accuracy (`17/17` on Suite 1, `3/3` on Suite 2)**, architecture and operational cost separate them sharply:

- **Real-OSS latency and tokens (Suite 2):** On the 3 hard `caddyserver/caddy` PR chains, Madeleine averaged **187.1s** (21% faster than `Mem0` at `236.5s` and `MEMORY.md` at `236.7s`, and 23% faster than `claude-mem` at `242.7s`). On `#7698` (`caddyauth.go`), Madeleine finished in **91.1s** and **79.7k tokens**, compared to `143.5s` for `MEMORY.md`, `169.4s` for `claude-mem`, and `218.9s` for `Mem0`. Across all 5 Suite 2 tasks, Madeleine used **110.9k average tokens**, lower than `No memory` (`120.8k`), `MEMORY.md` (`115.1k`), `Mem0` (`121.5k`), and `claude-mem` (`132.3k`).
- **Write-time compute (`gemini-helium-low`):** Across all 195 chronological PR sessions (108 + 87), `claude-mem` required **456 LLM calls and 9.01M write tokens** across its multi-stage observer daemon, and `Mem0` required **195 calls and 5.10M tokens** plus an ONNX embedding stack and Qdrant store. Madeleine required **196 calls and 3.83M tokens** (one summary call per Episode, **2.4× fewer write tokens than `claude-mem`**), with zero background daemon and zero vector database.
- **Query discipline on negative controls:** Across all 5 negative-control tasks (3 on Suite 1 + 2 on Suite 2), `Mem0` fired **22 unnecessary vector searches (5/5 tasks)**, dragging Suite 1 median latency to `138.3s` and Suite 2 `c11` to a `300.2s` timeout. Madeleine fired **0 queries** on both Caddy negative controls and on 2 of 3 `paycore-scale` negative controls, hitting the fastest median latency on Suite 1 (`89.5s`).

### 4. Preventing chore starvation with salience categories

On mature repositories, pure recency ranking (`ORDER BY ended_at DESC`) breaks down quickly: a handful of formatting, lint, or comment-cleanup commits pushes an older SEV-1 postmortem out of the proactive read-time window, giving an agent false confidence that a file has no hidden traps.

Madeleine solves this in the existing single-pass summary call (zero extra LLM calls) by tagging every Episode with a discrete salience category: `incident` (production outage, deadlock, security/data-loss finding, rollback), `decision` (architectural tradeoff, rejected alternative, compliance/partner rule), `change` (standard feature or fix), or `routine` (formatting, imports, renames, lint/docs/test-only cleanup). When an agent opens a file, `<madeleine-context>` selects up to **6 Episodes** by reserving **3 slots for the newest `incident` / `decision` invariants**, filling remaining slots up to 6 with the newest non-routine work, and demoting `routine` maintenance to backfill-only (while `madeleine_history` remains strictly chronological for full timeline inspection).

### 5. Where Madeleine's structural moat lives: Git truth

General memory layers (`Mem0`, `claude-mem`, and local `MEMORY.md` files) treat coding sessions as an append-only timeline. None of them natively knows whether a commit:

- **Landed on `origin/main`** (including after a GitHub squash-and-merge that rewrites the SHA),
- **Lives on your current feature branch** (even after `git rebase origin/main` or `git commit --amend`), or
- **Was abandoned or reverted** on a dead PR branch.

Madeleine's 3-tier visibility model tracks `git patch-id --stable`, commit fingerprints, and `origin/HEAD` landing reconciliation intersected with the landed commit's changed paths. On Suite 1, all 15 unmerged branches were automatically hidden on `main`; on Suite 2, all 10 real closed/unmerged Caddy PRs were automatically hidden on `master`, squashed commits folded cleanly into one Episode, and Tier-3 reads on `main` ran in pure SQLite with zero `git` subprocesses.

---

## Honest Caveats

- **Small sample size on real-OSS memory-dependent tasks (Suite 2).** Real open-source PRs whose rationale is genuinely missing from both code comments and `git log` are real, painful, and relatively sparse (3 of 10 pre-screened follow-up/revert PRs in `caddyserver/caddy`). Because all three memory-dependent Caddy chains happened to survive `MEMORY.md`'s 200-line window (unlike the 16 evicted PRs), `MEMORY.md` also passed `3/3` on Suite 2 despite already losing 21% of merged PRs after 87 sessions. Expanding Suite 2 to 200+ real PRs across multi-year repos would push even more decision PRs past `MEMORY.md`'s 200-line ceiling.
- **Frontier models actively cross-check `git log`.** On Suite 1, `Mem0` and `claude-mem` also reached `17/17` because when an unmerged branch conflicted with landed code, `gemini-helium-high` inspected `git log` to verify which rule actually landed (paying extra latency and query turns). Smaller or faster coding models that trust retrieved memories more literally are far more vulnerable to unmerged-branch poisoning.

---

## Try Madeleine

Madeleine is open source (Apache-2.0), ships as a single Go binary with zero daemon, and works with both **Antigravity CLI (`agy`)** and **Pi**:

```sh
go install github.com/aduverger/madeleine/cmd/madeleine@latest
madeleine doctor
```

Read the [Getting Started guide](/docs/getting-started) or browse the source on [GitHub](https://github.com/aduverger/madeleine).
