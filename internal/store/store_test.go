package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

func TestOpenMigratesAndReopensStore(t *testing.T) {
	t.Parallel()

	home := filepath.Join(t.TempDir(), "private", "madeleine")
	database := openTestStore(t, home)

	if _, err := os.Stat(filepath.Join(home, databaseName)); err != nil {
		t.Fatalf("database file: %v", err)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(home)
		if err != nil {
			t.Fatal(err)
		}
		if permissions := info.Mode().Perm(); permissions != 0o700 {
			t.Fatalf("home permissions = %o, want 700", permissions)
		}
	}

	var appliedAt string
	if err := database.db.QueryRow("SELECT applied_at FROM schema_migrations WHERE version = 1").Scan(&appliedAt); err != nil {
		t.Fatalf("read migration: %v", err)
	}
	if err := database.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	if err := database.Close(); err != nil {
		t.Fatalf("close store again: %v", err)
	}

	reopened := openTestStore(t, home)
	var reappliedAt string
	if err := reopened.db.QueryRow("SELECT applied_at FROM schema_migrations WHERE version = 1").Scan(&reappliedAt); err != nil {
		t.Fatalf("read reopened migration: %v", err)
	}
	if reappliedAt != appliedAt {
		t.Fatalf("migration timestamp changed from %q to %q", appliedAt, reappliedAt)
	}

	for _, table := range []string{
		"repositories", "repository_aliases", "conversations",
		"episodes", "episodes_fts", "episode_entries", "episode_entries_fts",
		"episode_files", "episode_commits",
	} {
		if !databaseObjectExists(t, reopened.db, "table", table) {
			t.Errorf("table %q does not exist", table)
		}
	}

	if err := reopened.Close(); err != nil {
		t.Fatalf("close before deletion: %v", err)
	}
	if err := os.Remove(filepath.Join(home, databaseName)); err != nil {
		t.Fatalf("delete database: %v", err)
	}
	fresh := openTestStore(t, home)
	defer fresh.Close()
	version, err := fresh.SchemaVersion(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if version != 3 {
		t.Fatalf("fresh schema version = %d, want 3", version)
	}
}

func TestSchemaIndexes(t *testing.T) {
	t.Parallel()

	database := openTestStore(t, t.TempDir())
	defer database.Close()
	indexes := []string{
		"repository_aliases_repo_idx",
		"episodes_pending_idx",
		"episodes_conversation_idx",
		"episode_files_landed_lookup_idx",
		"episode_files_repo_path_idx",
		"episode_commits_unlanded_idx",
		"episode_commits_current_sha_idx",
		"episode_commits_episode_idx",
	}
	for _, index := range indexes {
		if !databaseObjectExists(t, database.db, "index", index) {
			t.Errorf("index %q does not exist", index)
		}
	}
}

func TestFTS5IndexesNeighborsAndCascadesOnDelete(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	database := openTestStore(t, t.TempDir())
	defer database.Close()

	now := time.Now().UTC()
	err := database.WithTransaction(ctx, func(tx *Tx) error {
		if _, err := tx.UpsertConversation(ctx, "conv-1", "pi", "ext-1", now); err != nil {
			return err
		}
		return tx.SaveEpisode(ctx, EpisodeRecord{
			ID:             "ep-1",
			ConversationID: "conv-1",
			BoundaryCursor: "cur-1",
			SummaryStatus:  "pending",
			StartedAt:      now,
			EndedAt:        now,
			CreatedAt:      now,
		}, []EpisodeEntryRecord{
			{Position: 0, Kind: "user", Text: "opening request"},
			{Position: 1, Kind: "assistant", Text: "before neighbor"},
			{Position: 2, Kind: "assistant", Text: "chosen exponential-backoff because origin/HEAD retries"},
			{Position: 3, Kind: "user", Text: "after neighbor"},
			{Position: 4, Kind: "assistant", Text: "unrelated closing remark"},
		}, nil, nil)
	})
	if err != nil {
		t.Fatal(err)
	}

	entries, err := database.SearchEpisodeEntriesFTS(ctx, "ep-1", "exponential-backoff origin/HEAD", 10)
	if err != nil {
		t.Fatalf("SearchEpisodeEntriesFTS: %v", err)
	}
	if len(entries) != 3 {
		t.Fatalf("len(entries) = %d, want 3 (matched + +/-1 neighbor): %#v", len(entries), entries)
	}
	if entries[0].Position != 1 || entries[0].Matched {
		t.Fatalf("entry[0] = %#v, want position 1 matched=false", entries[0])
	}
	if entries[1].Position != 2 || !entries[1].Matched {
		t.Fatalf("entry[1] = %#v, want position 2 matched=true", entries[1])
	}
	if entries[2].Position != 3 || entries[2].Matched {
		t.Fatalf("entry[2] = %#v, want position 3 matched=false", entries[2])
	}

	// Deleting episode cascades to episode_entries and removes rows from FTS5 index via trigger.
	if _, err := database.db.ExecContext(ctx, "DELETE FROM episodes WHERE id = 'ep-1'"); err != nil {
		t.Fatalf("delete episode: %v", err)
	}
	afterDelete, err := database.SearchEpisodeEntriesFTS(ctx, "ep-1", "exponential-backoff", 10)
	if err != nil {
		t.Fatalf("SearchEpisodeEntriesFTS after delete: %v", err)
	}
	if len(afterDelete) != 0 {
		t.Fatalf("entries after delete = %#v, want empty", afterDelete)
	}
	var ftsCount int
	if err := database.db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM episode_entries_fts WHERE episode_entries_fts MATCH '\"exponential-backoff\"'",
	).Scan(&ftsCount); err != nil {
		t.Fatalf("count fts rows: %v", err)
	}
	if ftsCount != 0 {
		t.Fatalf("fts count after cascade delete = %d, want 0", ftsCount)
	}
}

func TestEpisodesFTSMigrationBackfillTriggersAndMergedSearch(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	home := t.TempDir()
	dbPath := filepath.Join(home, databaseName)

	// Start with a v1-only database containing both a published and a pending episode.
	rawDB, err := openSQLite(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	v1SQL, err := embeddedMigrations.ReadFile("migrations/001_init.sql")
	if err != nil {
		t.Fatal(err)
	}
	v1Only := fstest.MapFS{
		"migrations/001_init.sql": {Data: v1SQL},
	}
	if err := migrate(ctx, rawDB, v1Only); err != nil {
		t.Fatalf("migrate v1: %v", err)
	}

	now := time.Now().UTC()
	nowStr := timestamp(now)
	if _, err := rawDB.ExecContext(ctx, `
		INSERT INTO conversations(id, harness, external_id, compaction_epoch, created_at, updated_at)
		VALUES ('conv-1', 'agy', 'ext-1', 0, ?, ?);
		INSERT INTO episodes(id, conversation_id, boundary_cursor, compaction_epoch, summary_status, l1, l2, started_at, ended_at, created_at, published_at)
		VALUES
			('ep-pub', 'conv-1', 'c1', 0, 'published', 'Adopted circuit breaker pattern.', 'Rejected naive retry loop because of cascading-meltdown-risk.', ?, ?, ?, ?),
			('ep-pend', 'conv-1', 'c2', 0, 'pending', NULL, NULL, ?, ?, ?, NULL);
		INSERT INTO episode_entries(episode_id, position, kind, text, meta_json)
		VALUES
			('ep-pub', 0, 'assistant', 'ordinary implementation turn', '{}'),
			('ep-pend', 0, 'assistant', 'discussing cascading-meltdown-risk in raw transcript', '{}');
	`, nowStr, nowStr, nowStr, nowStr, nowStr, nowStr, nowStr, nowStr, nowStr); err != nil {
		t.Fatalf("seed v1 data: %v", err)
	}
	if err := rawDB.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopening via Open applies 002_episodes_fts.sql and rebuilds episodes_fts.
	database := openTestStore(t, home)
	defer database.Close()

	// SearchEligibleEpisodesFTS finds both the summary-only hit (ep-pub) and the entry-only hit (ep-pend).
	hits, err := database.SearchEligibleEpisodesFTS(ctx, []string{"ep-pub", "ep-pend"}, "cascading-meltdown-risk", 10)
	if err != nil {
		t.Fatalf("SearchEligibleEpisodesFTS: %v", err)
	}
	if len(hits) != 2 {
		t.Fatalf("hits = %#v, want 2 hits", hits)
	}
	hitsByID := make(map[string]EpisodeSearchHitRecord, len(hits))
	for _, h := range hits {
		hitsByID[h.EpisodeID] = h
	}
	if !strings.Contains(hitsByID["ep-pub"].SummarySnippet, "cascading-meltdown-risk") || len(hitsByID["ep-pub"].Entries) != 0 {
		t.Fatalf("ep-pub hit = %#v, want SummarySnippet containing match and 0 entries", hitsByID["ep-pub"])
	}
	if hitsByID["ep-pend"].SummarySnippet != "" || len(hitsByID["ep-pend"].Entries) != 1 {
		t.Fatalf("ep-pend hit = %#v, want empty SummarySnippet and 1 entry", hitsByID["ep-pend"])
	}

	// Pre-migration episodes receive default category 'change' from 003_episode_category.sql.
	preMigrated, found, err := database.GetEpisode(ctx, "ep-pub")
	if err != nil || !found || preMigrated.Category != "change" {
		t.Fatalf("pre-migration ep-pub category = %q (found=%v, err=%v), want change", preMigrated.Category, found, err)
	}

	// Publishing ep-pend updates episodes_fts via trigger so it now matches both summary and transcript,
	// and persists its category.
	if err := database.WithTransaction(ctx, func(tx *Tx) error {
		published, err := tx.PublishEpisodeSummary(ctx, "ep-pend", "Prevented cascading-meltdown-risk.", "Full rationale.", "incident", now)
		if err != nil || !published {
			t.Fatalf("PublishEpisodeSummary = %v, %v", published, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	publishedRec, found, err := database.GetEpisode(ctx, "ep-pend")
	if err != nil || !found || publishedRec.Category != "incident" {
		t.Fatalf("published ep-pend category = %q (found=%v, err=%v), want incident", publishedRec.Category, found, err)
	}
	combinedHits, err := database.SearchEligibleEpisodesFTS(ctx, []string{"ep-pend"}, "cascading-meltdown-risk", 10)
	if err != nil {
		t.Fatalf("combined search: %v", err)
	}
	if len(combinedHits) != 1 || !strings.Contains(combinedHits[0].SummarySnippet, "cascading-meltdown-risk") || len(combinedHits[0].Entries) != 1 {
		t.Fatalf("combinedHits = %#v, want SummarySnippet containing match and 1 entry", combinedHits)
	}

	// Deleting an episode cleans episodes_fts and passes FTS5 integrity-check.
	if _, err := database.db.ExecContext(ctx, "DELETE FROM episodes WHERE id = 'ep-pub'"); err != nil {
		t.Fatalf("delete episode: %v", err)
	}
	if _, err := database.db.ExecContext(ctx, "INSERT INTO episodes_fts(episodes_fts) VALUES('integrity-check')"); err != nil {
		t.Fatalf("episodes_fts integrity-check failed: %v", err)
	}
}

func TestFoldLandedEpisodesMergesAcrossBatchesAndPreservesFTSIntegrity(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	database := openTestStore(t, t.TempDir())
	defer database.Close()

	t1 := time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 2, 1, 11, 0, 0, 0, time.UTC)
	t3 := time.Date(2026, 2, 1, 12, 0, 0, 0, time.UTC)
	landed := "squash-sha-1"
	l1First := "Feature intent L1."
	l2First := "First slice L2 rationale."
	l1Second := "Simplify L1."
	l2Second := "Second slice L2 rationale."
	l1Third := "Testify L1."
	l2Third := "Third slice L2 rationale."

	err := database.WithTransaction(ctx, func(tx *Tx) error {
		if _, err := tx.EnsureRepository(ctx, "repo-1", []RepositoryAlias{{Kind: "worktree_root", Value: "/repo"}}, t1); err != nil {
			return err
		}
		if _, err := tx.UpsertConversation(ctx, "conv-1", "agy", "ext-1", t1); err != nil {
			return err
		}
		if err := tx.SaveEpisode(ctx, EpisodeRecord{
			ID: "ep-1", ConversationID: "conv-1", BoundaryCursor: "step:10",
			SummaryStatus: "published", Category: "decision", L1: &l1First, L2: &l2First,
			StartedAt: t1, EndedAt: t1, CreatedAt: t1, PublishedAt: &t1,
		}, []EpisodeEntryRecord{
			{Position: 0, Kind: "assistant", Text: "ep1-entry-token"},
		}, []EpisodeFileRecord{
			{EpisodeID: "ep-1", RepositoryID: "repo-1", Path: "shared.go", Landed: true},
			{EpisodeID: "ep-1", RepositoryID: "repo-1", Path: "reverted.go", Landed: false},
		}, []EpisodeCommitRecord{
			{RepositoryID: "repo-1", EpisodeID: "ep-1", OriginalSHA: "c1", CurrentSHA: "c1", LandedSHA: &landed, ObservedAt: t1},
		}); err != nil {
			return err
		}
		if err := tx.SaveEpisode(ctx, EpisodeRecord{
			ID: "ep-2", ConversationID: "conv-1", BoundaryCursor: "step:20",
			SummaryStatus: "published", Category: "routine", L1: &l1Second, L2: &l2Second,
			StartedAt: t2, EndedAt: t2, CreatedAt: t2, PublishedAt: &t2,
		}, []EpisodeEntryRecord{
			{Position: 0, Kind: "assistant", Text: "ep2-entry-token"},
		}, []EpisodeFileRecord{
			{EpisodeID: "ep-2", RepositoryID: "repo-1", Path: "shared.go", Landed: true},
			{EpisodeID: "ep-2", RepositoryID: "repo-1", Path: "helper.go", Landed: true},
		}, []EpisodeCommitRecord{
			{RepositoryID: "repo-1", EpisodeID: "ep-2", OriginalSHA: "c1", CurrentSHA: "c1", LandedSHA: &landed, ObservedAt: t2},
			{RepositoryID: "repo-1", EpisodeID: "ep-2", OriginalSHA: "c2", CurrentSHA: "c2", LandedSHA: &landed, ObservedAt: t2},
		}); err != nil {
			return err
		}
		// Batch 1 folds ep-1 (decision) + ep-2 (routine) into ep-fold-1 (carrying forward decision).
		folded, err := tx.FoldLandedEpisodes(ctx, "repo-1", landed, "ep-fold-1")
		if err != nil || !folded {
			t.Fatalf("first fold = (%v, %v), want (true, nil)", folded, err)
		}
		firstFolded, found, err := tx.GetEpisode(ctx, "ep-fold-1")
		if err != nil || !found || firstFolded.Category != "decision" {
			t.Fatalf("ep-fold-1 category = %q (found=%v, err=%v), want decision", firstFolded.Category, found, err)
		}

		// Batch 2 later lands ep-3 (incident) onto the same squash SHA and folds into ep-fold-2 (carrying forward incident).
		if err := tx.SaveEpisode(ctx, EpisodeRecord{
			ID: "ep-3", ConversationID: "conv-1", BoundaryCursor: "step:30",
			SummaryStatus: "published", Category: "incident", L1: &l1Third, L2: &l2Third,
			StartedAt: t3, EndedAt: t3, CreatedAt: t3, PublishedAt: &t3,
		}, []EpisodeEntryRecord{
			{Position: 0, Kind: "assistant", Text: "ep3-entry-token"},
		}, []EpisodeFileRecord{
			{EpisodeID: "ep-3", RepositoryID: "repo-1", Path: "test.go", Landed: true},
		}, []EpisodeCommitRecord{
			{RepositoryID: "repo-1", EpisodeID: "ep-3", OriginalSHA: "c3", CurrentSHA: "c3", LandedSHA: &landed, ObservedAt: t3},
		}); err != nil {
			return err
		}
		folded, err = tx.FoldLandedEpisodes(ctx, "repo-1", landed, "ep-fold-2")
		if err != nil || !folded {
			t.Fatalf("second fold = (%v, %v), want (true, nil)", folded, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	survivor, found, err := database.GetEpisode(ctx, "ep-fold-2")
	if err != nil || !found {
		t.Fatalf("GetEpisode(ep-fold-2) = (%#v, %v, %v)", survivor, found, err)
	}
	if survivor.BoundaryCursor != "step:30" || survivor.SummaryStatus != "pending" || survivor.Category != "incident" || !survivor.StartedAt.Equal(t1) || !survivor.EndedAt.Equal(t3) {
		t.Fatalf("survivor metadata = %#v", survivor)
	}
	if survivor.L1 == nil || *survivor.L1 != l1First {
		t.Fatalf("survivor L1 = %v, want earliest L1 %q", survivor.L1, l1First)
	}
	wantL2 := l2First + "\n\n---\n\n" + l2Second + "\n\n---\n\n" + l2Third
	if survivor.L2 == nil || *survivor.L2 != wantL2 {
		t.Fatalf("survivor L2 = %v, want %q", survivor.L2, wantL2)
	}
	if survivor.EntryCount != 3 || len(survivor.Commits) != 3 {
		t.Fatalf("survivor entries=%d commits=%d, want 3 and 3", survivor.EntryCount, len(survivor.Commits))
	}

	// Verify both FTS5 tables remain healthy and searchable for all folded content.
	for _, tbl := range []string{"episodes_fts", "episode_entries_fts"} {
		if _, err := database.db.ExecContext(ctx, "INSERT INTO "+tbl+"("+tbl+") VALUES('integrity-check')"); err != nil {
			t.Fatalf("%s integrity-check failed: %v", tbl, err)
		}
	}
	for _, token := range []string{"First slice L2 rationale", "ep1-entry-token", "ep2-entry-token", "ep3-entry-token"} {
		hits, err := database.SearchEligibleEpisodesFTS(ctx, []string{"ep-fold-2"}, token, 5)
		if err != nil || len(hits) != 1 || hits[0].EpisodeID != "ep-fold-2" {
			t.Fatalf("FTS search for %q = (%#v, %v)", token, hits, err)
		}
	}
}

func TestBuildFTSQuery(t *testing.T) {
	t.Parallel()

	tests := []struct {
		raw  string
		want string
	}{
		{raw: "", want: ""},
		{raw: "   ", want: ""},
		{raw: "retry backoff", want: `"retry" "backoff"`},
		{raw: "foo-bar origin/HEAD", want: `"foo-bar" "origin/HEAD"`},
		{raw: `"squash merge" OR rebase`, want: `"squash merge" OR "rebase"`},
		{raw: "OR leading", want: `"OR" "leading"`},
		{raw: "trailing OR", want: `"trailing" "OR"`},
	}
	for _, test := range tests {
		if got := buildFTSQuery(test.raw); got != test.want {
			t.Errorf("buildFTSQuery(%q) = %q, want %q", test.raw, got, test.want)
		}
	}
}

func TestOpenDoesNotFallBackWhenHomeCreationFails(t *testing.T) {
	t.Parallel()

	home := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(home, []byte("occupied"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Open(context.Background(), home)
	if err == nil || !strings.Contains(err.Error(), "create store home") {
		t.Fatalf("Open error = %v, want create store home error", err)
	}
}

func TestPlatformStoreHome(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		goos     string
		xdg      string
		userHome string
		want     string
		wantErr  bool
	}{
		{
			name: "macOS", goos: "darwin", xdg: "/ignored", userHome: "/Users/alex",
			want: filepath.Join("/Users/alex", "Library", "Application Support", "madeleine"),
		},
		{
			name: "Linux XDG", goos: "linux", xdg: "/data", userHome: "/home/alex",
			want: filepath.Join("/data", "madeleine"),
		},
		{
			name: "Linux fallback", goos: "linux", userHome: "/home/alex",
			want: filepath.Join("/home/alex", ".local", "share", "madeleine"),
		},
		{name: "unsupported", goos: "windows", userHome: `C:\Users\alex`, wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			got, err := platformHome(test.goos, test.xdg, test.userHome)
			if (err != nil) != test.wantErr {
				t.Fatalf("error = %v, wantErr %v", err, test.wantErr)
			}
			if got != test.want {
				t.Fatalf("home = %q, want %q", got, test.want)
			}
		})
	}
}

func TestEveryConnectionUsesRequiredSettings(t *testing.T) {
	t.Parallel()

	database := openTestStore(t, t.TempDir())
	defer database.Close()

	connections := make([]*sql.Conn, maxOpenConnections)
	for index := range connections {
		connection, err := database.db.Conn(context.Background())
		if err != nil {
			t.Fatalf("connection %d: %v", index, err)
		}
		connections[index] = connection
		defer connection.Close()
	}
	for index, connection := range connections {
		if err := verifySingleConnection(context.Background(), connection); err != nil {
			t.Errorf("connection %d: %v", index, err)
		}
	}
}

func TestConcurrentOpenAppliesFirstMigrationOnce(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	start := make(chan struct{})
	errorsByStore := make(chan error, 4)
	for range 4 {
		go func() {
			<-start
			database, err := Open(context.Background(), home)
			if err == nil {
				err = database.Close()
			}
			errorsByStore <- err
		}()
	}
	close(start)
	for range 4 {
		if err := <-errorsByStore; err != nil {
			t.Fatalf("concurrent Open: %v", err)
		}
	}

	database := openTestStore(t, home)
	defer database.Close()
	var count int
	if err := database.db.QueryRow("SELECT COUNT(*) FROM schema_migrations WHERE version = 1").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("migration rows = %d, want 1", count)
	}
}

func TestFailingMigrationRollsBackOnlyThatMigration(t *testing.T) {
	t.Parallel()

	db, err := openSQLite(filepath.Join(t.TempDir(), "fixture.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	migrations := fstest.MapFS{
		"migrations/001_stable.sql": {Data: []byte("CREATE TABLE stable (id INTEGER PRIMARY KEY);")},
		"migrations/002_fails.sql": {Data: []byte(`
			CREATE TABLE rolled_back (id INTEGER PRIMARY KEY);
			INSERT INTO table_that_does_not_exist(id) VALUES (1);
		`)},
	}
	err = migrate(context.Background(), db, migrations)
	if err == nil || !strings.Contains(err.Error(), "002_fails.sql") {
		t.Fatalf("migration error = %v, want failing migration context", err)
	}
	if !databaseObjectExists(t, db, "table", "stable") {
		t.Fatal("successful earlier migration was rolled back")
	}
	if databaseObjectExists(t, db, "table", "rolled_back") {
		t.Fatal("failed migration left its table behind")
	}
	var versions []int
	rows, err := db.Query("SELECT version FROM schema_migrations ORDER BY version")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var version int
		if err := rows.Scan(&version); err != nil {
			t.Fatal(err)
		}
		versions = append(versions, version)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(versions) != 1 || versions[0] != 1 {
		t.Fatalf("applied versions = %v, want [1]", versions)
	}
}

func TestOpenRejectsFutureMigrationVersion(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	database := openTestStore(t, home)
	if _, err := database.db.Exec(
		"INSERT INTO schema_migrations(version, applied_at) VALUES (?, ?)",
		5, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	_, err := Open(context.Background(), home)
	if err == nil || !strings.Contains(err.Error(), "newer than binary") {
		t.Fatalf("Open error = %v, want future version rejection", err)
	}
}

func openTestStore(t *testing.T, home string) *DB {
	t.Helper()
	database, err := Open(context.Background(), home)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return database
}

func verifySingleConnection(ctx context.Context, connection *sql.Conn) error {
	var journalMode string
	if err := connection.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journalMode); err != nil {
		return err
	}
	if !strings.EqualFold(journalMode, "wal") {
		return errors.New("journal mode is not WAL")
	}
	var foreignKeys, busyTimeout int
	if err := connection.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&foreignKeys); err != nil {
		return err
	}
	if err := connection.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&busyTimeout); err != nil {
		return err
	}
	if foreignKeys != 1 || busyTimeout != 5000 {
		return errors.New("connection pragmas are not configured")
	}
	return nil
}

func databaseObjectExists(t *testing.T, db *sql.DB, objectType, name string) bool {
	t.Helper()
	var count int
	if err := db.QueryRow(
		"SELECT COUNT(*) FROM sqlite_master WHERE type = ? AND name = ?",
		objectType, name).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count == 1
}

type fakeSQLiteCodeError struct{ code int }

func (e fakeSQLiteCodeError) Error() string { return "sqlite busy" }
func (e fakeSQLiteCodeError) Code() int     { return e.code }

func TestWrapSQLiteErrorMapsContentionToErrBusy(t *testing.T) {
	t.Parallel()

	for _, code := range []int{5, 6, 5 | (1 << 8), 6 | (2 << 8)} {
		wrapped := wrapSQLiteError(fakeSQLiteCodeError{code: code})
		if !errors.Is(wrapped, ErrBusy) {
			t.Errorf("wrapSQLiteError(code=%d) does not match ErrBusy: %v", code, wrapped)
		}
	}

	other := errors.New("other error")
	if wrapped := wrapSQLiteError(other); errors.Is(wrapped, ErrBusy) || !errors.Is(wrapped, other) {
		t.Fatalf("wrapSQLiteError(other) = %v, want original non-busy error", wrapped)
	}
	if wrapped := wrapSQLiteError(fakeSQLiteCodeError{code: 19}); errors.Is(wrapped, ErrBusy) {
		t.Fatalf("constraint error should not match ErrBusy: %v", wrapped)
	}
}
