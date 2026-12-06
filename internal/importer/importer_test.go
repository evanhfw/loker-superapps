package importer

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"loker/internal/store"
)

func write(t *testing.T, dir, name, body string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	// Rename, so a running scanner never sees a half-written file.
	if err := os.WriteFile(path+".tmp", []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".tmp", path); err != nil {
		t.Fatal(err)
	}
}

// fixture is a synthetic loker_state folder and an empty database.
func fixture(t *testing.T) (*sql.DB, string) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	dir := t.TempDir()
	// u/b is only skipped by the first session and only listed by the second.
	write(t, dir, "sessions/20260101-080000.json", `{"created_at":"2026-01-01T08:00:00+07:00","kind":"auto","stats":{"baru":1},"filtered":[],
		"candidates":[{"url":"u/a","title":"A old","company":"Acme","id":"1","score":5,"extra":["x"]},{"url":"","title":"no url"}]}`)
	write(t, dir, "sessions/20260101-080000.verdicts.json", `{"digest_md":"d1","picks":[{"url":"u/p","title":"P","reason":"good"}],
		"skips":[{"url":"u/b","title":"B","reason":"senior"},{"url":"u/a","title":"A","reason":"no"},{"url":"u/none","title":"N","reason":"?"}]}`)
	write(t, dir, "sessions/20260102-080000.json", `{"created_at":"2026-01-02T08:00:00+07:00","kind":"auto",
		"candidates":[{"url":"u/a","title":"A new"},{"url":"u/b","title":"B"}]}`)
	write(t, dir, "sessions/20260103-080000-bf.json", `{"created_at":"2026-01-03T08:00:00+07:00","kind":"backfill","digest_md":"bf",
		"candidates":[{"url":"u/c","title":"C","reason":"fit","rank":1,"picked":true}]}`)
	write(t, dir, "sessions/_supp.json", `[1]`)
	write(t, dir, "watchlist.json", `{"items":[{"id":"w1","company":"Acme","role":"MT","eligibility":"S1","source":"u/w","status":"skipped","best_fit":"x"}]}`)
	write(t, dir, "applications.json", `{"applications":[{"company":"Acme","role":"R","stage":"Final interview (on-site)","status":"in_progress","notes":"n"},
		{"company":"Beta","role":"R","stage":"materials ready","status":"preparing"}]}`)
	write(t, dir, "actions/x1.json", `{"id":"x1","action":"cv","url":"u/a","status":"proposed","created_at":"2026-01-01T09:00:00+07:00"}`)
	write(t, dir, "actions/x1.usage.json", `{"total_tokens":1}`)
	write(t, dir, "actions/x1.log", `log`)
	return db, dir
}

// dump returns the rows of a single-column query joined with ";".
func dump(t *testing.T, db *sql.DB, query string) string {
	t.Helper()
	rows, err := db.Query(query)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s sql.NullString
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s.String)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return strings.Join(out, ";")
}

func check(t *testing.T, db *sql.DB, query, want string) {
	t.Helper()
	if got := dump(t, db, query); got != want {
		t.Errorf("%s\n got %q\nwant %q", query, got, want)
	}
}

const jobRows = `SELECT concat_ws('|', url, title, company, session_id, verdict, verdict_reason, verdict_rank, verdict_session_id, version) FROM jobs ORDER BY url`

func TestImport(t *testing.T) {
	ctx := context.Background()
	db, dir := fixture(t)

	dry, err := Import(ctx, db, dir, Options{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	check(t, db, `SELECT (SELECT COUNT(*) FROM sessions) + (SELECT COUNT(*) FROM jobs) + (SELECT COUNT(*) FROM actions)`, "0")

	first, err := Import(ctx, db, dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	want := "map[actions:1 applications:2 job_sightings:6 jobs:4 notes:2 sessions:3 steps:1 watch_items:1]"
	if got := fmt.Sprint(first.Rows); got != want || fmt.Sprint(dry.Rows) != want {
		t.Errorf("rows %s, dry %v", got, dry.Rows)
	}
	if s := strings.Join(first.Skipped, "\n"); len(first.Skipped) != 3 || !strings.Contains(s, "u/none") || !strings.Contains(s, "no url") || !strings.Contains(s, "_supp") {
		t.Errorf("skipped: %s", s)
	}
	check(t, db, `SELECT concat_ws('|', url, title, company, session_id, verdict, verdict_reason, verdict_rank, verdict_session_id) FROM jobs ORDER BY url`,
		"u/a|A new|Acme|20260101-080000|skipped|no|20260101-080000;"+
			"u/b|B|20260101-080000|skipped|senior|20260101-080000;"+
			"u/c|C|20260103-080000-bf|picked|fit|1|20260103-080000-bf;"+
			"u/p|P|20260101-080000|picked|good|1|20260101-080000")
	check(t, db, `SELECT concat_ws('|', created_at, digest_md) FROM sessions ORDER BY id LIMIT 1`, "2026-01-01T01:00:00Z|d1")
	check(t, db, `SELECT concat_ws('|', external_id, score, extra) FROM jobs WHERE url = 'u/a'`, `1|5|["x"]`)
	check(t, db, `SELECT concat_ws('|', a.company, s.label, s.phase) FROM applications a LEFT JOIN steps s ON s.id = a.current_step_id ORDER BY 1`,
		"Acme|Final interview (on-site)|interview;Beta")
	check(t, db, `SELECT concat_ws('|', legacy_id, url, gates, status, extra) FROM watch_items`, `w1|u/w|"S1"|skipped|{"best_fit":"x"}`)
	check(t, db, `SELECT concat_ws('|', kind, status, created_at, ref = 'job:' || (SELECT id FROM jobs WHERE url = 'u/a'), json_array_length(payload, '$.files')) FROM actions`,
		"write_cv|proposed|2026-01-01T02:00:00Z|1|2")

	// A second import changes nothing, and app edits survive.
	if _, err := db.Exec(`UPDATE watch_items SET status = 'done', version = 2`); err != nil {
		t.Fatal(err)
	}
	before := dump(t, db, jobRows)
	second, err := Import(ctx, db, dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(second.Rows) != want {
		t.Errorf("second import rows %v", second.Rows)
	}
	// Verdicts are cleared and re-derived in memory only, so versions stay.
	check(t, db, jobRows, before)
	check(t, db, `SELECT status FROM watch_items`, "done")

	if _, err := Import(ctx, db, t.TempDir(), Options{}); err == nil {
		t.Error("wrong folder must fail")
	}
}

func TestRun(t *testing.T) {
	db, dir := fixture(t)
	write(t, dir, "sessions/20260104-080000.json", `{broken`)
	write(t, dir, "sessions/odd.json", `{}`)
	write(t, dir, "sessions/20260102-080000.verdicts.json", `[]`)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- Run(ctx, db, dir, 10*time.Millisecond) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	wait := func(query, want string) {
		t.Helper()
		for end := time.Now().Add(5 * time.Second); dump(t, db, query) != want; time.Sleep(10 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("%s: got %q, want %q", query, dump(t, db, query), want)
			}
		}
	}
	const events = `SELECT COUNT(*) FROM events WHERE type = 'session.ingested' AND actor = 'cron'`
	wait(events, "3")
	time.Sleep(50 * time.Millisecond) // several scans: nothing may repeat
	check(t, db, events, "3")
	check(t, db, `SELECT ref FROM notifications ORDER BY ref`,
		"file:sessions/20260102-080000.verdicts.json;file:sessions/20260104-080000.json;file:sessions/odd.json")

	write(t, dir, "sessions/20260102-080000.verdicts.json", `{"picks":[{"url":"u/a","title":"A","reason":"now"}],"skips":[]}`)
	wait(`SELECT concat_ws('|', verdict, verdict_reason) FROM jobs WHERE url = 'u/a'`, "picked|now")
	check(t, db, events, "4")
}
