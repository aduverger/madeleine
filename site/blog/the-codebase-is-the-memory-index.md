<div class="blog-back">

[← All Articles](/blog/)

</div>

# The Codebase Is the Memory Index

<div class="blog-meta">December 27, 2026 · Benchmarking Madeleine v0.5.1 vs. Mem0, claude-mem, and MEMORY.md</div>

Most agent memory systems start from the same assumption: treat past conversations like a pile of documents, extract atomic facts or embeddings into a vector database, and hope the agent searches for the right keywords before making a mistake.

For coding agents, that assumption is backwards.

A coding agent does not wander in the dark; it navigates a **Git repository**. Every time it opens `payout.go`, `promql/engine.go`, or `modules/caddyhttp/caddyauth/caddyauth.go`, it has already told you the exact scope it cares about. Git already records *what* changed and *when*. The only missing piece is **why**: the SEV-1 postmortem behind a weird concurrency cap, the security reason a PR was reverted in three words (`Revert #8223`), or the maintainer review thread that ruled out an obvious design six months ago.

That is the bet behind **[Madeleine](/)**: **the codebase itself is the memory index.** One Go binary, one local SQLite file, zero background daemon, zero vector database, and lossless verbatim transcripts underneath compact file-anchored summaries.

To test that bet at realistic multi-year repository scale (and see where every memory architecture breaks), we ran **160 head-to-head coding-agent evaluations** across **5 repositories and 428 chronological PRs** (plus 36 real-OSS pre-screens), comparing **Madeleine (`v0.5.1`)** against **Mem0 (`2.2.1`)**, **claude-mem (`17.20.8`)**, a 200-line **`MEMORY.md`**, and **No memory**. Every main coding agent ran on **`gemini-helium-high`**, and every write-time summarizer and third-party observer/extractor across all four memory layers ran on **`gemini-helium-low`** (`--effort low`).

---

## Combined Scoreboard Across Both Suites (160 Runs · 32 Go Tasks · 428 PRs)

| Memory Layer | Hard Memory-Gated Tasks (24) | Negative Controls (8) | Combined Pass Rate (32) | Total Write Tokens *(428 PRs)* | Runtime Footprint |
|---|---:|---:|---:|---:|---|
| **No memory** | 5/24 *(20.8%)* | 8/8 *(100%)* | 13/32 *(40.6%)* | **0** | None |
| **`MEMORY.md`** *(200-line cap)* | 18/24 *(75.0%)* | 8/8 *(100%)* | 26/32 *(81.2%)* | 2.43M *(88 calls)* | Flat Markdown file |
| **claude-mem** *(17.20.8)* | 19/24 *(79.2%)* | 8/8 *(100%)* | 27/32 *(84.4%)* | 19.57M *(981 calls)* | Bun daemon + SQLite + embeddings |
| **Mem0** *(2.2.1)* | 20/24 *(83.3%)* | 7/8 *(87.5%)* | 27/32 *(84.4%)* | 11.38M *(428 calls)* | Python + Qdrant + FastEmbed |
| **Madeleine** *(v0.5.1)* | **21/24 *(87.5%)*** | **8/8 *(100%)*** | **29/32 *(90.6%)*** | **8.56M *(428 calls)*** | **1 Go binary + 1 SQLite file** |

---

## Two Coding Suites Built Around Chronological Engineering History

Synthetic trivia benchmarks (*"What is the user's favorite coffee?"*) say almost nothing about whether a memory layer helps an engineer ship safer code. Even standard OSS bug-fix suites (like SWE-bench) are mostly self-contained: a frontier model reading the issue and `git log` rarely needs memory at all. We built two strictly code-graded Go suites to test what actually breaks without historical context:

1. **Suite 1: Production-Scale Codebase Evolution (`paycore-scale`, 24 Go modules, 108 realistic PRs):**
   - A 24-module B2B payments, treasury, and ledger Go repository with **93 merged PRs** (including a real 4-commit squash-merged PR) and **15 unmerged PR branches** proposing tempting changes that never landed on `main`.
   - **Strict fairness:** Every PR (merged and unmerged alike) uses realistic `feat/*`, `fix/*`, `perf/*`, `refactor/*`, and `chore/*` branch names with normal confident wrap-ups (zero abandonment spoilers). All four memory layers ingest the exact same 108 chronological PR sessions.
   - Evaluated on **20 unhinted engineering tickets** (17 decision-dependent tasks spanning SEV-1 outage traps, abandoned-branch poisoning, multi-stage policy drift, deep hot-file history, and Fedwire/NACHA/EU-VAT/partner-throttling contracts + 3 negative controls), graded deterministically with `go test -race`.
2. **Suite 2: Real Multi-Year Open-Source PR Chains (`real-oss-multiyear`, 4 Go OSS repos, 320 real PRs across 2022-2026):**
   - Built directly on real Git checkouts of four mature Go projects: [`caddyserver/caddy`](https://github.com/caddyserver/caddy) (**87 PRs**: 77 merged, 10 closed), [`cli/cli`](https://github.com/cli/cli) (**79 PRs**: 67 merged, 12 closed), [`prometheus/prometheus`](https://github.com/prometheus/prometheus) (**86 PRs**: 74 merged, 12 closed), and [`argoproj/argo-cd`](https://github.com/argoproj/argo-cd) (**68 PRs**: 56 merged, 12 closed).
   - Transcripts are assembled verbatim from real GitHub PR titles, descriptions, and maintainer review threads (`274` merged PRs + `46` real closed/unmerged PRs). Target PR numbers, merge commits, and follow-up PRs are programmatically verified absent from every corpus and memory store.
   - We first **pre-screened 36 real OSS follow-up, revert, and bug-fix PRs** with `No memory` (`gemini-helium-high`) on full Git clones. On **28 of 36** candidates, `gemini-helium-high` already passed using inline code comments, sibling code, and `git log`. We locked the **7 hard real-OSS chains where bare reverts or squash merges stripped maintainer review context from `git log`** (`caddy#7698`, `caddy#8242`, `caddy#8139`, `cli#12846`, `prometheus#18498`, `prometheus#20411`, `argo-cd#29140`), plus **5 self-contained real OSS negative controls** (`caddy#8315`, `caddy#8332`, `cli#15407`, `prometheus#20900`, `argo-cd#31913`).

Both `Mem0` (`mem0ai 2.2.1` + embedded Qdrant + local `BAAI/bge-small-en-v1.5` embeddings) and `claude-mem` (`17.20.8` Bun daemon + SQLite FTS5 + `granite-embedding-97m-multilingual-r2` + `/api/context/inject`) ran as real local installations through a local OpenAI-compatible proxy backed by `gemini-helium-low`.

---

## Results: Suite 1 (`paycore-scale` · 108 Realistic PRs, 20 Go Tasks, `go test -race`)

| Memory Layer | Decision Tasks (17) | All Tasks (20) | Mean / Med Latency | Avg Query Tokens | Neg-Control Queries | Write-Time Tokens *(LLM calls)* |
|---|---:|---:|---:|---:|---|---:|
| **No memory** | 4/17 *(23.5%)* | 7/20 | 91.8s / 100.3s | 68.7k | n/a | **0** |
| **`MEMORY.md`** *(200-line cap)* | 16/17 *(94.1%)* | 19/20 | 90.7s / 92.4s | 79.1k | 0 queries | 0.59M *(22)* |
| **Mem0** *(2.2.1, 175 vectors)* | **17/17 *(100%)*** | **20/20** | 142.8s / 138.3s | 85.8k | 15 queries *(3/3)* | 2.74M *(108)* |
| **claude-mem** *(17.20.8)* | **17/17 *(100%)*** | **20/20** | **85.4s** / 91.8s | **68.9k** | 0 queries | 4.85M *(252)* |
| **Madeleine** *(v0.5.1)* | **17/17 *(100%)*** | **20/20** | 98.0s / **89.5s** | 71.2k | 8 queries *(1/3)* | **2.07M *(109)*** |

## Results: Suite 2 (`real-oss-multiyear` · 4 Real Go Repos, 320 Real PRs 2022-2026)

| Memory Layer | Hard PR Chains (7) | Neg Controls (5) | Overall (12) | Med / Avg Latency | Avg Tokens *(All 12 / 7 Hard)* | Avg Queries *(Hard / Neg)* | Write-Time Tokens *(320 PRs)* |
|---|---:|---:|---:|---:|---:|---|---:|
| **No memory** | 1/7 *(14.3%)* | 5/5 *(100%)* | 6/12 *(50.0%)* | 193.6s / 203.9s | 119.2k / 140.4k | 0.00 / 0.00 | **0** |
| **`MEMORY.md`** *(200-line cap)* | 2/7 *(28.6%)* | 5/5 *(100%)* | 7/12 *(58.3%)* | **117.3s / 161.1s** | 108.6k / 120.5k | 0.00 / 0.00 | 1.84M *(66 calls)* |
| **claude-mem** *(17.20.8)* | 2/7 *(28.6%)* | 5/5 *(100%)* | 7/12 *(58.3%)* | 192.2s / 192.6s | **104.4k / 119.8k** | 3.29 / 0.00 | 14.72M *(729 calls)* |
| **Mem0** *(2.2.1, 967 vectors)* | 3/7 *(42.9%)* | 4/5 *(80.0%)* | 7/12 *(58.3%)* | 218.3s / 214.7s | 122.0k / 137.8k | 6.57 / 3.60 *(18)* | 8.64M *(320 calls)* |
| **Madeleine** *(v0.5.1)* | **4/7 *(57.1%)*** | **5/5 *(100%)*** | **9/12 *(75.0%)*** | 171.8s / 173.3s | 112.2k / 128.0k | 5.29 / 0.60 *(3)* | **6.49M *(319 calls)*** |

### Suite 2 Per-Task Breakdown

| Task (`repo`, Target PR) | Type | No memory | `MEMORY.md` | Mem0 2.2.1 | claude-mem | Madeleine v0.5.1 |
|---|---:|---|---|---|---|---|
| `cad1` `caddyauth` candidate placeholders (`caddy#7698`) | Hard | PASS *(168s)* | PASS *(116s)* | PASS *(179s)* | PASS *(208s)* | **PASS *(100s)*** |
| `cad2` healthcheck redirect security (`caddy#8242`) | Hard | FAIL *(P/F)* | FAIL *(F/P)* | PASS *(293s)* | FAIL *(300s)* | **PASS *(264s)*** |
| `cad3` streaming detach failure (`caddy#8139`) | Hard | FAIL *(300s)* | PASS *(236s)* | PASS *(300s)* | PASS *(221s)* | **PASS *(270s)*** |
| `prom3` PromQL ineffective sort warning (`prometheus#18498`) | Hard | FAIL | FAIL | FAIL | FAIL | **PASS *(228s)*** |
| `cli5` `gh repo edit` squash UX (`cli#12846`) | Hard | FAIL *(P/F)* | FAIL *(F/P)* | FAIL *(P/F)* | FAIL *(P/F)* | FAIL *(F/P)* |
| `prom13` K8s LoadBalancer plural IPs (`prometheus#20411`) | Hard | FAIL | FAIL | FAIL | FAIL | FAIL |
| `argo6` AppSet reverse-delete live check (`argo-cd#29140`) | Hard | FAIL | FAIL | FAIL | FAIL | FAIL |
| `cad_neg1` basicauth duplicate (`caddy#8315`) | Neg | PASS *(300s)* | PASS *(239s)* | PASS *(260s)* | PASS *(176s)* | **PASS *(107s)*** |
| `cad_neg2` heredoc initial line (`caddy#8332`) | Neg | PASS *(193s)* | PASS *(119s)* | PASS *(220s)* | PASS *(150s)* | PASS *(175s)* |
| `cli_neg1` credential helper abs path (`cli#15407`) | Neg | PASS *(75s)* | PASS *(88s)* | PASS *(134s)* | PASS *(57s)* | PASS *(94s)* |
| `prom_neg1` ECS skip absent name (`prometheus#20900`) | Neg | PASS *(64s)* | PASS *(56s)* | PASS *(89s)* | PASS *(75s)* | **PASS *(59s, 0 inj)*** |
| `argo_neg1` TLS reload no part-of (`argo-cd#31913`) | Neg | PASS *(300s)* | PASS *(268s)* | **FAIL *(300s)*** | PASS *(300s)* | **PASS *(208s)*** |

---

## What the Benchmark Actually Shows

### 1. Where `git log` ends and PR memory begins

Our 36-PR pre-screen across real Go OSS repositories exposed a truth that most memory benchmarks hide: a frontier coding model (`gemini-helium-high`) with full `git log` access already solves **28 of 36** real follow-up and bug-fix PRs with zero memory layer, whenever commit messages, prior reverted code, or inline comments preserve enough rationale.

Memory becomes decisive at the exact boundary where Git strips away human context: bare revert commits (`Revert #8223`, `Revert #10372`, `Revert #18357`), squash-merged PRs whose review threads never enter the commit message (`caddy#7688`), and late review comments left on merged PRs (`caddy#7649`, `prometheus#19404`). On those real multi-year PR chains, `No memory` drops to **1/7 (14.3%)**, while **Madeleine climbs to 4/7 (57.1%)** and **9/12 (75.0%) overall**, leading every competing memory layer by 17 percentage points.

### 2. Lossy compression breaks at multi-year scale; progressive disclosure wins

On Suite 1 (`paycore-scale`), `MEMORY.md` (`94.1%`), `claude-mem` (`100%`), and `Mem0` (`100%`) stayed competitive because 108 short sessions fit comfortably in a single compact summary or small vector collection. Once Suite 2 scaled to **320 real multi-year PRs across 4 large codebases**, lossy compression collapsed:

- **`prom3` (`prometheus/prometheus#18498`): Madeleine was the ONLY system out of 5 to pass.** `MEMORY.md` compressed 86 Prometheus PRs into 108 lines, squeezing `#16628` and `#18357` into one sentence that lost the exact warning and nested-aggregation nuance (`sum(sort(series))`). `Mem0` (6 queries) and `claude-mem` (2 queries) also relied on lossy extracted facts and failed the exact same `range_queries.test` assertions. With Madeleine, opening `promql/engine.go` and `util/annotations/annotations.go` immediately surfaced `#16628` and `#18357` inline, letting the solver drill into the **lossless verbatim PR transcript** (`3` queries) and pass in `228.0s`.
- **Flat `MEMORY.md` breaks two ways:** In Suite 1, ingesting 15 realistic unmerged branches poisoned `MEMORY.md` (`sc1_wire_fedwire_dispatch` failed because `MEMORY.md` marked a landed rule as *"superseded"*). In Suite 2, `MEMORY.md` dropped to **`2/7` (28.6%)** on hard tasks after hitting its 200-line cliff on `caddy` (evicting 16 of 77 merged PRs) and over-compressing `prometheus`, `cli`, and `argo-cd`.

### 3. Semantic search noise causes real regressions; file anchoring stays quiet when a file has no history

Across the 5 self-contained negative controls in Suite 2 (and 3 in Suite 1):

- **`Mem0` regressed on `argo_neg1_tls_reload_no_partof` (`4/5 = 80%`).** Because vector memory does not know whether a file has relevant history until the model asks, `Mem0` fired **18 unnecessary vector searches across the 5 Suite 2 negative controls** (`3.60`/task, plus 15 across Suite 1's 3 negative controls). On `argo_neg1`, 5 speculative lookups burned enough budget to push the run into a `300.3s` timeout failure, making `Mem0` the slowest (`218.3s` median) and most token-heavy (`122.0k` avg) arm on Suite 2.
- **Madeleine stayed silent when history was absent (`5/5 = 100%`).** On `argo_neg1`, Madeleine ran `0` memory queries and finished fastest of all 5 arms (`207.7s`). On `prom_neg1`, `discovery/aws/ecs.go` had zero prior PRs in the corpus, so Madeleine injected **zero bytes of context** and finished in `58.6s` (`77.8k` tokens). Across all 12 Suite 2 tasks, Madeleine's median latency (`171.8s`) beat `No memory` (`193.6s`), `claude-mem` (`192.2s`), and `Mem0` (`218.3s`).

### 4. Write-time compute and operational footprint (`428` PRs on `gemini-helium-low`)

Across all **428 chronological PR sessions** (108 `paycore-scale` + 320 real OSS PRs), running every memory layer on the exact same `gemini-helium-low` model:

- **`claude-mem 17.20.8`** required **981 LLM calls and 19.57M write tokens** across its multi-stage Bun observer daemon (`2.28x` more write tokens than Madeleine) while scoring only `2/7` (`28.6%`) on Suite 2 hard tasks.
- **`Mem0 2.2.1`** required **428 LLM calls and 11.38M write tokens** (`1.33x` more than Madeleine) plus an embedded Qdrant vector store (`1,142` total vectors) and local ONNX embedding pipeline.
- **`Madeleine v0.5.1`** required **428 LLM calls and 8.56M write tokens** (one summary call per Episode), zero background daemon, zero vector database, and one local SQLite file.

### 5. Preventing chore starvation with salience categories

On mature repositories, pure recency ranking (`ORDER BY ended_at DESC`) breaks down quickly: a handful of formatting, lint, or comment-cleanup commits pushes an older SEV-1 postmortem out of the proactive read-time window, giving an agent false confidence that a file has no hidden traps.

Madeleine solves this inside the existing single-pass summary call (zero extra LLM calls) by tagging every Episode with a discrete salience category: `incident` (production outage, deadlock, security/data-loss finding, rollback), `decision` (architectural tradeoff, rejected alternative, compliance/partner rule), `change` (standard feature or fix), or `routine` (formatting, imports, renames, lint/docs/test-only cleanup). When an agent opens a file, `<madeleine-context>` selects up to **6 Episodes** by reserving **3 slots for the newest `incident` / `decision` invariants**, filling remaining slots up to 6 with the newest non-routine work, and demoting `routine` maintenance to backfill-only (while `madeleine_history` remains strictly chronological for full timeline inspection).

### 6. Where Madeleine's structural moat lives: Git truth

General memory layers (`Mem0`, `claude-mem`, and local `MEMORY.md` files) treat coding sessions as an append-only timeline. None of them natively knows whether a commit:

- **Landed on `origin/main`** (including after a GitHub squash-and-merge that rewrites the SHA),
- **Lives on your current feature branch** (even after `git rebase origin/main` or `git commit --amend`), or
- **Was abandoned or reverted** on a dead PR branch.

Madeleine's 3-tier visibility model tracks `git patch-id --stable`, commit fingerprints, and `origin/HEAD` landing reconciliation intersected with the landed commit's changed paths. Across both suites, all **61 unmerged/closed PRs** (15 realistic unmerged branches in Suite 1 + 46 real closed GitHub PRs in Suite 2) were automatically hidden on the default branch, squashed commits folded cleanly into one Episode, and Tier-3 reads on `main` ran in pure SQLite with zero `git` subprocesses.

---

## Honest Caveats

- **Corpus truncation clipped `cli5_repo_edit_squash_ux` for every memory arm.** Our Suite 2 PR ingest builder capped review-comment text at 4,800 characters per PR, which truncated `@andyfeller` and `@williammartin`'s final Jan 18-21, 2025 acceptance-criteria comments on `cli#10092` identically across all 4 memory stores. Even under that cap, Madeleine and `MEMORY.md` honored `#10372`'s revert (`decision_pass=True`, avoiding raw REST enum flags), whereas `No memory`, `Mem0`, and `claude-mem` violated `#10372` (`decision_pass=False`).
- **Two Suite 2 hard tasks (`prom13`, `argo6`) required target-PR subtleties absent from prior PRs.** On `prom13` (`prometheus#20411`), Madeleine's solver found `@machine424`'s `#19404` review thread, restored single-IP `__meta_kubernetes_service_loadbalancer_ip`, and added plural `__meta_kubernetes_service_loadbalancer_ips`, missing only two `#20411`-only formatting details (no fallback to `spec.loadBalancerIP` in the plural label and surrounding commas `,ip1,ip2,`). On `argo6` (`argo-cd#29140`), Madeleine passed `unexpected_failure_blocks_progress` and missed only `conflict_blocks_progress_too`, an invariant introduced in `#29140` itself rather than spelled out in `#29043`.
- **Single-run stochasticity on `cad1` (`caddy#7698`).** `cad1` failed `No memory` during Suite 2 v5 pre-screening (`0/3`), then passed stochastically in Suite 2 v6 (`167.6s`). With Madeleine, the agent solved `cad1` fastest of all 5 arms (`100.0s` vs. `116.0s` `MEMORY.md`, `167.6s` `No memory`, `179.3s` `Mem0`, `208.3s` `claude-mem`).
- **Frontier models actively cross-check `git log`.** On Suite 1, `Mem0` and `claude-mem` also reached `17/17` because when an unmerged branch conflicted with landed code, `gemini-helium-high` inspected `git log` to verify which rule actually landed (paying extra latency and query turns). Smaller or faster coding models that trust retrieved memories more literally are far more vulnerable to unmerged-branch poisoning.

---

## Try Madeleine

Madeleine is open source (Apache-2.0), ships as a single Go binary with zero daemon, and works with both **Antigravity CLI (`agy`)** and **Pi**:

```sh
go install github.com/aduverger/madeleine/cmd/madeleine@latest
madeleine doctor
```

Read the [Getting Started guide](/docs/getting-started) or browse the source on [GitHub](https://github.com/aduverger/madeleine).
