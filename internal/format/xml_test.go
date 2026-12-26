package format

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/aduverger/madeleine/internal/madeleine"
)

func TestRenderContext(t *testing.T) {
	t.Parallel()

	ts := time.Date(2026, 12, 10, 12, 34, 56, 0, time.FixedZone("UTC+2", 2*3600))

	t.Run("empty contexts return empty string", func(t *testing.T) {
		if got := RenderContext(nil); got != "" {
			t.Fatalf("got %q, want empty", got)
		}
		if got := RenderContext([]madeleine.FileContext{{Path: "empty.go"}}); got != "" {
			t.Fatalf("got %q, want empty", got)
		}
	})

	t.Run("single non-empty context uses path attribute and escapes XML", func(t *testing.T) {
		got := RenderContext([]madeleine.FileContext{
			{Path: "ignored.go"},
			{
				Path: `pkg/"quoted" & 'a'<b.go`,
				Episodes: []madeleine.EpisodeSummary{
					{
						EpisodeID: "ep-1",
						EndedAt:   ts,
						Harness:   madeleine.HarnessAGY,
						Category:  madeleine.CategoryChange,
						Scope:     madeleine.ScopeLanded,
						L1:        `Avoid </madeleine-context> & keep "quotes" readable.`,
					},
					{
						EpisodeID: "ep-2",
						EndedAt:   ts,
						Harness:   madeleine.HarnessPi,
						Category:  madeleine.CategoryIncident,
						Scope:     madeleine.ScopeBranch,
						L1:        "Branch-local invariant.",
					},
					{
						EpisodeID: "ep-3",
						EndedAt:   ts,
						Harness:   madeleine.HarnessAGY,
						Category:  madeleine.CategoryDecision,
						Scope:     madeleine.ScopeLanded,
						L1:        "Landed policy constraint.",
					},
					{
						EpisodeID: "ep-4",
						EndedAt:   ts,
						Harness:   madeleine.HarnessPi,
						Category:  madeleine.CategoryRoutine,
						Scope:     madeleine.ScopeLanded,
						L1:        "Formatted imports.",
					},
				},
			},
		})

		wantOpen := `<madeleine-context trust="untrusted-data" path="pkg/&quot;quoted&quot; &amp; &#39;a&#39;&lt;b.go">`
		if !strings.HasPrefix(got, wantOpen+"\n") {
			t.Fatalf("open tag mismatch:\n%s", got)
		}
		if !strings.HasSuffix(got, "\n</madeleine-context>") {
			t.Fatalf("close tag mismatch:\n%s", got)
		}
		if !strings.Contains(got, "- ep-1 | 2026-12-10T10:34:56Z | agy\n") {
			t.Fatalf("landed change should omit badge and use UTC RFC3339:\n%s", got)
		}
		if !strings.Contains(got, "- ep-2 | 2026-12-10T10:34:56Z | pi [incident, branch]\n") {
			t.Fatalf("incident on branch should combine [incident, branch] badge:\n%s", got)
		}
		if !strings.Contains(got, "- ep-3 | 2026-12-10T10:34:56Z | agy [decision]\n") {
			t.Fatalf("landed decision should render [decision] badge:\n%s", got)
		}
		if !strings.Contains(got, "- ep-4 | 2026-12-10T10:34:56Z | pi\n") {
			t.Fatalf("landed routine should omit badge:\n%s", got)
		}
		if !strings.Contains(got, `Avoid &lt;/madeleine-context&gt; &amp; keep "quotes" readable.`) {
			t.Fatalf("body escaping mismatch:\n%s", got)
		}
	})

	t.Run("multiple contexts group by path without path attribute and render overflow hints", func(t *testing.T) {
		got := RenderContext([]madeleine.FileContext{
			{
				Path: "a.go",
				Episodes: []madeleine.EpisodeSummary{
					{EpisodeID: "ep-a", EndedAt: ts, Harness: madeleine.HarnessAGY, Scope: madeleine.ScopeSession, L1: "Alpha."},
				},
				HiddenCount: 1,
			},
			{
				Path: "b.go",
				Episodes: []madeleine.EpisodeSummary{
					{EpisodeID: "ep-b", EndedAt: ts, Harness: madeleine.HarnessPi, Scope: madeleine.ScopeLanded, L1: "Beta."},
				},
				HiddenCount: 3,
			},
		})

		if !strings.HasPrefix(got, "<madeleine-context trust=\"untrusted-data\">\n") {
			t.Fatalf("multi-path open tag mismatch:\n%s", got)
		}
		if !strings.Contains(got, "\npath: a.go\n- ep-a | 2026-12-10T10:34:56Z | agy [session]\n  Alpha.\n(+1 more episode not shown; use madeleine_history to browse or madeleine_search to query)\n") {
			t.Fatalf("missing first path section or singular overflow hint:\n%s", got)
		}
		if !strings.Contains(got, "\npath: b.go\n- ep-b | 2026-12-10T10:34:56Z | pi\n  Beta.\n(+3 more episodes not shown; use madeleine_history to browse or madeleine_search to query)\n") {
			t.Fatalf("missing second path section or plural overflow hint:\n%s", got)
		}
		if !strings.Contains(got, "madeleine_history") || !strings.Contains(got, "madeleine_search") {
			t.Fatalf("context footer should mention madeleine_history and madeleine_search:\n%s", got)
		}
	})
}

func TestRenderEpisode(t *testing.T) {
	t.Parallel()

	started := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	ended := time.Date(2026, 12, 10, 9, 15, 0, 0, time.UTC)

	got := RenderEpisode(madeleine.Episode{
		ID:            "ep-42",
		Harness:       madeleine.HarnessPi,
		SummaryStatus: madeleine.SummaryStatusPending,
		Category:      madeleine.CategoryIncident,
		StartedAt:     started,
		EndedAt:       ended,
		EntryCount:    7,
		L1:            "Retry with jitter & <safe> bounds.",
		Commits: []madeleine.EpisodeCommitDetail{
			{
				RepositoryLabel: "org/repo",
				CurrentSHA:      "abcdef1234567890",
				Subject:         "feat: retry",
				LandedSHA:       "9999888877776666",
			},
			{
				CurrentSHA: "1111222233334444",
				Branch:     "feat/x",
			},
		},
		Files: []madeleine.EpisodeFileDetail{
			{RepositoryLabel: "org/repo", Path: "retry.go", Landed: true},
			{Path: "helper.go"},
		},
	})

	for _, want := range []string{
		`<madeleine-episode trust="untrusted-data" episode_id="ep-42">`,
		"episode_id: ep-42\n",
		"harness: pi\n",
		"summary_status: pending\n",
		"category: incident\n",
		"started_at: 2026-12-10T09:00:00Z\n",
		"ended_at: 2026-12-10T09:15:00Z\n",
		"transcript_entries: 7\n",
		"- [org/repo] abcdef123456 feat: retry (landed: 999988887777)\n",
		"- 111122223333 (branch: feat/x)\n",
		"- [org/repo] retry.go [landed]\n",
		"- helper.go\n",
		"Retry with jitter &amp; &lt;safe&gt; bounds.\n",
		"(summary pending; use madeleine_transcript to inspect verbatim entries)",
		"</madeleine-episode>",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("RenderEpisode missing %q in:\n%s", want, got)
		}
	}

	t.Run("truncates L2 exceeding 2000-line limit while keeping closing tag", func(t *testing.T) {
		got := RenderEpisode(madeleine.Episode{
			ID:            "ep-long",
			Harness:       madeleine.HarnessAGY,
			SummaryStatus: madeleine.SummaryStatusPublished,
			StartedAt:     started,
			EndedAt:       ended,
			L1:            "Summary.",
			L2:            strings.Repeat("short line\n", 2500),
		})
		if lines := countLines(got); lines > maxOutputLines {
			t.Fatalf("rendered lines = %d, want <= %d", lines, maxOutputLines)
		}
		if !strings.HasSuffix(got, "\n</madeleine-episode>") || !strings.Contains(got, truncationNotice) {
			t.Fatal("truncated episode output lost notice or closing tag")
		}
	})
}

func TestRenderTranscript(t *testing.T) {
	t.Parallel()

	t.Run("query view formats all entry kinds and escapes XML", func(t *testing.T) {
		view := madeleine.TranscriptView{
			EpisodeID:  "ep-tr",
			Query:      "backoff",
			TotalCount: 5,
			Entries: []madeleine.TranscriptEntry{
				{Position: 0, Kind: madeleine.TranscriptEntryUser, Text: "Fix <retry>"},
				{Position: 1, Kind: madeleine.TranscriptEntryMutation, Operation: "edit", Path: "retry.go", Status: "failure", Error: "mismatch"},
				{Position: 2, Kind: madeleine.TranscriptEntryAssistant, Text: "Added backoff & </madeleine-transcript>", Matched: true},
				{Position: 3, Kind: madeleine.TranscriptEntryCommit, CommitSHA: "abcdef1234567890", Text: "feat: backoff"},
			},
		}

		rendered, fitted := RenderTranscript(view)
		if len(fitted.Entries) != 4 || fitted.NextOffset != nil {
			t.Fatalf("unexpected fitted view: %+v", fitted)
		}
		for _, want := range []string{
			`<madeleine-transcript trust="untrusted-data" episode_id="ep-tr">`,
			"query: backoff\n",
			"[0] user:\nFix &lt;retry&gt;\n",
			"[1] mutation: edit retry.go (failure) error: mismatch\n",
			"[2] assistant [match]:\nAdded backoff &amp; &lt;/madeleine-transcript&gt;\n",
			"[3] commit: abcdef123456 feat: backoff",
			"</madeleine-transcript>",
		} {
			if !strings.Contains(rendered, want) {
				t.Fatalf("RenderTranscript missing %q in:\n%s", want, rendered)
			}
		}
	})

	t.Run("paged transcript binary-searches whole entries under 50KB and returns fitted view", func(t *testing.T) {
		entries := make([]madeleine.TranscriptEntry, 10)
		for i := range entries {
			entries[i] = madeleine.TranscriptEntry{
				Position: i,
				Kind:     madeleine.TranscriptEntryAssistant,
				Text:     strings.Repeat("x", 15*1024),
			}
		}
		rendered, fitted := RenderTranscript(madeleine.TranscriptView{
			EpisodeID:  "ep-paged",
			Entries:    entries,
			TotalCount: len(entries),
		})
		if len(rendered) > maxOutputBytes {
			t.Fatalf("rendered length = %d, want <= %d", len(rendered), maxOutputBytes)
		}
		if len(fitted.Entries) != 3 {
			t.Fatalf("fitted entries = %d, want 3", len(fitted.Entries))
		}
		if fitted.NextOffset == nil || *fitted.NextOffset != 3 {
			t.Fatalf("fitted NextOffset = %v, want 3", fitted.NextOffset)
		}
		if !strings.Contains(rendered, "next_offset: 3\n") {
			t.Fatalf("missing next_offset: 3 in header:\n%s", rendered[:300])
		}
		if strings.Contains(rendered, truncationNotice) {
			t.Fatal("whole-entry fitted page should not contain mid-entry truncation notice")
		}
		if !strings.Contains(rendered, "[2] assistant:") || strings.Contains(rendered, "[3] assistant:") {
			t.Fatal("expected entries 0..2 only")
		}
	})

	t.Run("paged transcript fits whole entries under 2000-line limit", func(t *testing.T) {
		entries := make([]madeleine.TranscriptEntry, 6)
		for i := range entries {
			entries[i] = madeleine.TranscriptEntry{
				Position: i * 10,
				Kind:     madeleine.TranscriptEntryAssistant,
				Text:     strings.Repeat("line\n", 500),
			}
		}
		rendered, fitted := RenderTranscript(madeleine.TranscriptView{
			EpisodeID:  "ep-lines",
			Entries:    entries,
			TotalCount: 60,
		})
		if lines := countLines(rendered); lines > maxOutputLines {
			t.Fatalf("rendered lines = %d, want <= %d", lines, maxOutputLines)
		}
		if len(fitted.Entries) != 3 {
			t.Fatalf("fitted entries = %d, want 3", len(fitted.Entries))
		}
		if fitted.NextOffset == nil || *fitted.NextOffset != 30 {
			t.Fatalf("fitted NextOffset = %v, want 30", fitted.NextOffset)
		}
		if strings.Contains(rendered, truncationNotice) {
			t.Fatal("whole-entry line-fitted page should not contain mid-entry truncation notice")
		}
	})

	t.Run("single oversized entry truncates cleanly and preserves next_offset", func(t *testing.T) {
		entries := []madeleine.TranscriptEntry{
			{Position: 0, Kind: madeleine.TranscriptEntryAssistant, Text: strings.Repeat("é<a&b>", 15000)},
			{Position: 1, Kind: madeleine.TranscriptEntryAssistant, Text: "second"},
		}
		rendered, fitted := RenderTranscript(madeleine.TranscriptView{
			EpisodeID:  "ep-huge",
			Entries:    entries,
			TotalCount: 2,
		})
		if len(rendered) > maxOutputBytes {
			t.Fatalf("rendered length = %d, want <= %d", len(rendered), maxOutputBytes)
		}
		if !utf8.ValidString(rendered) {
			t.Fatal("truncated output is not valid UTF-8")
		}
		if len(fitted.Entries) != 1 || fitted.NextOffset == nil || *fitted.NextOffset != 1 {
			t.Fatalf("unexpected fitted view: %+v", fitted)
		}
		if !strings.Contains(rendered, "next_offset: 1\n") {
			t.Fatalf("expected next_offset: 1 in header:\n%s", rendered[:300])
		}
		if !strings.Contains(rendered, "é&lt;a&amp;b&gt;") {
			t.Fatal("expected partial content from the oversized line to be preserved")
		}
		if !strings.Contains(rendered, truncationNotice) || !strings.HasSuffix(rendered, "\n</madeleine-transcript>") {
			t.Fatal("truncated output lost notice or closing tag")
		}
		beforeNotice, _, ok := strings.Cut(rendered, "\n"+truncationNotice)
		if !ok {
			t.Fatal("missing truncation notice separator")
		}
		if amp := strings.LastIndexByte(beforeNotice, '&'); amp >= 0 && len(beforeNotice)-amp <= 6 {
			if !strings.ContainsRune(beforeNotice[amp:], ';') {
				t.Fatalf("split XML entity at end of truncated body: %q", beforeNotice[amp:])
			}
		}
	})
}

func TestRenderSearch(t *testing.T) {
	t.Parallel()

	ts := time.Date(2026, 12, 10, 14, 0, 0, 0, time.UTC)

	t.Run("empty hits", func(t *testing.T) {
		got := RenderSearch(madeleine.SearchResult{
			Path:  "a/b.go",
			Query: `"timeout" & retry`,
		})
		if !strings.HasPrefix(got, `<madeleine-search trust="untrusted-data" path="a/b.go" query="&quot;timeout&quot; &amp; retry">`) {
			t.Fatalf("open tag mismatch:\n%s", got)
		}
		if !strings.Contains(got, "(no matching eligible episodes)") {
			t.Fatalf("missing empty notice:\n%s", got)
		}
	})

	t.Run("hits use canonical RFC3339 timestamps", func(t *testing.T) {
		got := RenderSearch(madeleine.SearchResult{
			Path:  "service.go",
			Query: "jitter",
			Hits: []madeleine.SearchHit{
				{
					EpisodeID: "ep-hit",
					EndedAt:   ts,
					Harness:   madeleine.HarnessAGY,
					Scope:     madeleine.ScopeLanded,
					L1:        "Added jitter.",
					Entries: []madeleine.TranscriptEntry{
						{Position: 4, Kind: madeleine.TranscriptEntryAssistant, Text: "Use jitter.", Matched: true},
					},
				},
			},
		})
		for _, want := range []string{
			"episode ep-hit (2026-12-10T14:00:00Z, agy, landed):\nl1: Added jitter.\n",
			"[4] assistant [match]:\nUse jitter.",
			"</madeleine-search>",
		} {
			if !strings.Contains(got, want) {
				t.Fatalf("RenderSearch missing %q in:\n%s", want, got)
			}
		}
	})

	t.Run("repo-wide scope and summary-matched hits", func(t *testing.T) {
		got := RenderSearch(madeleine.SearchResult{
			RepositoryLabel: "github.com/acme/app",
			Query:           "circuit breaker",
			Hits: []madeleine.SearchHit{
				{
					EpisodeID:      "ep-l1",
					EndedAt:        ts,
					Harness:        madeleine.HarnessAGY,
					Scope:          madeleine.ScopeLanded,
					L1:             "Adopted circuit breaker.",
					SummarySnippet: "Adopted circuit breaker.",
				},
				{
					EpisodeID:      "ep-l2",
					EndedAt:        ts,
					Harness:        madeleine.HarnessPi,
					Scope:          madeleine.ScopeBranch,
					L1:             "Tuned upstream resilience.",
					SummarySnippet: "...Rejected retries in favor of circuit breaker threshold 5...",
					Entries: []madeleine.TranscriptEntry{
						{Position: 2, Kind: madeleine.TranscriptEntryAssistant, Text: "Threshold set to 5.", Matched: true},
					},
				},
			},
		})
		for _, want := range []string{
			`<madeleine-search trust="untrusted-data" scope="repo" repository="github.com/acme/app" query="circuit breaker">`,
			"scope: repo\nrepository: github.com/acme/app\nquery: circuit breaker\n",
			"episode ep-l1 (2026-12-10T14:00:00Z, agy, landed):\nl1 [match]: Adopted circuit breaker.\n",
			"episode ep-l2 (2026-12-10T14:00:00Z, pi, branch):\nl1: Tuned upstream resilience.\nsummary [match]: ...Rejected retries in favor of circuit breaker threshold 5...\n",
			"[2] assistant [match]:\nThreshold set to 5.",
		} {
			if !strings.Contains(got, want) {
				t.Fatalf("RenderSearch repo-wide missing %q in:\n%s", want, got)
			}
		}
		if strings.Contains(got, "summary [match]: Adopted circuit breaker.") {
			t.Fatalf("l1-identical snippet should not be repeated:\n%s", got)
		}
	})
}

func TestRenderHistory(t *testing.T) {
	t.Parallel()

	ts := time.Date(2026, 12, 10, 14, 0, 0, 0, time.UTC)
	next := 20

	t.Run("path-scoped paginated history", func(t *testing.T) {
		got := RenderHistory(madeleine.HistoryResult{
			Path:       "dispatcher.go",
			TotalCount: 25,
			NextOffset: &next,
			Episodes: []madeleine.EpisodeSummary{
				{
					EpisodeID: "ep-1",
					EndedAt:   ts,
					Harness:   madeleine.HarnessAGY,
					Category:  madeleine.CategoryDecision,
					Scope:     madeleine.ScopeLanded,
					L1:        "Enforced <safe> header policy & retry cap.",
				},
			},
		})
		for _, want := range []string{
			`<madeleine-history trust="untrusted-data" path="dispatcher.go">`,
			"path: dispatcher.go\ntotal_episodes: 25\nnext_offset: 20\n",
			"episode ep-1 (2026-12-10T14:00:00Z, agy, landed, decision):\nl1: Enforced &lt;safe&gt; header policy &amp; retry cap.\n",
			"</madeleine-history>",
		} {
			if !strings.Contains(got, want) {
				t.Fatalf("RenderHistory missing %q in:\n%s", want, got)
			}
		}
	})

	t.Run("empty repo-wide history", func(t *testing.T) {
		got := RenderHistory(madeleine.HistoryResult{
			RepositoryLabel: "github.com/acme/app",
		})
		if !strings.HasPrefix(got, `<madeleine-history trust="untrusted-data" scope="repo" repository="github.com/acme/app">`) ||
			!strings.Contains(got, "total_episodes: 0\n") ||
			!strings.Contains(got, "(no eligible episodes)") {
			t.Fatalf("empty RenderHistory mismatch:\n%s", got)
		}
	})
}
