import { execFile } from "node:child_process";
import { mkdir, mkdtemp, realpath, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";

import { registerMadeleine } from "../../harnesses/pi/index.ts";
import type { MadeleineLifecycle } from "../../harnesses/pi/lifecycle.ts";
import { RPCClient } from "../../harnesses/pi/rpc.ts";

const execFileAsync = promisify(execFile);
const workspaceRoot = fileURLToPath(new URL("../..", import.meta.url));
let compiledBinary = "";
let buildDirectory = "";

beforeAll(async () => {
  buildDirectory = await mkdtemp(join(tmpdir(), "madeleine-e2e-bin-"));
  compiledBinary = join(buildDirectory, "madeleine");
  await execFileAsync("go", ["build", "-o", compiledBinary, "./cmd/madeleine"], {
    cwd: workspaceRoot,
  });
}, 30_000);

afterAll(async () => {
  await rm(buildDirectory, { recursive: true, force: true });
});

type EventHandler = (event: any, ctx: any) => Promise<unknown> | unknown;
type CommandHandler = (argumentsText: string, ctx: any) => Promise<void>;
type Tool = {
  execute(
    toolCallID: string,
    params: any,
    signal: AbortSignal,
    onUpdate: (result: unknown) => void,
    ctx: any,
  ): Promise<any>;
};

class DeterministicModels {
  readonly model = {
    id: "claude-sonnet-4",
    name: "Claude Sonnet 4",
    provider: "anthropic",
    contextWindow: 128_000,
    maxTokens: 8_192,
  };
  readonly prompts: string[] = [];
  private blockNextCall = false;
  private blockedResolve: (() => void) | undefined;
  private releaseResolve: (() => void) | undefined;

  getAvailable() {
    return [this.model];
  }

  hasConfiguredAuth(): boolean {
    return true;
  }

  blockNext(): void {
    this.blockNextCall = true;
  }

  async waitUntilBlocked(): Promise<void> {
    if (!this.blockNextCall && this.releaseResolve) return;
    await new Promise<void>((resolvePromise) => {
      this.blockedResolve = resolvePromise;
    });
  }

  release(): void {
    this.releaseResolve?.();
    this.releaseResolve = undefined;
  }

  async complete(_model: unknown, request: any, options?: { signal?: AbortSignal }): Promise<any> {
    const prompt = request.messages[0].content[0].text as string;
    this.prompts.push(prompt);
    if (this.blockNextCall) {
      this.blockNextCall = false;
      await new Promise<void>((resolvePromise, rejectPromise) => {
        const onAbort = () => rejectPromise(new Error("aborted"));
        if (options?.signal?.aborted) {
          onAbort();
          return;
        }
        options?.signal?.addEventListener("abort", onAbort, { once: true });
        this.releaseResolve = () => {
          options?.signal?.removeEventListener("abort", onAbort);
          resolvePromise();
        };
        this.blockedResolve?.();
        this.blockedResolve = undefined;
      });
    }
    const text = JSON.stringify({
      l1: "Added deterministic backoff guard to survive upstream bursts.",
      l2: "Goal: prevent cascading retries. Rationale: token bucket with jitter keeps latency predictable.",
      category: "change",
    });
    return {
      role: "assistant",
      content: [{ type: "text", text }],
      stopReason: "stop",
      usage: { input: 10, output: 20, cacheRead: 0, cacheWrite: 0, totalTokens: 30 },
      timestamp: Date.now(),
    };
  }
}

class FakePiRuntime {
  readonly handlers = new Map<string, EventHandler[]>();
  readonly commands = new Map<string, CommandHandler>();
  readonly tools = new Map<string, Tool>();
  readonly notifications: Array<{ message: string; level: string }> = [];
  readonly entries: any[] = [];
  readonly ctx: any;
  readonly lifecycle: MadeleineLifecycle;
  leaf: string | null = null;
  private nextEntry = 1;

  constructor(
    readonly cwd: string,
    readonly sessionID: string,
    readonly sessionFile: string,
    client: RPCClient,
    readonly models: DeterministicModels,
    restoredEntries: any[] = [],
  ) {
    this.entries = restoredEntries.map((entry) => structuredClone(entry));
    this.leaf = this.entries.at(-1)?.id ?? null;
    this.nextEntry = this.entries.length + 1;
    const api = {
      on: (event: string, handler: EventHandler) => {
        const list = this.handlers.get(event) ?? [];
        list.push(handler);
        this.handlers.set(event, list);
      },
      registerCommand: (name: string, command: { handler: CommandHandler }) => {
        this.commands.set(name, command.handler);
      },
      registerTool: (tool: Tool & { name: string }) => {
        this.tools.set(tool.name, tool);
      },
    } as any;

    this.ctx = {
      cwd,
      hasUI: true,
      signal: undefined,
      model: models.model,
      modelRegistry: models,
      sessionManager: {
        getSessionFile: () => sessionFile,
        getSessionId: () => sessionID,
        getLeafId: () => this.leaf,
        getBranch: () => this.branch(),
        getEntries: () => this.entries,
      },
      ui: {
        notify: (message: string, level: string) => {
          this.notifications.push({ message, level });
        },
      },
      waitForIdle: async () => undefined,
    };
    this.lifecycle = registerMadeleine(api, client);
  }

  async start(reason: "startup" | "new" | "resume" = "startup"): Promise<void> {
    await this.emit("session_start", { type: "session_start", reason });
  }

  async beforeTurn(): Promise<void> {
    await this.emit("before_agent_start", {
      type: "before_agent_start",
      prompt: "turn",
      systemPrompt: "",
      systemPromptOptions: {},
    });
  }

  async settle(): Promise<void> {
    await this.emit("agent_settled", { type: "agent_settled" });
  }

  async shutdown(): Promise<void> {
    await this.emit("session_shutdown", { type: "session_shutdown", reason: "quit" });
  }

  async write(path: string, content = "updated\n", assistantNote = "Implemented deterministic backoff guard"): Promise<string> {
    const absolutePath = resolve(this.cwd, path);
    await mkdir(dirname(absolutePath), { recursive: true });
    await writeFile(absolutePath, content, "utf8");
    const toolCallID = `write-${this.nextEntry}`;
    this.append({
      type: "message",
      message: { role: "user", content: `Please update ${path}`, timestamp: Date.now() },
    });
    this.append({
      type: "message",
      message: {
        role: "assistant",
        content: [
          { type: "text", text: assistantNote },
          { type: "toolCall", id: toolCallID, name: "write", arguments: { path, content } },
        ],
      },
    });
    const resultEntryID = this.append({
      type: "message",
      message: {
        role: "toolResult",
        toolCallId: toolCallID,
        toolName: "write",
        content: [{ type: "text", text: "written" }],
        isError: false,
      },
    });
    await this.emit("tool_result", {
      type: "tool_result",
      toolCallId: toolCallID,
      toolName: "write",
      input: { path, content },
      content: [{ type: "text", text: "written" }],
      isError: false,
    });
    return resultEntryID;
  }

  async bash(command: string): Promise<void> {
    await this.emit("tool_result", {
      type: "tool_result",
      toolCallId: `bash-${this.nextEntry++}`,
      toolName: "bash",
      input: { command },
      content: [{ type: "text", text: "ok" }],
      isError: false,
    });
  }

  async read(path: string): Promise<any> {
    const results = await this.emit("tool_result", {
      type: "tool_result",
      toolCallId: `read-${this.nextEntry++}`,
      toolName: "read",
      input: { path },
      content: [{ type: "text", text: "current file" }],
      isError: false,
    });
    return results.find((result) => result !== undefined);
  }

  async compact(): Promise<void> {
    // Append a kept marker message after the evicted leaf, then emit session_compact.
    const firstKeptID = this.append({
      type: "message",
      message: { role: "user", content: "Post-compaction continuation", timestamp: Date.now() },
    });
    const compactionID = this.append({
      type: "compaction",
      summary: "Compaction summary",
      firstKeptEntryId: firstKeptID,
      tokensBefore: 1000,
    });
    const compactionEntry = this.entries.find((e) => e.id === compactionID);
    await this.emit("session_compact", {
      type: "session_compact",
      compactionEntry,
      fromExtension: false,
      reason: "manual",
      willRetry: false,
    });
  }

  async tool(name: string, params: unknown): Promise<any> {
    return this.tools.get(name)!.execute(
      `tool-${this.nextEntry++}`,
      params,
      new AbortController().signal,
      () => undefined,
      this.ctx,
    );
  }

  switchLeaf(entryID: string): void {
    this.leaf = entryID;
  }

  private append(entry: Record<string, unknown>): string {
    const id = `entry-${this.nextEntry++}`;
    this.entries.push({
      id,
      parentId: this.leaf,
      timestamp: new Date().toISOString(),
      ...entry,
    });
    this.leaf = id;
    return id;
  }

  private branch(): any[] {
    const byID = new Map(this.entries.map((entry) => [entry.id, entry]));
    const branch: any[] = [];
    let cursor = this.leaf;
    while (cursor) {
      const entry = byID.get(cursor);
      if (!entry) break;
      branch.push(entry);
      cursor = entry.parentId;
    }
    return branch.reverse();
  }

  private async emit(event: string, payload: unknown): Promise<unknown[]> {
    const results: unknown[] = [];
    for (const handler of this.handlers.get(event) ?? []) {
      results.push(await handler(payload, this.ctx));
    }
    return results;
  }
}

async function initGitRepo(dir: string, origin?: string): Promise<string> {
  await mkdir(dir, { recursive: true });
  await runGit(dir, "init", "-b", "main");
  await runGit(dir, "config", "user.email", "dev@example.com");
  await runGit(dir, "config", "user.name", "Dev User");
  if (origin) await runGit(dir, "remote", "add", "origin", origin);
  await writeFile(join(dir, "README.md"), "base\n");
  await runGit(dir, "add", "README.md");
  await runGit(dir, "commit", "-m", "base");
  const baseSHA = (await runGit(dir, "rev-parse", "HEAD")).trim();
  await runGit(dir, "update-ref", "refs/remotes/origin/main", baseSHA);
  await runGit(dir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main");
  return realpath(dir);
}

async function runGit(cwd: string, ...args: string[]): Promise<string> {
  const { stdout } = await execFileAsync("git", args, { cwd });
  return stdout;
}

describe("Pi adapter v0.2 with real Madeleine Go binary", () => {
  it("supports non-Git multi-repo workspaces, commit-before-compact recall, FTS5 search, and dedup reset", async () => {
    const root = await mkdtemp(join(tmpdir(), "madeleine-e2e-multi-"));
    try {
      const home = join(root, "home");
      const repoA = await initGitRepo(join(root, "repo-a"), "https://github.com/acme/repo-a.git");
      const repoB = await initGitRepo(join(root, "repo-b"), "https://github.com/acme/repo-b.git");
      const client = new RPCClient({ env: { MADELEINE_BIN: compiledBinary, MADELEINE_HOME: home } });

      const models = new DeterministicModels();
      const runtime = new FakePiRuntime(root, "session-multi", join(root, "s.jsonl"), client, models);
      await runtime.start();
      expect(runtime.notifications).toEqual([]);

      await runtime.beforeTurn();
      await runtime.write("repo-a/a.ts", "export const a = 1;\n", "Chose jittered backoff in repo-a.");
      await runtime.write("repo-b/b.ts", "export const b = 2;\n", "Synced client contract in repo-b.");
      await runGit(repoA, "add", "a.ts");
      await runGit(repoA, "commit", "-m", "feat: backoff in repo-a");
      await runGit(repoB, "add", "b.ts");
      await runGit(repoB, "commit", "-m", "feat: sync contract in repo-b");
      await runtime.bash("git commit in repo-a and repo-b");
      await runtime.settle();
      await runtime.lifecycle.waitForSummaryIdle();

      // Before compaction: reading repo-a/a.ts must NOT echo the current epoch's Episode!
      expect(await runtime.read("repo-a/a.ts")).toBeUndefined();

      // Compact: bumps compaction_epoch and resets dedup!
      await runtime.compact();

      // Immediately after compaction: reading repo-a/a.ts retrieves the Episode L1 with [branch] scope!
      const readA = await runtime.read("repo-a/a.ts");
      expect(readA?.content[1]?.text).toContain("[branch]");
      expect(readA?.content[1]?.text).toContain("Added deterministic backoff guard");

      // Reading repo-b/b.ts in the SAME compaction epoch deduplicates the shared Episode ID!
      expect(await runtime.read("repo-b/b.ts")).toBeUndefined();

      // Extract episode_id and verify madeleine_episode works from non-Git workspace root with repo labels!
      const match = readA.content[1].text.match(/- ([0-9a-f-]+) \|/);
      const episodeID = match[1];
      const epTool = await runtime.tool("madeleine_episode", { episode_id: episodeID });
      expect(epTool.content[0].text).toContain("[github.com/acme/repo-a] a.ts");
      expect(epTool.content[0].text).toContain("[github.com/acme/repo-b] b.ts");

      // FTS5 transcript search retrieves pre-compaction turns!
      const trTool = await runtime.tool("madeleine_transcript", {
        episode_id: episodeID,
        query: "jittered backoff",
      });
      expect(trTool.content[0].text).toContain("Chose jittered backoff in repo-a.");

      // madeleine_search routes by file path from non-Git cwd!
      const searchTool = await runtime.tool("madeleine_search", {
        path: "repo-a/a.ts",
        query: "jittered",
      });
      expect(searchTool.content[0].text).toContain(episodeID);

      // Repo-wide madeleine_search (path omitted) matches synthesized L2 summary text!
      const repoSearchTool = await runtime.tool("madeleine_search", {
        repository_root: "repo-a",
        query: "cascading retries",
      });
      expect(repoSearchTool.content[0].text).toContain('scope="repo"');
      expect(repoSearchTool.content[0].text).toContain(episodeID);
      expect(repoSearchTool.content[0].text).toContain("summary [match]:");
      expect(repoSearchTool.content[0].text).toContain("cascading retries");

      await runtime.shutdown();
    } finally {
      await rm(root, { recursive: true, force: true });
    }
  }, 20_000);

  it("graduates Tier 1 compaction Episode -> Tier 2 commit -> Tier 3 landed and survives git rebase origin/main", async () => {
    const root = await mkdtemp(join(tmpdir(), "madeleine-e2e-tiers-"));
    try {
      const home = join(root, "home");
      const repo = await initGitRepo(join(root, "repo"));
      const client = new RPCClient({ env: { MADELEINE_BIN: compiledBinary, MADELEINE_HOME: home } });

      await runGit(repo, "checkout", "-b", "feat/tier-flow");
      const runtimeA = new FakePiRuntime(repo, "session-A", join(root, "a.jsonl"), client, new DeterministicModels());
      await runtimeA.start();

      // Edit without committing, then compact -> Tier 1 uncommitted Episode!
      await runtimeA.beforeTurn();
      await runtimeA.write("src/tier.ts", "export const v = 1;\n", "Drafted Tier 1 change.");
      await runtimeA.settle();
      await runtimeA.compact();
      await runtimeA.lifecycle.waitForSummaryIdle();

      // Visible to session-A with [session] badge.
      const readTier1 = await runtimeA.read("src/tier.ts");
      expect(readTier1?.content[1]?.text).toContain("[session]");

      // Hidden from a different session-B on the same branch because it's uncommitted Tier 1.
      const runtimeB = new FakePiRuntime(repo, "session-B", join(root, "b.jsonl"), client, new DeterministicModels());
      await runtimeB.start();
      expect(await runtimeB.read("src/tier.ts")).toBeUndefined();

      // Now session-A commits src/tier.ts in a commit-only turn -> retroactively links Tier 1 to Tier 2!
      await runtimeA.beforeTurn();
      await runGit(repo, "add", "src/tier.ts");
      await runGit(repo, "commit", "-m", "feat: commit tier file");
      await runtimeA.bash("git commit -m 'feat: commit tier file'");
      await runtimeA.settle();

      // Session-B now sees it on the branch as [branch]!
      const readTier2ByB = await runtimeB.read("src/tier.ts");
      expect(readTier2ByB?.content[1]?.text).toContain("[branch]");

      // Advance origin/main and run git rebase origin/main in Pi -> updates current_sha with zero duplicate Episodes!
      await runGit(repo, "checkout", "main");
      await writeFile(join(repo, "main-only.txt"), "main advance\n");
      await runGit(repo, "add", "main-only.txt");
      await runGit(repo, "commit", "-m", "chore: advance main");
      const newMain = (await runGit(repo, "rev-parse", "HEAD")).trim();
      await runGit(repo, "update-ref", "refs/remotes/origin/main", newMain);

      await runGit(repo, "checkout", "feat/tier-flow");
      await runtimeA.beforeTurn();
      await runGit(repo, "rebase", "origin/main");
      await runtimeA.bash("git rebase origin/main");
      await runtimeA.settle();

      const statusAfterRebase = await client.status();
      expect(statusAfterRebase.published_episodes + statusAfterRebase.pending_episodes).toBe(1);

      // Fast-forward origin/main to rebased HEAD and reconcile -> Tier 3 landed!
      const rebasedHead = (await runGit(repo, "rev-parse", "HEAD")).trim();
      await runGit(repo, "update-ref", "refs/remotes/origin/main", rebasedHead);
      const rec = await client.reconcileRepository(repo);
      expect(rec.landed).toBe(1);

      const runtimeC = new FakePiRuntime(repo, "session-C", join(root, "c.jsonl"), client, new DeterministicModels());
      await runtimeC.start();
      const readTier3 = await runtimeC.read("src/tier.ts");
      expect(readTier3?.content[1]?.text).toContain("Added deterministic backoff guard");
      expect(readTier3?.content[1]?.text).not.toContain("[branch]");
      expect(readTier3?.content[1]?.text).not.toContain("[session]");

      await runtimeA.shutdown();
      await runtimeB.shutdown();
      await runtimeC.shutdown();
    } finally {
      await rm(root, { recursive: true, force: true });
    }
  }, 20_000);

  it("exits immediately on shutdown with in-flight summary and drains globally from a different cwd", async () => {
    const root = await mkdtemp(join(tmpdir(), "madeleine-e2e-drain-"));
    try {
      const home = join(root, "home");
      const repo = await initGitRepo(join(root, "repo"));
      const otherDir = join(root, "unrelated-workspace");
      await mkdir(otherDir, { recursive: true });
      const client = new RPCClient({ env: { MADELEINE_BIN: compiledBinary, MADELEINE_HOME: home } });

      const blockedModels = new DeterministicModels();
      blockedModels.blockNext();
      const first = new FakePiRuntime(repo, "session-exit", join(root, "exit.jsonl"), client, blockedModels);
      await first.start();
      await first.beforeTurn();
      await first.write("src/fast.ts", "export const fast = true;\n");
      await runGit(repo, "add", "src/fast.ts");
      await runGit(repo, "commit", "-m", "feat: fast exit");
      await first.bash("git commit");
      await first.settle();

      await blockedModels.waitUntilBlocked();
      const startedShutdown = Date.now();
      await first.shutdown();
      expect(Date.now() - startedShutdown).toBeLessThan(500);

      expect((await client.status()).pending_episodes).toBe(1);

      // Start a brand-new Pi session in a DIFFERENT non-Git cwd -> drains pending Episode globally!
      const drainModels = new DeterministicModels();
      const second = new FakePiRuntime(otherDir, "session-other", join(root, "other.jsonl"), client, drainModels);
      await second.start();
      await second.lifecycle.waitForSummaryIdle();

      const status = await client.status();
      expect(status.pending_episodes).toBe(0);
      expect(status.published_episodes).toBe(1);
      await second.shutdown();
    } finally {
      await rm(root, { recursive: true, force: true });
    }
  }, 20_000);

  it("isolates /tree sibling branches without needing any /tree hooks", async () => {
    const root = await mkdtemp(join(tmpdir(), "madeleine-e2e-tree-"));
    try {
      const home = join(root, "home");
      const repo = await initGitRepo(join(root, "repo"));
      const client = new RPCClient({ env: { MADELEINE_BIN: compiledBinary, MADELEINE_HOME: home } });

      const runtime = new FakePiRuntime(repo, "session-tree", join(root, "tree.jsonl"), client, new DeterministicModels());
      await runtime.start();
      await runtime.beforeTurn();
      const branchPoint = await runtime.write("src/common.ts", "common\n", "Common setup");

      // Branch A edit (uncommitted)
      await runtime.write("src/abandoned.ts", "abandoned\n", "Abandoned branch A reasoning");

      // User runs /tree back to branchPoint and takes branch B, then commits!
      runtime.switchLeaf(branchPoint);
      await runtime.write("src/chosen.ts", "chosen\n", "Chosen branch B reasoning");
      await runGit(repo, "add", "src/common.ts", "src/chosen.ts");
      await runGit(repo, "commit", "-m", "feat: chosen branch");
      await runtime.bash("git commit");
      await runtime.settle();
      await runtime.lifecycle.waitForSummaryIdle();

      const chosenCtx = await client.contextForPath({ repository_root: repo, path: "src/chosen.ts" });
      const abandonedCtx = await client.contextForPath({ repository_root: repo, path: "src/abandoned.ts" });
      expect(chosenCtx.episode_ids).toHaveLength(1);
      expect(abandonedCtx.episode_ids).toHaveLength(0);

      const tr = await client.getTranscript(chosenCtx.episode_ids[0]!, { query: "Abandoned" });
      expect(tr.rendered).toContain("(no matching transcript entries)");
      await runtime.shutdown();
    } finally {
      await rm(root, { recursive: true, force: true });
    }
  }, 20_000);

  it("rehydrates persisted boundaries on resumed sessions so rebases and follow-up commits never duplicate prior Episodes", async () => {
    const root = await mkdtemp(join(tmpdir(), "madeleine-e2e-resume-"));
    try {
      const home = join(root, "home");
      const repo = await initGitRepo(join(root, "repo"));
      const client = new RPCClient({ env: { MADELEINE_BIN: compiledBinary, MADELEINE_HOME: home } });

      await runGit(repo, "checkout", "-b", "feat/resume");
      const sessionFile = join(root, "resume.jsonl");
      const first = new FakePiRuntime(repo, "session-resume", sessionFile, client, new DeterministicModels());
      await first.start();
      await first.beforeTurn();
      await first.write("src/a.ts", "export const a = 1;\n", "First episode rationale for a.ts");
      await runGit(repo, "add", "src/a.ts");
      await runGit(repo, "commit", "-m", "feat: add a");
      await first.bash("git commit");
      await first.settle();
      await first.lifecycle.waitForSummaryIdle();
      await first.shutdown();

      // Advance origin/main before resuming the Pi session.
      await runGit(repo, "checkout", "main");
      await writeFile(join(repo, "main.txt"), "advance\n");
      await runGit(repo, "add", "main.txt");
      await runGit(repo, "commit", "-m", "chore: advance main");
      const mainHead = (await runGit(repo, "rev-parse", "HEAD")).trim();
      await runGit(repo, "update-ref", "refs/remotes/origin/main", mainHead);
      await runGit(repo, "checkout", "feat/resume");

      // Resume the SAME session (reloading prior entries) and rebase onto origin/main with zero new edits.
      const resumed = new FakePiRuntime(repo, "session-resume", sessionFile, client, new DeterministicModels(), first.entries);
      await resumed.start("resume");
      await resumed.beforeTurn();
      await runGit(repo, "rebase", "origin/main");
      await resumed.bash("git rebase origin/main");
      await resumed.settle();

      // Zero duplicate rebase Episodes should have been created!
      const statusAfterRebase = await client.status();
      expect(statusAfterRebase.published_episodes + statusAfterRebase.pending_episodes).toBe(1);

      // Follow-up edit + commit on b.ts must NOT re-ingest a.ts or First episode rationale!
      await resumed.beforeTurn();
      await resumed.write("src/b.ts", "export const b = 2;\n", "Second episode rationale for b.ts");
      await runGit(repo, "add", "src/b.ts");
      await runGit(repo, "commit", "-m", "feat: add b");
      await resumed.bash("git commit");
      await resumed.settle();
      await resumed.lifecycle.waitForSummaryIdle();

      const ctxA = await client.contextForPath({ repository_root: repo, path: "src/a.ts" });
      const ctxB = await client.contextForPath({ repository_root: repo, path: "src/b.ts" });
      expect(ctxA.episode_ids).toHaveLength(1);
      expect(ctxB.episode_ids).toHaveLength(1);
      expect(ctxA.episode_ids[0]).not.toBe(ctxB.episode_ids[0]);

      const epBDetail = await client.getEpisode(ctxB.episode_ids[0]!);
      expect(epBDetail.rendered).toContain("src/b.ts");
      expect(epBDetail.rendered).not.toContain("src/a.ts");
      await resumed.shutdown();
    } finally {
      await rm(root, { recursive: true, force: true });
    }
  }, 20_000);
});
