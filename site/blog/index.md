# Blog

Design notes, benchmarks, and lessons learned building local-first memory for coding agents.

<div class="blog-card">

### [The Codebase Is the Memory Index: Benchmarking Madeleine vs. Mem0, claude-mem, and MEMORY.md](/blog/the-codebase-is-the-memory-index)

<div class="blog-meta">December 26, 2026 · 7 min read</div>

We ran 125 head-to-head coding-agent evaluations (`gemini-helium-high` solver, `gemini-helium-low` summarization) across a 24-module production-scale Go codebase (108 realistic PRs) and real `caddyserver/caddy` PR chains (87 real GitHub PRs) to see where file-anchored, Git-native memory beats vector databases, daemons, and flat memory files.

</div>
