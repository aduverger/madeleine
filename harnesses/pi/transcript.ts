import type { NestedToolCallRecord } from "@earendil-works/pi-ai";
import type { SessionEntry } from "@earendil-works/pi-coding-agent";

export const maxMutationErrorCharacters = 1_000;

const contextBlockPattern =
  /<madeleine-context\b[^>]*>(?:(?!<madeleine-context\b)[\s\S])*?<\/madeleine-context>/g;

interface TextBlock {
  type: "text";
  text: string;
}

export type TranscriptEntryInput =
  | { kind: "user" | "assistant" | "branch_summary"; text: string }
  | {
    kind: "mutation";
    operation: "edit" | "write";
    path: string;
    status: "success" | "failure";
    error?: string;
  };

export interface ExtractedBranchSlice {
  boundaryCursor: string;
  entryIDs: string[];
  startedAt: string;
  endedAt: string;
  entries: TranscriptEntryInput[];
  mutatedPaths: string[];
}

interface MutationCall {
  operation: "edit" | "write";
  path: string;
}

export function extractBranchSlice(
  allEntries: SessionEntry[],
  previousBoundaryCursors: ReadonlySet<string>,
  endEntryID: string | null,
  nestedMutationPathsByCallID?: ReadonlyMap<string, string>,
): ExtractedBranchSlice | undefined {
  if (!endEntryID) return undefined;

  const entriesByID = new Map(allEntries.map((entry) => [entry.id, entry]));
  if (!entriesByID.has(endEntryID) || previousBoundaryCursors.has(endEntryID)) {
    return undefined;
  }

  const slice: SessionEntry[] = [];
  const visited = new Set<string>();
  let cursor: string | null = endEntryID;
  while (cursor && !visited.has(cursor)) {
    if (previousBoundaryCursors.has(cursor)) break;
    visited.add(cursor);
    const entry = entriesByID.get(cursor);
    if (!entry) break;
    slice.push(entry);
    cursor = entry.parentId;
  }
  if (slice.length === 0) return undefined;
  slice.reverse();

  const calls = new Map<string, MutationCall>();
  const projected: TranscriptEntryInput[] = [];
  const mutatedPathsSet = new Set<string>();

  for (const entry of slice) {
    const items = projectEntry(entry, calls, nestedMutationPathsByCallID);
    for (const item of items) {
      projected.push(item);
      if (item.kind === "mutation" && item.status === "success") {
        mutatedPathsSet.add(item.path);
      }
    }
  }

  if (projected.length === 0) return undefined;

  const firstTimestamp = entryTimestamp(slice[0]!);
  const lastTimestamp = entryTimestamp(slice.at(-1)!);
  const now = new Date().toISOString();

  return {
    boundaryCursor: endEntryID,
    entryIDs: slice.map((entry) => entry.id),
    startedAt: firstTimestamp ?? lastTimestamp ?? now,
    endedAt: lastTimestamp ?? firstTimestamp ?? now,
    entries: projected,
    mutatedPaths: [...mutatedPathsSet],
  };
}

export function findCompactionEvictedLeafID(
  allEntries: SessionEntry[],
  firstKeptEntryID: string,
): string | null {
  const firstKept = allEntries.find((entry) => entry.id === firstKeptEntryID);
  return firstKept?.parentId ?? null;
}

export function stripMadeleineContext(text: string): string {
  let stripped = text;
  while (true) {
    const next = stripped.replace(contextBlockPattern, "");
    if (next === stripped) return stripped;
    stripped = next;
  }
}

function projectEntry(
  entry: SessionEntry,
  calls: Map<string, MutationCall>,
  nestedMutationPathsByCallID?: ReadonlyMap<string, string>,
): TranscriptEntryInput[] {
  if (entry.type === "branch_summary") {
    const text = cleanText(entry.summary);
    return text ? [{ kind: "branch_summary", text }] : [];
  }
  if (entry.type !== "message") return [];

  const message = entry.message;
  switch (message.role) {
    case "user": {
      const text = contentText(message.content);
      return text ? [{ kind: "user", text }] : [];
    }
    case "assistant": {
      for (const block of message.content) {
        if (block.type !== "toolCall" || (block.name !== "edit" && block.name !== "write")) continue;
        const path = mutationPath(block.arguments);
        if (path) calls.set(block.id, { operation: block.name, path });
      }
      const text = contentText(message.content);
      return text ? [{ kind: "assistant", text }] : [];
    }
    case "toolResult": {
      const results: TranscriptEntryInput[] = [];
      const call = calls.get(message.toolCallId);
      if (call && message.toolName === call.operation) {
        const status = message.isError ? "failure" : "success";
        const error = message.isError
          ? truncateCharacters(contentText(message.content), maxMutationErrorCharacters)
          : undefined;
        results.push({ kind: "mutation", ...call, status, ...(error ? { error } : {}) });
      }
      for (const nested of message.nestedCalls?.calls ?? []) {
        const mutation = projectNestedMutation(nested, nestedMutationPathsByCallID);
        if (mutation) results.push(mutation);
      }
      return results;
    }
    default:
      return [];
  }
}

function projectNestedMutation(
  record: NestedToolCallRecord,
  nestedMutationPathsByCallID?: ReadonlyMap<string, string>,
): TranscriptEntryInput | undefined {
  if (record.name !== "edit" && record.name !== "write") return undefined;
  if (record.status !== "ok" && record.status !== "error") return undefined;

  const fallbackPath = nestedMutationPathsByCallID?.get(record.id);
  const path = mutationPath(record.arguments) || (fallbackPath ? cleanText(fallbackPath) : "");
  if (!path) return undefined;

  const status = record.status === "error" ? "failure" : "success";
  const rawError = record.status === "error" && record.error ? cleanText(record.error) : "";
  const error = rawError ? truncateCharacters(rawError, maxMutationErrorCharacters) : undefined;
  return {
    kind: "mutation",
    operation: record.name,
    path,
    status,
    ...(error ? { error } : {}),
  };
}

function entryTimestamp(entry: SessionEntry): string | undefined {
  const ts = (entry as { timestamp?: unknown }).timestamp;
  return typeof ts === "string" && ts.length > 0 ? ts : undefined;
}

function contentText(content: unknown): string {
  if (typeof content === "string") return cleanText(content);
  if (!Array.isArray(content)) return "";
  return cleanText(content.filter(isTextBlock).map((block) => block.text).join("\n"));
}

function isTextBlock(value: unknown): value is TextBlock {
  if (typeof value !== "object" || value === null) return false;
  const block = value as Partial<TextBlock>;
  return block.type === "text" && typeof block.text === "string";
}

function cleanText(text: string): string {
  return stripMadeleineContext(text).trim();
}

function mutationPath(argumentsValue: unknown): string {
  if (typeof argumentsValue !== "object" || argumentsValue === null) return "";
  const path = (argumentsValue as { path?: unknown }).path;
  return typeof path === "string" ? cleanText(path) : "";
}

function truncateCharacters(text: string, limit: number): string {
  const characters = [...text];
  if (characters.length <= limit) return text;
  return `${characters.slice(0, limit - 14).join("")}… [truncated]`;
}
