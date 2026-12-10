package store

import (
	"context"
	"sort"
	"strings"
)

type EpisodeSearchHitRecord struct {
	EpisodeID string
	Entries   []EpisodeEntryRecord
}

func (db *DB) PageEpisodeEntries(
	ctx context.Context,
	episodeID string,
	offset int,
	limit int,
) ([]EpisodeEntryRecord, error) {
	rows, err := db.db.QueryContext(ctx, `
		SELECT position, kind, text, meta_json
		FROM episode_entries
		WHERE episode_id = ? AND position >= ?
		ORDER BY position ASC
		LIMIT ?`,
		episodeID, offset, limit,
	)
	if err != nil {
		return nil, wrapSQLiteError(err)
	}
	defer rows.Close()

	var entries []EpisodeEntryRecord
	for rows.Next() {
		var entry EpisodeEntryRecord
		if err := rows.Scan(&entry.Position, &entry.Kind, &entry.Text, &entry.MetaJSON); err != nil {
			return nil, wrapSQLiteError(err)
		}
		entries = append(entries, entry)
	}
	return entries, wrapSQLiteError(rows.Err())
}

func (db *DB) SearchEpisodeEntriesFTS(
	ctx context.Context,
	episodeID string,
	rawQuery string,
	maxMatches int,
) ([]EpisodeEntryRecord, error) {
	ftsQuery := BuildFTSQuery(rawQuery)
	if ftsQuery == "" {
		return []EpisodeEntryRecord{}, nil
	}

	rows, err := db.db.QueryContext(ctx, `
		SELECT e.position
		FROM episode_entries_fts
		JOIN episode_entries e ON e.id = episode_entries_fts.rowid
		WHERE episode_entries_fts MATCH ? AND e.episode_id = ?
		ORDER BY bm25(episode_entries_fts), e.position ASC
		LIMIT ?`,
		ftsQuery, episodeID, maxMatches,
	)
	if err != nil {
		return nil, wrapSQLiteError(err)
	}
	defer rows.Close()

	matchedPositions := make(map[int]bool)
	for rows.Next() {
		var pos int
		if err := rows.Scan(&pos); err != nil {
			return nil, wrapSQLiteError(err)
		}
		matchedPositions[pos] = true
	}
	if err := rows.Err(); err != nil {
		return nil, wrapSQLiteError(err)
	}
	if len(matchedPositions) == 0 {
		return []EpisodeEntryRecord{}, nil
	}

	return db.loadEntriesWithNeighbors(ctx, episodeID, matchedPositions)
}

func (db *DB) SearchEligibleEpisodesFTS(
	ctx context.Context,
	episodeIDs []string,
	rawQuery string,
	maxMatches int,
) ([]EpisodeSearchHitRecord, error) {
	if len(episodeIDs) == 0 {
		return []EpisodeSearchHitRecord{}, nil
	}
	ftsQuery := BuildFTSQuery(rawQuery)
	if ftsQuery == "" {
		return []EpisodeSearchHitRecord{}, nil
	}

	args := make([]any, 0, len(episodeIDs)+2)
	args = append(args, ftsQuery)
	for _, id := range episodeIDs {
		args = append(args, id)
	}
	args = append(args, maxMatches)

	//nolint:gosec // placeholders are static question marks
	query := `
		SELECT e.episode_id, e.position
		FROM episode_entries_fts
		JOIN episode_entries e ON e.id = episode_entries_fts.rowid
		WHERE episode_entries_fts MATCH ?
		  AND e.episode_id IN (` + placeholders(len(episodeIDs)) + `)
		ORDER BY bm25(episode_entries_fts), e.position ASC
		LIMIT ?`
	rows, err := db.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, wrapSQLiteError(err)
	}
	defer rows.Close()

	var orderedEpisodeIDs []string
	matchedByEpisode := make(map[string]map[int]bool)
	for rows.Next() {
		var (
			episodeID string
			position  int
		)
		if err := rows.Scan(&episodeID, &position); err != nil {
			return nil, wrapSQLiteError(err)
		}
		positions, exists := matchedByEpisode[episodeID]
		if !exists {
			positions = make(map[int]bool)
			matchedByEpisode[episodeID] = positions
			orderedEpisodeIDs = append(orderedEpisodeIDs, episodeID)
		}
		positions[position] = true
	}
	if err := rows.Err(); err != nil {
		return nil, wrapSQLiteError(err)
	}

	hits := make([]EpisodeSearchHitRecord, 0, len(orderedEpisodeIDs))
	for _, episodeID := range orderedEpisodeIDs {
		entries, err := db.loadEntriesWithNeighbors(ctx, episodeID, matchedByEpisode[episodeID])
		if err != nil {
			return nil, err
		}
		if len(entries) > 0 {
			hits = append(hits, EpisodeSearchHitRecord{
				EpisodeID: episodeID,
				Entries:   entries,
			})
		}
	}
	return hits, nil
}

func (db *DB) loadEntriesWithNeighbors(
	ctx context.Context,
	episodeID string,
	matchedPositions map[int]bool,
) ([]EpisodeEntryRecord, error) {
	expandedSet := make(map[int]bool, len(matchedPositions)*3)
	for pos := range matchedPositions {
		if pos > 0 {
			expandedSet[pos-1] = true
		}
		expandedSet[pos] = true
		expandedSet[pos+1] = true
	}
	positions := make([]int, 0, len(expandedSet))
	for pos := range expandedSet {
		positions = append(positions, pos)
	}
	sort.Ints(positions)

	args := make([]any, 0, len(positions)+1)
	args = append(args, episodeID)
	for _, pos := range positions {
		args = append(args, pos)
	}
	//nolint:gosec // placeholders are static question marks
	query := `
		SELECT position, kind, text, meta_json
		FROM episode_entries
		WHERE episode_id = ? AND position IN (` + placeholders(len(positions)) + `)
		ORDER BY position ASC`
	rows, err := db.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, wrapSQLiteError(err)
	}
	defer rows.Close()

	var entries []EpisodeEntryRecord
	for rows.Next() {
		var entry EpisodeEntryRecord
		if err := rows.Scan(&entry.Position, &entry.Kind, &entry.Text, &entry.MetaJSON); err != nil {
			return nil, wrapSQLiteError(err)
		}
		entry.Matched = matchedPositions[entry.Position]
		entries = append(entries, entry)
	}
	return entries, wrapSQLiteError(rows.Err())
}

// BuildFTSQuery turns an arbitrary query string into a safe FTS5 MATCH expression
// by quoting terms (preserving double-quoted phrases and explicit OR operators).
func BuildFTSQuery(raw string) string {
	tokens := splitQueryTokens(raw)
	if len(tokens) == 0 {
		return ""
	}
	parts := make([]string, 0, len(tokens))
	for i, tok := range tokens {
		if tok.isOperator && tok.value == "OR" && i > 0 && i < len(tokens)-1 && len(parts) > 0 && parts[len(parts)-1] != "OR" {
			parts = append(parts, "OR")
			continue
		}
		escaped := strings.ReplaceAll(tok.value, `"`, `""`)
		if strings.TrimSpace(escaped) == "" {
			continue
		}
		parts = append(parts, `"`+escaped+`"`)
	}
	for len(parts) > 0 && parts[len(parts)-1] == "OR" {
		parts = parts[:len(parts)-1]
	}
	return strings.Join(parts, " ")
}

type queryToken struct {
	value      string
	isOperator bool
}

func splitQueryTokens(raw string) []queryToken {
	var (
		tokens  []queryToken
		current strings.Builder
		inQuote bool
	)
	flush := func(quoted bool) {
		val := strings.TrimSpace(current.String())
		current.Reset()
		if val == "" {
			return
		}
		tokens = append(tokens, queryToken{
			value:      val,
			isOperator: !quoted && val == "OR",
		})
	}
	for _, r := range raw {
		switch r {
		case '"':
			if inQuote {
				flush(true)
				inQuote = false
			} else {
				flush(false)
				inQuote = true
			}
		case ' ', '\t', '\n', '\r':
			if inQuote {
				current.WriteRune(r)
			} else {
				flush(false)
			}
		default:
			current.WriteRune(r)
		}
	}
	flush(inQuote)
	return tokens
}
