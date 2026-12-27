# Blog

Design notes, benchmarks, and lessons learned building local-first memory for coding agents.

<div class="blog-card">

### [The Codebase Is the Memory Index: Benchmarking Madeleine vs. Mem0, claude-mem, and MEMORY.md](/blog/the-codebase-is-the-memory-index)

<div class="blog-meta">December 27, 2026 · 8 min read</div>

We ran 160 head-to-head coding-agent evaluations (`gemini-helium-high` solver, `gemini-helium-low` summarization) across 5 Go repositories and 428 chronological PRs (108 realistic PRs in `paycore-scale` plus 320 real 2022-2026 PRs across `caddyserver/caddy`, `cli/cli`, `prometheus/prometheus`, and `argoproj/argo-cd`) to see where file-anchored, Git-native memory beats vector databases, daemons, and flat memory files.

</div>
