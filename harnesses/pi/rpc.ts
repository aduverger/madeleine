import { spawn } from "node:child_process";

import type { TranscriptEntry } from "./transcript.ts";

const protocolVersion = 2;
const defaultTimeoutMs = 5_000;
const defaultBackgroundTimeoutMs = 30_000;
const defaultMaxOutputBytes = 16 * 1024 * 1024;

export const binaryInstallMessage =
  "Madeleine binary not found. Run `go install github.com/aduverger/madeleine/cmd/madeleine@latest`, then add `$(go env GOPATH)/bin` to PATH or set `MADELEINE_BIN`.";

export type AdapterErrorKind =
  | "unavailable"
  | "timeout"
  | "cancelled"
  | "oversized_output"
  | "invalid_response"
  | "process_failure"
  | "remote";

export class AdapterError extends Error {
  constructor(
    readonly kind: AdapterErrorKind,
    message: string,
    readonly code?: string,
  ) {
    super(message);
    this.name = "AdapterError";
  }
}

export interface DoctorCheck {
  name: string;
  ok: boolean;
  detail: string;
}

export interface StatusSummary {
  repositories: number;
  conversations: number;
  published_episodes: number;
  pending_episodes: number;
  landed_commits: number;
  unlanded_commits: number;
}

export interface Repository {
  id: string;
  worktree_root: string;
  git_common_dir: string;
  origin?: string;
}

export interface ConversationKey {
  harness: string;
  external_id: string;
}

export interface Conversation {
  id: string;
  conversation_key: ConversationKey;
  compaction_epoch: number;
  created_at: string;
  updated_at: string;
}

export type SummaryStatus = "pending" | "published";
export type VisibilityScope = "landed" | "branch" | "session";

export interface EpisodeFileInput {
  repository_root: string;
  path: string;
  base_sha?: string;
}

export interface EpisodeCommitInput {
  repository_root: string;
  sha: string;
  branch?: string;
}

export interface CreateEpisodeRequest {
  conversation_key: ConversationKey;
  boundary_cursor: string;
  compaction_epoch?: number;
  started_at?: string;
  ended_at?: string;
  entries: TranscriptEntry[];
  files: EpisodeFileInput[];
  commits?: EpisodeCommitInput[];
}

export interface EpisodeFileDetail {
  repository_id: string;
  repository_label?: string;
  path: string;
  base_sha?: string;
  landed: boolean;
}

export interface EpisodeCommitDetail {
  repository_id: string;
  repository_label?: string;
  original_sha: string;
  current_sha: string;
  subject?: string;
  branch?: string;
  landed_sha?: string;
}

export interface Episode {
  id: string;
  conversation_id: string;
  conversation_key: ConversationKey;
  harness: string;
  boundary_cursor: string;
  compaction_epoch: number;
  summary_status: SummaryStatus;
  l1?: string;
  l2?: string;
  files: EpisodeFileDetail[];
  commits?: EpisodeCommitDetail[];
  entry_count: number;
  started_at: string;
  ended_at: string;
  created_at: string;
  published_at?: string;
}

export interface CreateEpisodeResult {
  episode: Episode;
  created: boolean;
  rebased_commits?: number;
  linked_episodes?: number;
}

export interface SyncRebasesResult {
  repository_id: string;
  updated_commits: number;
  linked_episodes?: number;
}

export interface PendingEpisode {
  episode: Episode;
  entries: TranscriptEntry[];
}

export interface ReconcileResult {
  repository_id: string;
  checked: number;
  landed: number;
}

export interface ContextRequest {
  repository_id?: string;
  repository_root?: string;
  paths: string[];
  conversation_key?: ConversationKey;
  head_sha?: string;
}

export interface EpisodeSummary {
  episode_id: string;
  ended_at: string;
  harness: string;
  summary_status: SummaryStatus;
  scope: VisibilityScope;
  l1: string;
}

export interface FileContext {
  path: string;
  episodes: EpisodeSummary[];
}

export interface EpisodeDetail {
  episode_id: string;
  conversation_id: string;
  conversation_key: ConversationKey;
  harness: string;
  summary_status: SummaryStatus;
  l1: string;
  l2: string;
  files: EpisodeFileDetail[];
  commits?: EpisodeCommitDetail[];
  entry_count: number;
  started_at: string;
  ended_at: string;
}

export interface TranscriptView {
  episode_id: string;
  query?: string;
  entries: TranscriptEntry[];
  next_offset?: number;
  total_count: number;
}

export interface SearchPathRequest {
  repository_id?: string;
  repository_root?: string;
  path: string;
  query: string;
  conversation_key?: ConversationKey;
  head_sha?: string;
}

export interface SearchHit {
  episode_id: string;
  ended_at: string;
  harness: string;
  scope: VisibilityScope;
  l1: string;
  entries: TranscriptEntry[];
}

export interface SearchPathResult {
  repository_id: string;
  path: string;
  query: string;
  hits: SearchHit[];
}

interface ProcessResult {
  stdout: string;
  exitCode: number;
}

interface ResponseEnvelope {
  protocol_version: number;
  ok: boolean;
  result?: unknown;
  error?: { code: string; message: string };
}

interface RPCClientOptions {
  env?: NodeJS.ProcessEnv;
  timeoutMs?: number;
  maxOutputBytes?: number;
}

export class RPCClient {
  readonly binary: string;
  private readonly timeoutMs: number;
  private readonly backgroundTimeoutMs: number;
  private readonly maxOutputBytes: number;
  private readonly environment: NodeJS.ProcessEnv;

  constructor(options: RPCClientOptions = {}) {
    this.environment = { ...process.env, ...options.env };
    const configuredBinary = this.environment.MADELEINE_BIN;
    this.binary = configuredBinary?.trim() || "madeleine";
    this.timeoutMs = options.timeoutMs ?? defaultTimeoutMs;
    this.backgroundTimeoutMs = options.timeoutMs ?? defaultBackgroundTimeoutMs;
    this.maxOutputBytes = options.maxOutputBytes ?? defaultMaxOutputBytes;
  }

  async doctor(repositoryRoot: string, signal?: AbortSignal): Promise<DoctorCheck[]> {
    const processResult = await this.run(["doctor", "--json", "--repo", repositoryRoot], undefined, signal);
    if (processResult.exitCode !== 0 && processResult.exitCode !== 1) {
      throw new AdapterError("process_failure", "Madeleine doctor failed");
    }
    const response = decodeEnvelope(processResult.stdout);
    if (!response.ok) {
      throw new AdapterError("remote", "Madeleine operation failed", response.error?.code);
    }
    return validateDoctorChecks(response.result);
  }

  async status(signal?: AbortSignal): Promise<StatusSummary> {
    const processResult = await this.run(["status", "--json"], undefined, signal);
    if (processResult.exitCode !== 0) {
      throw new AdapterError("process_failure", "Madeleine status failed");
    }
    const response = decodeEnvelope(processResult.stdout);
    if (!response.ok) {
      throw new AdapterError("remote", "Madeleine operation failed", response.error?.code);
    }
    return validateStatusSummary(response.result);
  }

  async resolveRepository(path: string, signal?: AbortSignal): Promise<Repository> {
    return this.call("repository.resolve", { path }, validateRepository, signal);
  }

  async bumpCompaction(externalID: string, signal?: AbortSignal): Promise<Conversation> {
    return this.call(
      "conversation.bump_compaction",
      { conversation_key: { harness: "pi", external_id: externalID } },
      validateConversation,
      signal,
    );
  }

  async listConversationBoundaries(externalID: string, signal?: AbortSignal): Promise<string[]> {
    return this.call(
      "conversation.boundaries",
      { conversation_key: { harness: "pi", external_id: externalID } },
      validateStringArray,
      signal,
    );
  }

  async createEpisode(request: CreateEpisodeRequest, signal?: AbortSignal): Promise<CreateEpisodeResult> {
    return this.call("episode.create", request, validateCreateEpisodeResult, signal);
  }

  async syncRebases(
    repositoryRoot: string,
    externalID?: string,
    commitSHAs?: string[],
    signal?: AbortSignal,
  ): Promise<SyncRebasesResult> {
    const params: Record<string, unknown> = { repository_root: repositoryRoot };
    if (externalID) {
      params.conversation_key = { harness: "pi", external_id: externalID };
    }
    if (commitSHAs && commitSHAs.length > 0) {
      params.commit_shas = commitSHAs;
    }
    return this.call(
      "episode.sync_rebases",
      params,
      validateSyncRebasesResult,
      signal,
      this.backgroundTimeoutMs,
    );
  }

  async listPendingEpisodes(limit = 20, signal?: AbortSignal): Promise<PendingEpisode[]> {
    return this.call("episode.list_pending", { limit }, validatePendingEpisodes, signal);
  }

  async publishEpisode(
    episodeID: string,
    l1: string,
    l2: string,
    signal?: AbortSignal,
  ): Promise<Episode> {
    return this.call("episode.publish", { episode_id: episodeID, l1, l2 }, validateEpisode, signal);
  }

  async reconcileRepository(
    repositoryRoot: string,
    batchLimit = 25,
    signal?: AbortSignal,
  ): Promise<ReconcileResult> {
    return this.call(
      "repository.reconcile",
      { repository_root: repositoryRoot, batch_limit: batchLimit },
      validateReconcileResult,
      signal,
      this.backgroundTimeoutMs,
    );
  }

  async contextForPaths(request: ContextRequest, signal?: AbortSignal): Promise<FileContext[]> {
    return this.call("context.for_paths", request, validateFileContexts, signal);
  }

  async getEpisode(episodeID: string, signal?: AbortSignal): Promise<EpisodeDetail> {
    return this.call("episode.get", { episode_id: episodeID }, validateEpisodeDetail, signal);
  }

  async getTranscript(
    episodeID: string,
    options: { query?: string; offset?: number } = {},
    signal?: AbortSignal,
  ): Promise<TranscriptView> {
    return this.call(
      "transcript.get",
      {
        episode_id: episodeID,
        ...(options.query ? { query: options.query } : {}),
        ...(options.offset !== undefined ? { offset: options.offset } : {}),
      },
      validateTranscriptView,
      signal,
    );
  }

  async searchPath(request: SearchPathRequest, signal?: AbortSignal): Promise<SearchPathResult> {
    return this.call("path.search", request, validateSearchPathResult, signal);
  }

  private async call<T>(
    method: string,
    params: unknown,
    validateResult: (value: unknown) => T,
    signal?: AbortSignal,
    timeoutMs = this.timeoutMs,
  ): Promise<T> {
    const request = JSON.stringify({ protocol_version: protocolVersion, params });
    const processResult = await this.run(["rpc", method], request, signal, timeoutMs);
    const response = decodeEnvelope(processResult.stdout);

    if (!response.ok) {
      if (
        !isObject(response.error) ||
        typeof response.error.code !== "string" ||
        typeof response.error.message !== "string"
      ) {
        throw new AdapterError("invalid_response", "Madeleine returned an invalid error response");
      }
      throw new AdapterError("remote", response.error.message, response.error.code);
    }
    if (processResult.exitCode !== 0) {
      throw new AdapterError("process_failure", "Madeleine exited unsuccessfully");
    }
    return validateResult(response.result);
  }

  private run(
    args: string[],
    input?: string,
    signal?: AbortSignal,
    timeoutMs = this.timeoutMs,
  ): Promise<ProcessResult> {
    return new Promise((resolve, reject) => {
      let child;
      try {
        child = spawn(this.binary, args, {
          env: this.environment,
          shell: false,
          stdio: ["pipe", "pipe", "pipe"],
          windowsHide: true,
        });
      } catch {
        reject(new AdapterError("unavailable", "Madeleine is unavailable"));
        return;
      }

      const stdout: Buffer[] = [];
      let stdoutBytes = 0;
      let stderrBytes = 0;
      let settled = false;

      const cleanup = () => {
        clearTimeout(timeout);
        signal?.removeEventListener("abort", cancel);
      };
      const fail = (error: AdapterError) => {
        if (settled) return;
        settled = true;
        cleanup();
        child.kill();
        reject(error);
      };
      const cancel = () => fail(new AdapterError("cancelled", "Madeleine request was cancelled"));
      const timeout = setTimeout(
        () => fail(new AdapterError("timeout", "Madeleine request timed out")),
        timeoutMs,
      );

      if (signal?.aborted) {
        cancel();
        return;
      }
      signal?.addEventListener("abort", cancel, { once: true });

      child.stdout.on("data", (chunk: Buffer) => {
        stdoutBytes += chunk.length;
        if (stdoutBytes > this.maxOutputBytes) {
          fail(new AdapterError("oversized_output", "Madeleine stdout exceeded the output limit"));
          return;
        }
        stdout.push(chunk);
      });
      child.stderr.on("data", (chunk: Buffer) => {
        stderrBytes += chunk.length;
        if (stderrBytes > this.maxOutputBytes) {
          fail(new AdapterError("oversized_output", "Madeleine stderr exceeded the output limit"));
          return;
        }
      });
      child.on("error", () => fail(new AdapterError("unavailable", "Madeleine is unavailable")));
      child.on("close", (code) => {
        if (settled) return;
        settled = true;
        cleanup();
        resolve({
          stdout: Buffer.concat(stdout).toString("utf8"),
          exitCode: code ?? 1,
        });
      });
      child.stdin.on("error", () => undefined);
      child.stdin.end(input);
    });
  }
}

function decodeEnvelope(payload: string): ResponseEnvelope {
  let value: unknown;
  try {
    value = JSON.parse(payload);
  } catch {
    throw new AdapterError("invalid_response", "Madeleine returned invalid JSON");
  }
  if (!isObject(value) || value.protocol_version !== protocolVersion || typeof value.ok !== "boolean") {
    throw new AdapterError("invalid_response", "Madeleine returned an incompatible response");
  }
  if (value.ok && !("result" in value)) {
    throw new AdapterError("invalid_response", "Madeleine response has no result");
  }
  return value as unknown as ResponseEnvelope;
}

function validateDoctorChecks(value: unknown): DoctorCheck[] {
  if (!isObject(value) || !Array.isArray(value.checks)) throw invalidResult();
  return value.checks.map((check) => {
    if (
      !isObject(check) ||
      typeof check.name !== "string" ||
      typeof check.ok !== "boolean" ||
      typeof check.detail !== "string"
    ) {
      throw invalidResult();
    }
    return { name: check.name, ok: check.ok, detail: check.detail };
  });
}

function validateStatusSummary(value: unknown): StatusSummary {
  if (
    !isObject(value) ||
    typeof value.repositories !== "number" ||
    typeof value.conversations !== "number" ||
    typeof value.published_episodes !== "number" ||
    typeof value.pending_episodes !== "number" ||
    typeof value.landed_commits !== "number" ||
    typeof value.unlanded_commits !== "number"
  ) {
    throw invalidResult();
  }
  return value as unknown as StatusSummary;
}

function validateRepository(value: unknown): Repository {
  if (
    !isObject(value) ||
    typeof value.id !== "string" ||
    typeof value.worktree_root !== "string" ||
    typeof value.git_common_dir !== "string" ||
    (value.origin !== undefined && typeof value.origin !== "string")
  ) {
    throw invalidResult();
  }
  return value as unknown as Repository;
}

function validateConversation(value: unknown): Conversation {
  if (
    !isObject(value) ||
    typeof value.id !== "string" ||
    !isConversationKey(value.conversation_key) ||
    typeof value.compaction_epoch !== "number" ||
    typeof value.created_at !== "string" ||
    typeof value.updated_at !== "string"
  ) {
    throw invalidResult();
  }
  return value as unknown as Conversation;
}

function validateEpisodeFileDetail(value: unknown): EpisodeFileDetail {
  if (
    !isObject(value) ||
    typeof value.repository_id !== "string" ||
    typeof value.path !== "string" ||
    typeof value.landed !== "boolean"
  ) {
    throw invalidResult();
  }
  return value as unknown as EpisodeFileDetail;
}

function validateEpisodeCommitDetail(value: unknown): EpisodeCommitDetail {
  if (
    !isObject(value) ||
    typeof value.repository_id !== "string" ||
    typeof value.original_sha !== "string" ||
    typeof value.current_sha !== "string"
  ) {
    throw invalidResult();
  }
  return value as unknown as EpisodeCommitDetail;
}

function validateEpisode(value: unknown): Episode {
  if (
    !isObject(value) ||
    typeof value.id !== "string" ||
    typeof value.conversation_id !== "string" ||
    !isConversationKey(value.conversation_key) ||
    typeof value.harness !== "string" ||
    typeof value.boundary_cursor !== "string" ||
    typeof value.compaction_epoch !== "number" ||
    !isSummaryStatus(value.summary_status) ||
    !Array.isArray(value.files) ||
    typeof value.entry_count !== "number" ||
    typeof value.started_at !== "string" ||
    typeof value.ended_at !== "string" ||
    typeof value.created_at !== "string"
  ) {
    throw invalidResult();
  }
  value.files.forEach(validateEpisodeFileDetail);
  if (value.commits !== undefined) {
    if (!Array.isArray(value.commits)) throw invalidResult();
    value.commits.forEach(validateEpisodeCommitDetail);
  }
  return value as unknown as Episode;
}

function validateCreateEpisodeResult(value: unknown): CreateEpisodeResult {
  if (!isObject(value) || typeof value.created !== "boolean") throw invalidResult();
  validateEpisode(value.episode);
  return value as unknown as CreateEpisodeResult;
}

function validateSyncRebasesResult(value: unknown): SyncRebasesResult {
  if (
    !isObject(value) ||
    typeof value.repository_id !== "string" ||
    typeof value.updated_commits !== "number"
  ) {
    throw invalidResult();
  }
  return value as unknown as SyncRebasesResult;
}

function validatePendingEpisodes(value: unknown): PendingEpisode[] {
  if (!Array.isArray(value)) throw invalidResult();
  return value.map((item) => {
    if (!isObject(item) || !Array.isArray(item.entries) || !item.entries.every(isTranscriptEntry)) {
      throw invalidResult();
    }
    validateEpisode(item.episode);
    return item as unknown as PendingEpisode;
  });
}

function validateReconcileResult(value: unknown): ReconcileResult {
  if (
    !isObject(value) ||
    typeof value.repository_id !== "string" ||
    typeof value.checked !== "number" ||
    typeof value.landed !== "number"
  ) {
    throw invalidResult();
  }
  return value as unknown as ReconcileResult;
}

function validateFileContexts(value: unknown): FileContext[] {
  if (!Array.isArray(value)) throw invalidResult();
  return value.map((context) => {
    if (!isObject(context) || typeof context.path !== "string" || !Array.isArray(context.episodes)) {
      throw invalidResult();
    }
    const episodes = context.episodes.map((episode) => {
      if (
        !isObject(episode) ||
        typeof episode.episode_id !== "string" ||
        typeof episode.ended_at !== "string" ||
        typeof episode.harness !== "string" ||
        !isSummaryStatus(episode.summary_status) ||
        !isVisibilityScope(episode.scope) ||
        typeof episode.l1 !== "string"
      ) {
        throw invalidResult();
      }
      return episode as unknown as EpisodeSummary;
    });
    return { path: context.path, episodes };
  });
}

function validateEpisodeDetail(value: unknown): EpisodeDetail {
  if (
    !isObject(value) ||
    typeof value.episode_id !== "string" ||
    typeof value.conversation_id !== "string" ||
    !isConversationKey(value.conversation_key) ||
    typeof value.harness !== "string" ||
    !isSummaryStatus(value.summary_status) ||
    typeof value.l1 !== "string" ||
    typeof value.l2 !== "string" ||
    !Array.isArray(value.files) ||
    typeof value.entry_count !== "number" ||
    typeof value.started_at !== "string" ||
    typeof value.ended_at !== "string"
  ) {
    throw invalidResult();
  }
  value.files.forEach(validateEpisodeFileDetail);
  if (value.commits !== undefined) {
    if (!Array.isArray(value.commits)) throw invalidResult();
    value.commits.forEach(validateEpisodeCommitDetail);
  }
  return value as unknown as EpisodeDetail;
}

function validateTranscriptView(value: unknown): TranscriptView {
  if (
    !isObject(value) ||
    typeof value.episode_id !== "string" ||
    !Array.isArray(value.entries) ||
    !value.entries.every(isTranscriptEntry) ||
    typeof value.total_count !== "number" ||
    (value.next_offset !== undefined &&
      (!Number.isInteger(value.next_offset) || (value.next_offset as number) < 0))
  ) {
    throw invalidResult();
  }
  return value as unknown as TranscriptView;
}

function validateSearchPathResult(value: unknown): SearchPathResult {
  if (
    !isObject(value) ||
    typeof value.repository_id !== "string" ||
    typeof value.path !== "string" ||
    typeof value.query !== "string" ||
    !Array.isArray(value.hits)
  ) {
    throw invalidResult();
  }
  for (const hit of value.hits) {
    if (
      !isObject(hit) ||
      typeof hit.episode_id !== "string" ||
      typeof hit.ended_at !== "string" ||
      typeof hit.harness !== "string" ||
      !isVisibilityScope(hit.scope) ||
      typeof hit.l1 !== "string" ||
      !Array.isArray(hit.entries) ||
      !hit.entries.every(isTranscriptEntry)
    ) {
      throw invalidResult();
    }
  }
  return value as unknown as SearchPathResult;
}

function isTranscriptEntry(value: unknown): value is TranscriptEntry {
  if (!isObject(value)) return false;
  if (["user", "assistant", "branch_summary"].includes(value.kind as string)) {
    return typeof value.text === "string";
  }
  if (value.kind === "commit") {
    return typeof value.commit_sha === "string" || typeof value.text === "string";
  }
  return (
    value.kind === "mutation" &&
    (value.operation === "edit" || value.operation === "write") &&
    typeof value.path === "string" &&
    (value.status === "success" || value.status === "failure") &&
    (value.error === undefined || typeof value.error === "string")
  );
}

function isConversationKey(value: unknown): boolean {
  return (
    isObject(value) &&
    typeof value.harness === "string" &&
    typeof value.external_id === "string"
  );
}

function isSummaryStatus(value: unknown): value is SummaryStatus {
  return value === "pending" || value === "published";
}

function isVisibilityScope(value: unknown): value is VisibilityScope {
  return value === "landed" || value === "branch" || value === "session";
}

function validateStringArray(value: unknown): string[] {
  if (!Array.isArray(value) || !value.every((item) => typeof item === "string")) {
    throw invalidResult();
  }
  return value;
}

function invalidResult(): AdapterError {
  return new AdapterError("invalid_response", "Madeleine returned an invalid result");
}

function isObject(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}
