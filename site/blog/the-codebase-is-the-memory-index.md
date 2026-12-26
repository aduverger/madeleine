<div class="blog-back">

[← All Articles](/blog/)

</div>

# The Codebase Is the Memory Index

<div class="blog-meta">December 26, 2026 · Benchmarking Madeleine v0.5.1 vs. Mem0, claude-mem, and MEMORY.md</div>

Most agent memory systems start from the same assumption: treat past conversations like a pile of documents, extract atomic facts or embeddings into a vector database, and hope the agent searches for the right keywords before making a mistake.

For coding agents, that assumption is backwards.

A coding agent does not wander in the dark; it navigates a **Git repository**. Every time it opens `payout.go` or `src/commands/index.rs`, it has already told you the exact scope it cares about. Git already records *what* changed and *when*. The only missing piece is **why**: the SEV-1 postmortem behind a weird concurrency cap, the compliance ruling forbidding in-place invoice edits, or the benchmark verdict that ruled out an obvious refactor three months ago.

That is the bet behind **[Madeleine](/)**: **the codebase itself is the memory index.** One Go binary, one local SQLite file, zero background daemon, zero vector database, and lossless verbatim transcripts underneath compact file-anchored summaries.

To test that bet rigorously (and see where each memory architecture breaks), we ran **220 real coding-agent evaluations** comparing **Madeleine (`v0.5.1`)** head-to-head against **Mem0 (`2.2.1`)**, **claude-mem (`17.20.8`)**, a 200-line **`MEMORY.md`**, and **No memory** across two challenging software-engineering suites. Every single run (every solver, write-time summarizer, third-party observer/extractor, and blind grader) used **`gemini-helium-high`**.

---

## Two Suites Built Around Real Engineering History

Most memory benchmarks test conversational trivia (*"What is the user's favorite coffee?"*). Coding agents fail in much harder ways, so we evaluated two complementary workloads where reading the current code alone is not enough:

1. **Suite 1: External Real-World Coding Sessions ([`huggingface/recall-eval`](https://huggingface.co/datasets/huggingface/recall-eval) · `funes-memory`):**
   - An unmodified external Hugging Face benchmark of **139 real coding-agent sessions** (94 Claude Code, 38 Codex, 7 Pi; **38,703 messages**) from the real development of [`huggingface/funes`](https://github.com/huggingface/funes).
   - Evaluated inside a real checkout of `huggingface/funes` on a deterministic stratified sample (`seed=42`) of **24 questions**: 8 `decision` (architectural choices), 8 `investigation` (debugging root causes), and 8 `verdict` (benchmark and experiment outcomes), graded blindly against Hugging Face's official gold quotes and session messages.
2. **Suite 2: Production-Scale Codebase Evolution (`paycore-scale`, 24 Go modules, 108 sessions):**
   - A 24-module B2B payments and ledger Go repository with **93 landed sessions** (including a real 4-commit squash-merged PR) plus **15 newer abandoned/reverted branches** proposing tempting changes that never merged to `main`.
   - Evaluated on **20 unhinted engineering tickets** (17 decision-dependent tasks spanning SEV-1 outage traps, abandoned-branch poisoning, multi-stage policy drift, deep hot-file history, Fedwire/NACHA/EU-VAT/partner-throttling contracts + 3 negative controls), graded deterministically with `go test -race`.

Both `Mem0` (`mem0ai 2.2.1` + embedded Qdrant + local `BAAI/bge-small-en-v1.5` embeddings) and `claude-mem` (`17.20.8` Bun daemon + SQLite FTS5 + `granite-embedding-97m-multilingual-r2` + `/api/context/inject`) ran as real local installations through a local OpenAI-compatible proxy backed by `gemini-helium-high`.

---

## Results: Suite 1 (`huggingface/recall-eval` · 139 Real Sessions)

| Memory Layer | Resolved (24) | Decision (8) | Investigation (8) | Verdict (8) | Mean / Med Latency | Mean Query Tokens | Write-Time Tokens *(LLM calls)* |
|---|---:|---:|---:|---:|---:|---:|---:|
| **No memory** | 2/24 *(8.3%)* | 1/8 | 1/8 | 0/8 | 69.9s / 66.0s | 91.1k | **0** |
| **`MEMORY.md`** *(200-line cap)* | 8/24 *(33.3%)* | 2/8 | 2/8 | 4/8 | 69.5s / 58.2s | 92.7k | 752k *(18)* |
| **Mem0** *(2.2.1)* | 11/24 *(45.8%)* | 3/8 | 4/8 | 4/8 | 96.0s / 70.6s | 90.1k | 4.40M *(138)* |
| **claude-mem** *(17.20.8)* | 11/24 *(45.8%)* | 3/8 | 4/8 | 4/8 | 83.9s / 78.4s | 87.7k | 7.93M *(346)* |
| **Madeleine** *(v0.5.1)* | **22/24 *(91.7%)*** | **6/8** | **8/8** | **8/8** | **37.7s / 36.4s** | **72.2k** | **4.10M *(139)*** |

## Results: Suite 2 (`paycore-scale` · 24 Modules, 108 Sessions, `go test -race`)

| Memory Layer | Decision Tasks (17) | All Tasks (20) | Mean / Med Latency | Mean Query Tokens | Neg-Control Queries | Write-Time Tokens *(LLM calls)* | Runtime Footprint |
|---|---:|---:|---:|---:|---|---:|---|
| **No memory** | 2/17 *(11.8%)* | 4/20 | 118.6s / 120.6s | 71.8k | n/a | **0** | None |
| **Mem0** *(2.2.1)* | **17/17 *(100%)*** | **20/20** | 99.5s / 99.3s | 81.8k | 15 queries *(3/3)* | 2.84M *(108)* | Python + Qdrant + FastEmbed |
| **claude-mem** *(17.20.8)* | **17/17 *(100%)*** | **20/20** | 105.3s / 91.6s | 73.5k | 0 queries | 5.61M *(284)* | Bun daemon + SQLite + local embeddings |
| **Madeleine** *(v0.5.1)* | **17/17 *(100%)*** | **20/20** | **73.4s / 71.5s** | **70.1k** | 8 queries *(1/3)* | **2.00M *(109)*** | **1 Go binary + 1 SQLite file** |
| *`MEMORY.md` (186 lines, landed only)* | *17/17 (100%)* | *20/20* | *68.3s / 66.1s* | *64.0k* | *0 queries* | *543k (19)* | *Flat file (21.2 KB, 200-line cap)* |

---

## What the Benchmark Actually Shows

### 1. Lossy compression breaks on real coding sessions; lossless progressive disclosure holds up

Look at Suite 1 (`huggingface/recall-eval`), where history comes from 139 real, unscripted developer sessions (38,703 messages) rather than pre-distilled bullet points:

- **No memory** scores **2/24 (8.3%)**: real engineering verdicts, benchmark comparisons, and debugging root causes do not live in the current source tree.
- **`MEMORY.md`** collapses to **8/24 (33.3%)**, even after packing **37.8 KB** of dense bullets into 124 lines under the 200-line cap. A flat summary file simply cannot retain exact numbers, stack-overflow causes, and design tradeoffs across months of real sessions.
- **Mem0 (`45.8%`, 905 Qdrant facts)** and **claude-mem (`45.8%`, 289 observations + 135 summaries)** both lose critical details during write-time compression. When an engineer asks *"On a Mac, how did the LTO variants compare for funes's release build?"* or *"In the ShareGPT test for issue #144, what brought Chinese recall above English?"*, an atomic fact or observation card rarely keeps the exact table, commit hash, or edge-case trigger.
- **Madeleine scores 22/24 (91.7%)** (including **8/8** on investigations and **8/8** on verdicts), **2.2× faster than claude-mem** (`37.7s` vs `83.9s`), **2.5× faster than Mem0** (`96.0s`), and with the **lowest query tokens (`72.2k`)** of every arm. Because Madeleine stores the sanitized verbatim transcript in SQLite FTS5 beneath compact L1/L2 summaries, the agent can drill straight into exact original turns with `madeleine_search` and `madeleine_transcript` instead of guessing or burning turns grepping the repo. Even on Madeleine's only two misses (`q117` and `q045`), it located the exact gold session.

### 2. Proactive file-anchored recall cuts latency and write-time cost on active coding tasks

On Suite 2 (`paycore-scale`), `No memory` solves just **2/17 (11.8%)** decision tasks (writing working Go code that violates hidden bank, NACHA, EU VAT, or outage invariants), while all memory layers reach **17/17 (100%)** with `gemini-helium-high`. Once accuracy is matched, operational cost decides whether a memory layer is practical day-to-day:

- **Latency:** Madeleine finishes tasks in **73.4s** mean (`71.5s` median): **26% faster than Mem0 (`99.5s`)**, **30% faster than claude-mem (`105.3s`)**, and **38% faster than No memory (`118.6s`)** (because agents without memory spend extra turns exploring the codebase trying to infer missing policy rules).
- **Write-time compute:** Across both suites combined (247 sessions), `claude-mem` required **630 LLM calls and 13.54M write tokens** across its multi-stage observer hooks, and `Mem0` required **246 calls and 7.24M tokens**. Madeleine required **248 calls and 6.10M tokens** (one summary call per Episode, **2.2× fewer write tokens than claude-mem** overall and **2.8× fewer on Suite 2**), with zero background daemon or embedding model.
- **Query discipline:** On Suite 2's three negative-control tasks, Mem0 fired **15 unnecessary vector searches (3/3 tasks)**, driving its query tokens up to `81.8k`. Madeleine fired `0` queries on two of three negative controls and checked `PlanPayout` on the third only because the prompt explicitly referenced `PlanPayout` in a file carrying rail-downgrade history.

### 3. Preventing chore starvation with salience categories

On mature repositories, pure recency ranking (`ORDER BY ended_at DESC`) breaks down quickly: a handful of formatting, lint, or comment-cleanup commits pushes an older SEV-1 postmortem out of the proactive read-time window, giving an agent false confidence that a file has no hidden traps.

Madeleine solves this in the existing single-pass summary call (zero extra LLM calls) by tagging every Episode with a discrete salience category: `incident` (production outage, deadlock, security/data-loss finding, rollback), `decision` (architectural tradeoff, rejected alternative, compliance/partner rule), `change` (standard feature or fix), or `routine` (formatting, imports, renames, lint/docs/test-only cleanup). When an agent opens a file, `<madeleine-context>` selects up to **6 Episodes** by reserving **3 slots for the newest `incident` / `decision` invariants**, filling remaining slots up to 6 with the newest non-routine work, and demoting `routine` maintenance to backfill-only (while `madeleine_history` remains strictly chronological for full timeline inspection).

### 4. Where Madeleine's structural moat lives: Git truth

General memory layers (`Mem0`, `claude-mem`, and local `MEMORY.md` files) treat coding sessions as an append-only timeline. None of them natively knows whether a commit:

- **Landed on `origin/main`** (including after a GitHub squash-and-merge that rewrites the SHA),
- **Lives on your current feature branch** (even after `git rebase origin/main` or `git commit --amend`), or
- **Was abandoned or reverted** on a dead experiment branch.

Madeleine's 3-tier visibility model tracks `git patch-id --stable`, commit fingerprints, and `origin/HEAD` landing reconciliation intersected with the landed commit's changed paths. Reverted edits never become landed memory, squashed PR commits fold into one clean Episode, and Tier-3 reads on `main` run in pure SQLite with zero `git` subprocesses.

---

## Honest Caveats

- **A clean, landed-only `MEMORY.md` still works on compact synthetic rulebooks.** In Suite 2, when `MEMORY.md` was given only the 93 landed sessions (excluding the 15 abandoned branches) and allowed to pack 21.2 KB across 186 lines, it matched `17/17` at `68.3s`. The contrast with Suite 1 (`8/24 = 33.3%` on 139 real sessions) shows the exact boundary: static summary files work only while every important rule fits into ~200 lines and stays cleanly curated to `main`.
- **Single-pass summarization still costs ~25–30k tokens per large session on `gemini-helium-high`.** In daily production use, Madeleine defaults to `gemini-helium-low` (`MADELEINE_SUMMARY_MODEL`) in a detached background process so session-end latency stays ~20 ms and write costs drop dramatically compared to running a high-reasoning model on every summary.

---

## Try Madeleine

Madeleine is open source (Apache-2.0), ships as a single Go binary with zero daemon, and works with both **Antigravity CLI (`agy`)** and **Pi**:

```sh
go install github.com/aduverger/madeleine/cmd/madeleine@latest
madeleine doctor
```

Read the [Getting Started guide](/docs/getting-started) or browse the source on [GitHub](https://github.com/aduverger/madeleine).
