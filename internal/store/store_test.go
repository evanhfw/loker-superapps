package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"slices"
	"testing"
)

func TestOpenTwice(t *testing.T) {
	file := filepath.Join(t.TempDir(), "sub dir?#", "loker.db")
	for range 2 {
		conn, err := Open(file)
		if err != nil {
			t.Fatal(err)
		}
		var versions, fk int
		var mode string
		for q, dst := range map[string]any{
			"SELECT COUNT(*) FROM schema_version": &versions,
			"PRAGMA foreign_keys":                 &fk,
			"PRAGMA journal_mode":                 &mode,
		} {
			if err := conn.QueryRow(q).Scan(dst); err != nil {
				t.Fatal(err)
			}
		}
		if versions != 3 || fk != 1 || mode != "wal" {
			t.Errorf("versions=%d foreign_keys=%d journal_mode=%s", versions, fk, mode)
		}
		if err := New(conn).InsertEvent(context.Background(), InsertEventParams{ID: NewID(), Actor: "cron", Type: "test", Ref: sql.NullString{}}); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Exec("DELETE FROM events"); err == nil {
			t.Error("events must be append-only")
		}
		if err := conn.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSearch(t *testing.T) {
	conn, err := Open(filepath.Join(t.TempDir(), "loker.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	exec := func(q string) {
		t.Helper()
		if _, err := conn.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	search := func(q string, want ...string) {
		t.Helper()
		got, err := SearchJobIDs(context.Background(), conn, q, 10)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("search %q = %v, %v; want %v", q, got, err, want)
		}
	}
	exec(`INSERT INTO jobs (id, url, title, company) VALUES ('a', 'u1', 'AI Engineer', 'ICUBE'), ('b', 'u2', 'Data Analyst', NULL)`)
	search("engi icube", "a")
	search(`c++ "quoted AND (`)
	search("  ")
	exec(`UPDATE jobs SET title = 'ML Researcher' WHERE id = 'a'`)
	search("engineer")
	search("researcher", "a")
	exec(`UPDATE jobs SET deleted_at = '2026-01-01T00:00:00Z' WHERE id = 'a'`)
	search("researcher")
	exec(`DELETE FROM jobs WHERE id = 'b'`)
	search("analyst")
	exec(`INSERT INTO jobs_fts(jobs_fts, rank) VALUES ('integrity-check', 1)`)
}
