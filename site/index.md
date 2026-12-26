---
layout: home

hero:
  name: Madeleine
  text: The codebase is the memory index.
  tagline: Local-first historical context for coding agents, attached to the exact files they read, grounded in Git history, with zero daemon and zero vector database.
  image:
    src: /madeleine-logo.png
    alt: Madeleine logo
  actions:
    - theme: brand
      text: Get Started
      link: /docs/getting-started
    - theme: alt
      text: Read the Benchmark Blog
      link: /blog/the-codebase-is-the-memory-index
    - theme: alt
      text: GitHub
      link: https://github.com/aduverger/madeleine

features:
  - title: Proactive Recall on File Read
    details: When an agent opens a file, Madeleine injects up to 6 salience-ranked L1 summaries explaining WHY previous changes happened, with no manual search query required.
  - title: Git-Native 3-Tier Visibility
    details: Abandoned branches and reverted edits never leak into main. Commits survive git rebase, amend, and GitHub squash-merges automatically.
  - title: Lossless Progressive Disclosure
    details: Read-time L1 summaries stay compact, while L2 implementation briefs, chronological history, and FTS5-indexed verbatim transcripts preserve every exact detail.
  - title: One Go Binary, One SQLite File
    details: No background daemon, no Docker container, no embeddings server. Native adapters for Antigravity CLI (agy) and Pi share the same local store.
---

## Quick Install

```sh
# 1. Install the standalone Go binary
go install github.com/aduverger/madeleine/cmd/madeleine@latest
madeleine doctor

# 2. Install your harness adapter
# For Pi:
pi install npm:@aduverger/pi-madeleine

# For Antigravity CLI (agy):
git clone https://github.com/aduverger/madeleine.git
agy plugin install ./madeleine/harnesses/agy
```

> *In Marcel Proust's In Search of Lost Time, involuntary memory is triggered by a single sensory cue: the taste of a madeleine dipped in tea. For a coding agent, opening a file is that cue.*
