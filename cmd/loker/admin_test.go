package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"loker/internal/api"
	"loker/internal/store"
	"loker/web"
)

func TestTokenCreateAndAuth(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("LOKER_DB", filepath.Join(dir, "loker.db"))
	ctx := context.Background()
	file := filepath.Join(dir, "loker", "token-hermes")
	create := func() string {
		t.Helper()
		if err := runAdmin(ctx, []string{"token", "create", "hermes"}); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(file)
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("token file: %v, %v", info, err)
		}
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(b))
	}
	old := create()
	if err := os.Chmod(file, 0o644); err != nil {
		t.Fatal(err)
	}
	token := create()
	if err := runAdmin(ctx, []string{"token", "create", "../evil"}); err == nil {
		t.Error("unknown actor accepted")
	}

	db, err := store.Open(filepath.Join(dir, "loker.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var stored string
	if err := db.QueryRow("SELECT token_hash FROM actors WHERE name = 'hermes'").Scan(&stored); err != nil || stored != api.HashToken(token) {
		t.Fatalf("stored %q, %v; want the hash", stored, err)
	}
	h := api.New(api.Config{DB: db, UI: web.FS, Port: "9140"})
	check := func(method, auth string, want int) {
		t.Helper()
		req := httptest.NewRequest(method, "http://127.0.0.1:9140/api/v1/stats", nil)
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("%s %q = %d, want %d: %s", method, auth, rec.Code, want, rec.Body)
		}
		if want == http.StatusUnauthorized && rec.Header().Get("Content-Type") != "application/problem+json" {
			t.Errorf("%s %q: content type %s", method, auth, rec.Header().Get("Content-Type"))
		}
	}
	check("GET", "", 200)
	check("HEAD", "", 200)
	check("GET", "Bearer "+token, 200)
	check("GET", "Bearer "+old, 401)
	check("GET", "Bearer nope", 401)
	check("GET", "Basic "+token, 401)
	check("POST", "", 403) // a write without token or Origin
	check("DELETE", "Bearer nope", 401)
	check("POST", "Bearer "+token, 405) // authenticated; stats is read only
	if _, err := db.Exec("UPDATE actors SET revoked_at = '2026-01-01T00:00:00Z'"); err != nil {
		t.Fatal(err)
	}
	check("GET", "Bearer "+token, 401)
}

func TestBackup(t *testing.T) {
	file, dir := filepath.Join(t.TempDir(), "loker.db"), filepath.Join(t.TempDir(), "backups")
	now := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	if err := backup(t.Context(), file, dir, now); err == nil {
		t.Fatal("backup of a missing database")
	}
	if _, err := os.Stat(file); err == nil {
		t.Fatal("backup created the database")
	}
	db, err := store.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() // stays open: the server runs during a backup
	if _, err := db.Exec(`INSERT INTO jobs (id, url, title) VALUES ('j1', 'https://example.test/1', 'x')`); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"loker-2026-12-06.db", "loker-2026-12-07.db", "other-2020-01-01.db", "loker-old.db"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 { // a second run of the day replaces the first
		if err := backup(t.Context(), file, dir, now); err != nil {
			t.Fatal(err)
		}
	}
	var names []string
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if want := "loker-2026-12-07.db loker-2026-12-20.db loker-old.db other-2020-01-01.db"; strings.Join(names, " ") != want {
		t.Fatalf("files %v, want %s", names, want)
	}
	copied := filepath.Join(dir, "loker-2026-12-20.db")
	if info, err := os.Stat(copied); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatal(info, err)
	}
	c, err := store.Open(copied)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	var n int
	if err := c.QueryRow(`SELECT COUNT(*) FROM jobs`).Scan(&n); err != nil || n != 1 {
		t.Fatal(n, err)
	}
}
