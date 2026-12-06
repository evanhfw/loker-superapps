package store

import (
	"context"
	"strings"
)

// FTSQuery turns user input into a safe FTS5 query: every word must prefix-match.
func FTSQuery(input string) string {
	words := strings.Fields(input)
	for i, w := range words {
		words[i] = `"` + strings.ReplaceAll(w, `"`, `""`) + `"*`
	}
	return strings.Join(words, " ")
}

// SearchJobIDs returns ids of live jobs whose title or company match input, best match first.
// Hand-written: sqlc cannot parse a MATCH against the whole FTS5 table.
func SearchJobIDs(ctx context.Context, db DBTX, input string, limit int) ([]string, error) {
	q := FTSQuery(input)
	if q == "" {
		return nil, nil
	}
	rows, err := db.QueryContext(ctx, `SELECT jobs.id FROM jobs_fts
		JOIN jobs ON jobs.rid = jobs_fts.rowid
		WHERE jobs_fts MATCH ? AND jobs.deleted_at IS NULL
		ORDER BY jobs_fts.rank LIMIT ?`, q, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
