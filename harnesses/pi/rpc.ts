import { spawn } from "node:child_process";

import type { TranscriptEntryInput } from "./transcript.ts";

const protocolVersion = 3;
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

export interface ConversationKey {
  harness: string;
  external_id: string;
}

export type SummaryStatus = "pending" | "published";

export interface EpisodeRef {
  id: string;
}

export interface EpisodeDetailRef {
  id: string;
  summary_status: SummaryStatus;
}

export interface EpisodeSummaryRef {
  episode_id: string;
}

export interface EpisodeFileInput {
  repository_root: string;
  path: string;
}

export interface TurnWorktree {
  repository_root: string;
  previous_head?: string;
}

export interface TurnSlice {
  boundary_cursor: string;
  started_at?: string;
  ended_at?: string;
  entries: TranscriptEntryInput[];
  files: EpisodeFileInput[];
}

export interface ObserveTurnRequest {
  conversation_key: ConversationKey;
  turn_started_at?: string;
  worktrees: TurnWorktree[];
  slice?: TurnSlice;
}

export interface ObserveTurnResult {
  episode?: EpisodeRef;
  created: boolean;
  current_head_by_worktree?: Record<string, string>;
}

export interface RecordCheckpointRequest {
  conversation_key: ConversationKey;
  slice?: TurnSlice;
}

export interface RecordCheckpointResult {
  episode?: EpisodeRef;
  created: boolean;
}

export interface PendingSummaryJob {
  episode: EpisodeRef;
  prompt: string;
}

export interface ReconcileResult {
  checked: number;
  landed: number;
}

export interface ContextRequest {
  repository_root?: string;
  path: string;
  conversation_key?: ConversationKey;
  exclude_episode_ids?: string[];
}

export interface RenderedFileContext {
  path: string;
  episodes: EpisodeSummaryRef[];
  rendered: string;
}

export interface RenderedEpisode {
  episode: EpisodeDetailRef;
  rendered: string;
}

export interface TranscriptSummary {
  episode_id: string;
  query?: string;
  next_offset?: number;
  total_count: number;
}

export interface RenderedTranscript {
  transcript: TranscriptSummary;
  rendered: string;
}

export interface SearchPathRequest {
  repository_root?: string;
  path: string;
  query: string;
  conversation_key?: ConversationKey;
}

export interface RenderedSearchResult {
  result: {
    path: string;
    query: string;
    hits: unknown[];
  };
  rendered: string;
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

  async observeTurn(request: ObserveTurnRequest, signal?: AbortSignal): Promise<ObserveTurnResult> {
    return this.call(
      "turn.observe",
      request,
      validateObserveTurnResult,
      signal,
      this.backgroundTimeoutMs,
    );
  }

  async recordCheckpoint(
    request: RecordCheckpointRequest,
    signal?: AbortSignal,
  ): Promise<RecordCheckpointResult> {
    return this.call("checkpoint.record", request, validateRecordCheckpointResult, signal);
  }

  async listConversationBoundaries(externalID: string, signal?: AbortSignal): Promise<string[]> {
    return this.call(
      "conversation.boundaries",
      { conversation_key: { harness: "pi", external_id: externalID } },
      validateStringArray,
      signal,
    );
  }

  async listPendingEpisodes(limit = 20, signal?: AbortSignal): Promise<PendingSummaryJob[]> {
    return this.call("episode.list_pending", { limit }, validatePendingSummaryJobs, signal);
  }

  async publishEpisodeSummary(
    episodeID: string,
    rawResponse: string,
    signal?: AbortSignal,
  ): Promise<void> {
    await this.call(
      "episode.publish",
      { episode_id: episodeID, raw_response: rawResponse },
      validateEpisodeRef,
      signal,
    );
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

  async contextForPath(request: ContextRequest, signal?: AbortSignal): Promise<RenderedFileContext> {
    return this.call("context.for_path", request, validateRenderedFileContext, signal);
  }

  async getEpisode(episodeID: string, signal?: AbortSignal): Promise<RenderedEpisode> {
    return this.call("episode.get", { episode_id: episodeID }, validateRenderedEpisode, signal);
  }

  async getTranscript(
    episodeID: string,
    options: { query?: string; offset?: number } = {},
    signal?: AbortSignal,
  ): Promise<RenderedTranscript> {
    return this.call(
      "transcript.get",
      {
        episode_id: episodeID,
        ...(options.query ? { query: options.query } : {}),
        ...(options.offset !== undefined ? { offset: options.offset } : {}),
      },
      validateRenderedTranscript,
      signal,
    );
  }

  async searchPath(request: SearchPathRequest, signal?: AbortSignal): Promise<RenderedSearchResult> {
    return this.call("path.search", request, validateRenderedSearchResult, signal);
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
  return {
    repositories: value.repositories,
    conversations: value.conversations,
    published_episodes: value.published_episodes,
    pending_episodes: value.pending_episodes,
    landed_commits: value.landed_commits,
    unlanded_commits: value.unlanded_commits,
  };
}

function validateEpisodeRef(value: unknown): EpisodeRef {
  if (!isObject(value) || typeof value.id !== "string") throw invalidResult();
  return { id: value.id };
}

function validateObserveTurnResult(value: unknown): ObserveTurnResult {
  if (!isObject(value) || typeof value.created !== "boolean") throw invalidResult();
  const episode = value.episode !== undefined ? validateEpisodeRef(value.episode) : undefined;
  if (value.current_head_by_worktree !== undefined && !isStringRecord(value.current_head_by_worktree)) {
    throw invalidResult();
  }
  return {
    ...(episode ? { episode } : {}),
    created: value.created,
    ...(value.current_head_by_worktree
      ? { current_head_by_worktree: value.current_head_by_worktree }
      : {}),
  };
}

function validateRecordCheckpointResult(value: unknown): RecordCheckpointResult {
  if (!isObject(value) || typeof value.created !== "boolean") throw invalidResult();
  const episode = value.episode !== undefined ? validateEpisodeRef(value.episode) : undefined;
  return {
    ...(episode ? { episode } : {}),
    created: value.created,
  };
}

function validatePendingSummaryJobs(value: unknown): PendingSummaryJob[] {
  if (!Array.isArray(value)) throw invalidResult();
  return value.map((item) => {
    if (!isObject(item) || typeof item.prompt !== "string") throw invalidResult();
    return {
      episode: validateEpisodeRef(item.episode),
      prompt: item.prompt,
    };
  });
}

function validateReconcileResult(value: unknown): ReconcileResult {
  if (!isObject(value) || typeof value.checked !== "number" || typeof value.landed !== "number") {
    throw invalidResult();
  }
  return { checked: value.checked, landed: value.landed };
}

function validateRenderedFileContext(value: unknown): RenderedFileContext {
  if (
    !isObject(value) ||
    typeof value.path !== "string" ||
    !Array.isArray(value.episodes) ||
    typeof value.rendered !== "string"
  ) {
    throw invalidResult();
  }
  const episodes = value.episodes.map((episode) => {
    if (!isObject(episode) || typeof episode.episode_id !== "string") throw invalidResult();
    return { episode_id: episode.episode_id };
  });
  return { path: value.path, episodes, rendered: value.rendered };
}

function validateRenderedEpisode(value: unknown): RenderedEpisode {
  if (
    !isObject(value) ||
    typeof value.rendered !== "string" ||
    !isObject(value.episode) ||
    typeof value.episode.id !== "string" ||
    !isSummaryStatus(value.episode.summary_status)
  ) {
    throw invalidResult();
  }
  return {
    episode: {
      id: value.episode.id,
      summary_status: value.episode.summary_status,
    },
    rendered: value.rendered,
  };
}

function validateRenderedTranscript(value: unknown): RenderedTranscript {
  if (!isObject(value) || typeof value.rendered !== "string" || !isObject(value.transcript)) {
    throw invalidResult();
  }
  const transcript = value.transcript;
  if (
    typeof transcript.episode_id !== "string" ||
    typeof transcript.total_count !== "number" ||
    (transcript.query !== undefined && typeof transcript.query !== "string") ||
    (transcript.next_offset !== undefined &&
      (typeof transcript.next_offset !== "number" ||
        !Number.isInteger(transcript.next_offset) ||
        transcript.next_offset < 0))
  ) {
    throw invalidResult();
  }
  return {
    transcript: {
      episode_id: transcript.episode_id,
      ...(transcript.query !== undefined ? { query: transcript.query } : {}),
      ...(transcript.next_offset !== undefined ? { next_offset: transcript.next_offset } : {}),
      total_count: transcript.total_count,
    },
    rendered: value.rendered,
  };
}

function validateRenderedSearchResult(value: unknown): RenderedSearchResult {
  if (!isObject(value) || typeof value.rendered !== "string" || !isObject(value.result)) {
    throw invalidResult();
  }
  const result = value.result;
  if (typeof result.path !== "string" || typeof result.query !== "string" || !Array.isArray(result.hits)) {
    throw invalidResult();
  }
  return {
    result: {
      path: result.path,
      query: result.query,
      hits: result.hits,
    },
    rendered: value.rendered,
  };
}

function isSummaryStatus(value: unknown): value is SummaryStatus {
  return value === "pending" || value === "published";
}

function isStringRecord(value: unknown): value is Record<string, string> {
  return isObject(value) && Object.values(value).every((v) => typeof v === "string");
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
