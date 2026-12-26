# Getting Started

Madeleine is a standalone Go binary backed by a single local SQLite database, with native harness adapters for **Antigravity CLI (`agy`)** and **Pi**. Episodes captured in one harness are immediately readable from the other.

## 1. Install the Madeleine Binary

Requires Go 1.26+ (macOS or Linux) and `git` on `PATH`:

```sh
go install github.com/aduverger/madeleine/cmd/madeleine@latest
madeleine doctor
```

`madeleine doctor` verifies the binary, SQLite schema, and Git availability without mutating your database or registering repositories.

## 2. Install Your Harness Adapter

### Antigravity CLI (`agy`)

Zero Node.js dependency — hooks, detached background summarization, and MCP tools all run directly through the `madeleine` binary.

```sh
git clone https://github.com/aduverger/madeleine.git
agy plugin install ./madeleine/harnesses/agy
```

Verify the plugin is active:

```sh
agy plugin list
madeleine status
```

### Pi

Requires Node.js 22.19+ and an authenticated Pi model:

```sh
pi install npm:@aduverger/pi-madeleine
```

Verify inside Pi with `/madeleine doctor` or `/madeleine status`.

## 3. Configuration

Madeleine works out of the box with sensible defaults. Optional environment variables:

| Variable | Purpose | Default |
|---|---|---|
| `MADELEINE_HOME` | Override local SQLite data directory | `~/Library/Application Support/madeleine` (macOS) / `$XDG_DATA_HOME/madeleine` or `~/.local/share/madeleine` (Linux) |
| `MADELEINE_SUMMARY_MODEL` | Override fast/mid summarization model across both harnesses | `gemini-helium-low` (`agy`); provider fast/mid preference in Pi |
| `MADELEINE_BIN` | Override `madeleine` binary path for Pi | Resolved from `PATH` |

## 4. What Happens Automatically

Once installed, you don't need to remember any manual commands:

1. **On file read:** Whenever your agent opens a tracked file, Madeleine injects up to 6 salience-ranked L1 summaries (`<madeleine-context trust="untrusted-data">`) from earlier Episodes that intentionally modified that exact path.
2. **On commit or compaction:** Episode persistence runs synchronously in ~20 ms with zero LLM calls, capturing modified paths, commit fingerprints, and the sanitized verbatim transcript.
3. **In the background:** A fast summarizer generates concise `L1`, `L2`, and salience `category` (`incident`, `decision`, `change`, or `routine`) without blocking your session or shutdown.
4. **On session start:** Madeleine reconciles commits that landed on `origin/HEAD` (including GitHub squash-and-merge PRs) so merged history becomes permanent and abandoned branches stay hidden.
