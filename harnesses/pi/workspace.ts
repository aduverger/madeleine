import { execFile } from "node:child_process";
import { access, realpath, stat } from "node:fs/promises";
import { homedir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";

import type { ReconcileResult, Repository } from "./rpc.ts";

const execFileAsync = promisify(execFile);
const gitTimeoutMs = 2_000;
const unicodeSpaces = /[\u00A0\u2000-\u200A\u202F\u205F\u3000]/g;

export interface WorkspaceClient {
  resolveRepository(path: string, signal?: AbortSignal): Promise<Repository>;
  reconcileRepository(repositoryRoot: string, batchLimit?: number, signal?: AbortSignal): Promise<ReconcileResult>;
}

export interface WorktreeInfo {
  repositoryID: string;
  worktreeRoot: string;
  lastHeadSHA?: string;
}

export interface GitCommitDelta {
  sha: string;
  authorDate: string;
  committerDate: string;
  subject: string;
}

export interface GitRunner {
  headSHA(worktreeRoot: string): Promise<string | undefined>;
  commitsBetween(worktreeRoot: string, oldSHA: string | undefined, newSHA: string, limit: number): Promise<GitCommitDelta[]>;
}

export class WorkspaceTracker {
  private readonly gitRootByDirectory = new Map<string, string | null>();
  private readonly worktrees = new Map<string, WorktreeInfo>();
  private readonly reconciledWorktrees = new Set<string>();
  private readonly touchedThisTurn = new Set<string>();
  private readonly pendingTouchPaths = new Set<string>();
  private userBashDirty = false;

  constructor(
    private readonly client: WorkspaceClient,
    private readonly git: GitRunner = defaultGitRunner,
  ) {}

  reset(): void {
    this.gitRootByDirectory.clear();
    this.worktrees.clear();
    this.reconciledWorktrees.clear();
    this.touchedThisTurn.clear();
    this.pendingTouchPaths.clear();
    this.userBashDirty = false;
  }

  async resolveForPath(
    targetPath: string,
    signal?: AbortSignal,
    reconcileSignal?: AbortSignal,
  ): Promise<WorktreeInfo | undefined> {
    const root = await this.findWorktreeRoot(targetPath);
    if (!root) return undefined;

    const cached = this.worktrees.get(root);
    if (cached) return cached;

    let repo: Repository;
    try {
      repo = await this.client.resolveRepository(root, signal);
    } catch {
      return undefined;
    }

    const canonicalRoot = repo.worktree_root;
    const existing = this.worktrees.get(canonicalRoot);
    if (existing) {
      this.worktrees.set(root, existing);
      return existing;
    }

    const lastHeadSHA = await this.git.headSHA(canonicalRoot);
    const info: WorktreeInfo = {
      repositoryID: repo.id,
      worktreeRoot: canonicalRoot,
      lastHeadSHA,
    };
    this.worktrees.set(canonicalRoot, info);
    this.worktrees.set(root, info);

    if (!this.reconciledWorktrees.has(canonicalRoot)) {
      this.reconciledWorktrees.add(canonicalRoot);
      void this.client.reconcileRepository(canonicalRoot, 25, reconcileSignal).catch(() => undefined);
    }
    return info;
  }

  async markPathTouched(targetPath: string, signal?: AbortSignal, reconcileSignal?: AbortSignal): Promise<WorktreeInfo | undefined> {
    const info = await this.resolveForPath(targetPath, signal, reconcileSignal);
    if (info) this.touchedThisTurn.add(info.worktreeRoot);
    return info;
  }

  markAllKnownTouched(extraPath?: string): void {
    for (const info of this.uniqueWorktrees()) {
      this.touchedThisTurn.add(info.worktreeRoot);
    }
    if (extraPath) this.pendingTouchPaths.add(extraPath);
  }

  markUserBashDirty(cwd: string): void {
    this.userBashDirty = true;
    this.markAllKnownTouched(cwd);
  }

  consumeUserBashDirty(): boolean {
    const wasDirty = this.userBashDirty;
    this.userBashDirty = false;
    return wasDirty;
  }

  async refreshHeadSnapshots(): Promise<void> {
    for (const info of this.uniqueWorktrees()) {
      const head = await this.git.headSHA(info.worktreeRoot);
      if (head) info.lastHeadSHA = head;
    }
  }

  async checkTouchedHeadDeltas(
    extraPaths: string[] = [],
    signal?: AbortSignal,
    reconcileSignal?: AbortSignal,
  ): Promise<Array<{ info: WorktreeInfo; oldHead?: string; newHead: string; commits: GitCommitDelta[] }>> {
    const queuedPaths = [...this.pendingTouchPaths, ...extraPaths];
    this.pendingTouchPaths.clear();
    for (const path of queuedPaths) {
      await this.markPathTouched(path, signal, reconcileSignal);
    }

    const roots = [...this.touchedThisTurn];
    this.touchedThisTurn.clear();

    const deltas: Array<{ info: WorktreeInfo; oldHead?: string; newHead: string; commits: GitCommitDelta[] }> = [];
    for (const root of roots) {
      const info = this.worktrees.get(root) ?? (await this.resolveForPath(root, signal, reconcileSignal));
      if (!info) continue;

      const currentHead = await this.git.headSHA(info.worktreeRoot);
      if (!currentHead || currentHead === info.lastHeadSHA) continue;

      const oldHead = info.lastHeadSHA;
      info.lastHeadSHA = currentHead;
      const commits = await this.git.commitsBetween(info.worktreeRoot, oldHead, currentHead, 50);
      deltas.push({ info, oldHead, newHead: currentHead, commits });
    }
    return deltas;
  }

  private uniqueWorktrees(): WorktreeInfo[] {
    const seen = new Set<string>();
    const result: WorktreeInfo[] = [];
    for (const info of this.worktrees.values()) {
      if (seen.has(info.worktreeRoot)) continue;
      seen.add(info.worktreeRoot);
      result.push(info);
    }
    return result;
  }

  private async findWorktreeRoot(targetPath: string): Promise<string | undefined> {
    let dir = resolve(targetPath);
    try {
      const info = await stat(dir);
      if (!info.isDirectory()) dir = dirname(dir);
    } catch {
      dir = dirname(dir);
    }
    try {
      dir = await realpath(dir);
    } catch {
      // Directory may not exist yet; keep resolved path.
    }

    const visited: string[] = [];
    let current = dir;
    while (true) {
      const cached = this.gitRootByDirectory.get(current);
      if (cached !== undefined) {
        for (const item of visited) this.gitRootByDirectory.set(item, cached);
        return cached ?? undefined;
      }
      visited.push(current);

      if (await pathExists(join(current, ".git"))) {
        for (const item of visited) this.gitRootByDirectory.set(item, current);
        return current;
      }

      const parent = dirname(current);
      if (parent === current) {
        for (const item of visited) this.gitRootByDirectory.set(item, null);
        return undefined;
      }
      current = parent;
    }
  }
}

export async function resolvePiToolPath(inputPath: string, cwd: string): Promise<string> {
  let path = inputPath.replace(unicodeSpaces, " ");
  if (path.startsWith("@")) path = path.slice(1);
  if (path.startsWith("file://")) path = fileURLToPath(path);
  if (path === "~") path = homedir();
  if (path.startsWith("~/")) path = join(homedir(), path.slice(2));

  const resolved = resolve(cwd, path);
  const decomposed = resolved.normalize("NFD");
  const candidates = [
    resolved,
    resolved.replace(/ (AM|PM)\./gi, "\u202F$1."),
    decomposed,
    resolved.replaceAll("'", "’"),
    decomposed.replaceAll("'", "’"),
  ];
  for (const candidate of candidates) {
    try {
      await access(candidate);
      return candidate;
    } catch {
      // Try the next filename form accepted by Pi's built-in tools.
    }
  }
  return resolved;
}

const defaultGitRunner: GitRunner = {
  async headSHA(worktreeRoot: string): Promise<string | undefined> {
    try {
      const { stdout } = await execFileAsync("git", ["rev-parse", "--verify", "HEAD"], {
        cwd: worktreeRoot,
        env: sanitizedGitEnv(),
        timeout: gitTimeoutMs,
      });
      const trimmed = stdout.trim();
      return trimmed || undefined;
    } catch {
      return undefined;
    }
  },

  async commitsBetween(
    worktreeRoot: string,
    oldSHA: string | undefined,
    newSHA: string,
    limit: number,
  ): Promise<GitCommitDelta[]> {
    const revRange = oldSHA ? `${oldSHA}..${newSHA}` : newSHA;
    try {
      const { stdout } = await execFileAsync(
        "git",
        [
          "log",
          "--no-merges",
          `--max-count=${limit}`,
          "--format=%H%x1f%aI%x1f%cI%x1f%s%x1e",
          revRange,
        ],
        {
          cwd: worktreeRoot,
          env: sanitizedGitEnv(),
          timeout: gitTimeoutMs,
        },
      );
      return stdout
        .split("\x1e")
        .map((record) => record.trim())
        .filter(Boolean)
        .map((record) => {
          const [sha = "", authorDate = "", committerDate = "", subject = ""] = record.split("\x1f");
          return { sha, authorDate, committerDate, subject };
        })
        .filter((commit) => commit.sha.length > 0);
    } catch {
      return [];
    }
  },
};

function sanitizedGitEnv(): NodeJS.ProcessEnv {
  const env = { ...process.env };
  delete env.GIT_DIR;
  delete env.GIT_WORK_TREE;
  delete env.GIT_INDEX_FILE;
  return env;
}

async function pathExists(target: string): Promise<boolean> {
  try {
    await access(target);
    return true;
  } catch {
    return false;
  }
}
