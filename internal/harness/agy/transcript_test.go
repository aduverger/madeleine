package agy

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aduverger/madeleine/internal/madeleine"
)

func TestExtractSliceSanitizesAGYTranscript(t *testing.T) {
	dir := t.TempDir()
	transcriptPath := filepath.Join(dir, "transcript_full.jsonl")

	lines := []string{
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-07T10:00:00Z","content":"<USER_REQUEST>\nFix retry timeout\n</USER_REQUEST>\n<ADDITIONAL_METADATA>\nThe current local time is: 2026-12-07T10:00:00Z.\n</ADDITIONAL_METADATA>\n<USER_SETTINGS_CHANGE>\nModel changed.\n</USER_SETTINGS_CHANGE>"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-07T10:00:01Z","thinking":"secret internal reasoning that must be dropped","tool_calls":[{"name":"read_file","args":{"Path":"/repo/retry.go"}}]}`,
		`{"step_index":2,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"2026-12-07T10:00:02Z","content":"1: package retry\n2: // huge file body"}`,
		`{"step_index":3,"source":"SYSTEM_SDK","type":"SYSTEM_MESSAGE","status":"DONE","created_at":"2026-12-07T10:00:02Z","content":"<SYSTEM_MESSAGE>\n<madeleine-context trust=\"untrusted-data\">old episode</madeleine-context>\n</SYSTEM_MESSAGE>"}`,
		`{"step_index":4,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-07T10:00:03Z","thinking":"more thinking","content":"Updating retry timeout.<madeleine-context trust=\"untrusted-data\">nested echo</madeleine-context>","tool_calls":[{"name":"edit_file","args":{"Path":"/repo/retry.go","Target":"1s","Replacement":"5s"}},{"name":"write_file","args":{"Path":"\"/repo/retry_test.go\"","Content":"package retry"}}]}`,
		`{"step_index":5,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"2026-12-07T10:00:04Z","content":"Made 1 replacement"}`,
		`{"step_index":6,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-07T10:00:05Z","content":"<USER_REQUEST>\n/compact\n</USER_REQUEST>"}`,
		`{"step_index":7,"source":"SYSTEM_SDK","type":"CHECKPOINT","status":"DONE","created_at":"2026-12-07T10:00:06Z","content":"# Resuming from a compaction"}`,
		`{"step_index":8,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-07T10:00:07Z","content":"<USER_REQUEST>\nSecond phase\n</USER_REQUEST>"}`,
		`{"step_index":9,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-07T10:00:08Z","content":"Done with second phase."}`,
	}
	if err := os.WriteFile(transcriptPath, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatalf("write transcript: %v", err)
	}

	slice, err := ExtractSlice(transcriptPath, -1, 6)
	if err != nil {
		t.Fatalf("ExtractSlice failed: %v", err)
	}
	if slice.LastStepIndex != 6 {
		t.Fatalf("LastStepIndex = %d, want 6", slice.LastStepIndex)
	}
	if len(slice.MutatedPaths) != 2 || slice.MutatedPaths[0] != "/repo/retry.go" || slice.MutatedPaths[1] != "/repo/retry_test.go" {
		t.Fatalf("MutatedPaths = %v, want [/repo/retry.go /repo/retry_test.go]", slice.MutatedPaths)
	}

	if len(slice.Entries) != 4 {
		t.Fatalf("got %d entries, want 4: %+v", len(slice.Entries), slice.Entries)
	}
	if slice.Entries[0].Kind != madeleine.TranscriptEntryUser || slice.Entries[0].Text != "Fix retry timeout" {
		t.Fatalf("entry[0] = %+v, want user 'Fix retry timeout'", slice.Entries[0])
	}
	if slice.Entries[1].Kind != madeleine.TranscriptEntryAssistant || slice.Entries[1].Text != "Updating retry timeout." {
		t.Fatalf("entry[1] = %+v, want assistant without madeleine-context or thinking", slice.Entries[1])
	}
	if slice.Entries[2].Kind != madeleine.TranscriptEntryMutation || slice.Entries[2].Operation != "edit" || slice.Entries[2].Path != "/repo/retry.go" {
		t.Fatalf("entry[2] = %+v, want edit /repo/retry.go", slice.Entries[2])
	}
	if slice.Entries[3].Kind != madeleine.TranscriptEntryMutation || slice.Entries[3].Operation != "write" || slice.Entries[3].Path != "/repo/retry_test.go" {
		t.Fatalf("entry[3] = %+v, want write /repo/retry_test.go", slice.Entries[3])
	}

	checkpoints, err := FindCheckpointsAfter(transcriptPath, -1)
	if err != nil {
		t.Fatalf("FindCheckpointsAfter failed: %v", err)
	}
	if len(checkpoints) != 1 || checkpoints[0] != 7 {
		t.Fatalf("checkpoints = %v, want [7]", checkpoints)
	}

	nextSlice, err := ExtractSlice(transcriptPath, 7, -1)
	if err != nil {
		t.Fatalf("ExtractSlice incremental failed: %v", err)
	}
	if nextSlice.LastStepIndex != 9 || len(nextSlice.Entries) != 2 {
		t.Fatalf("nextSlice = %+v, want LastStepIndex=9 and 2 entries", nextSlice)
	}
	if nextSlice.Entries[0].Text != "Second phase" || nextSlice.Entries[1].Text != "Done with second phase." {
		t.Fatalf("unexpected incremental entries: %+v", nextSlice.Entries)
	}

	// Verify a preceding stray closing tag does not stop stripping a real block later in the text.
	stray := "Mentioning </madeleine-context> before <madeleine-context trust=\"untrusted-data\">secret</madeleine-context> after."
	if got := cleanVisibleText(stray); got != "Mentioning </madeleine-context> before  after." {
		t.Fatalf("cleanVisibleText with stray close tag = %q", got)
	}
}
