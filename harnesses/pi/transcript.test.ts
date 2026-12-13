import type { SessionEntry } from "@earendil-works/pi-coding-agent";

import {
  extractBranchSlice,
  findCompactionEvictedLeafID,
  stripMadeleineContext,
} from "./transcript.ts";

describe("transcript extraction (v0.2)", () => {
  it("extracts active branch slice strictly after the latest previous boundary and isolates /tree branches", () => {
    const entries = [
      {
        type: "message",
        id: "e1",
        parentId: null,
        timestamp: "2026-01-01T00:00:00Z",
        message: { role: "user", content: "Initial task" },
      },
      {
        type: "message",
        id: "e2",
        parentId: "e1",
        timestamp: "2026-01-01T00:01:00Z",
        message: {
          role: "assistant",
          content: [
            { type: "thinking", thinking: "secret reasoning" },
            { type: "text", text: "Editing <madeleine-context path=\"a.ts\">old</madeleine-context>a.ts" },
            { type: "toolCall", id: "tc-1", name: "edit", arguments: { path: "src/a.ts" } },
          ],
        },
      },
      {
        type: "message",
        id: "e3",
        parentId: "e2",
        timestamp: "2026-01-01T00:02:00Z",
        message: {
          role: "toolResult",
          toolCallId: "tc-1",
          toolName: "edit",
          content: [{ type: "text", text: "ok" }],
          isError: false,
        },
      },
      // Sibling branch off e1 (after /tree navigation).
      {
        type: "message",
        id: "b1",
        parentId: "e1",
        timestamp: "2026-01-01T00:03:00Z",
        message: {
          role: "assistant",
          content: [
            { type: "text", text: "Alternative approach on branch B" },
            { type: "toolCall", id: "tc-2", name: "write", arguments: { path: "src/b.ts" } },
          ],
        },
      },
      {
        type: "message",
        id: "b2",
        parentId: "b1",
        timestamp: "2026-01-01T00:04:00Z",
        message: {
          role: "toolResult",
          toolCallId: "tc-2",
          toolName: "write",
          content: [{ type: "text", text: "ok" }],
          isError: false,
        },
      },
    ] as unknown as SessionEntry[];

    // Slice on branch A (e1..e3) with no prior boundary.
    const sliceA = extractBranchSlice(entries, new Set(), "e3");
    expect(sliceA?.mutatedPaths).toEqual(["src/a.ts"]);
    expect(sliceA?.entries).toEqual([
      { kind: "user", text: "Initial task" },
      { kind: "assistant", text: "Editing a.ts" },
      { kind: "mutation", operation: "edit", path: "src/a.ts", status: "success" },
    ]);

    // Slice on sibling branch B when e3 was previously saved: e3 is NOT an ancestor of b2,
    // so b2 only gets branch B entries (never mixing e2/e3!).
    const sliceB = extractBranchSlice(entries, new Set(["e3"]), "b2");
    expect(sliceB?.mutatedPaths).toEqual(["src/b.ts"]);
    expect(sliceB?.entries.some((e) => e.kind === "assistant" && e.text.includes("Editing a.ts"))).toBe(false);

    // Compaction evicted leaf lookup finds parent of firstKeptEntryId.
    expect(findCompactionEvictedLeafID(entries, "e3")).toBe("e2");
  });

  it("strips nested madeleine-context blocks", () => {
    expect(
      stripMadeleineContext('before <madeleine-context path="x">inner <madeleine-context>nested</madeleine-context></madeleine-context> after'),
    ).toBe("before  after");
  });

  it("extracts settled edit and write mutations from codemode nestedCalls with fallback paths", () => {
    const entries = [
      {
        type: "message",
        id: "e1",
        parentId: null,
        timestamp: "2026-01-01T00:00:00Z",
        message: { role: "user", content: "Batch edits in codemode" },
      },
      {
        type: "message",
        id: "e2",
        parentId: "e1",
        timestamp: "2026-01-01T00:01:00Z",
        message: {
          role: "toolResult",
          toolCallId: "cm-1",
          toolName: "codemode",
          content: [{ type: "text", text: "Script completed" }],
          isError: false,
          nestedCalls: {
            complete: false,
            calls: [
              { id: "cm-1/1", name: "read", arguments: { path: "src/ignored.ts" }, status: "ok" },
              { id: "cm-1/2", name: "edit", arguments: { path: "src/a.ts" }, status: "ok" },
              // Large write whose arguments Pi omitted due to the 8KB nested-call limit.
              { id: "cm-1/3", name: "write", argumentsBytes: 12000, status: "ok" },
              { id: "cm-1/4", name: "edit", arguments: { path: "src/fail.ts" }, status: "error", error: "oldText not found" },
              { id: "cm-1/5", name: "write", arguments: { path: "src/aborted.ts" }, status: "unfinished" },
            ],
          },
        },
      },
    ] as unknown as SessionEntry[];

    const fallbackPaths = new Map([["cm-1/3", "src/large.ts"]]);
    const slice = extractBranchSlice(entries, new Set(), "e2", fallbackPaths);
    expect(slice?.mutatedPaths).toEqual(["src/a.ts", "src/large.ts"]);
    expect(slice?.entries).toEqual([
      { kind: "user", text: "Batch edits in codemode" },
      { kind: "mutation", operation: "edit", path: "src/a.ts", status: "success" },
      { kind: "mutation", operation: "write", path: "src/large.ts", status: "success" },
      { kind: "mutation", operation: "edit", path: "src/fail.ts", status: "failure", error: "oldText not found" },
    ]);
  });
});
