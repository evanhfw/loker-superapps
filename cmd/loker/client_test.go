package main

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"loker/internal/api"
	"loker/internal/service"
	"loker/internal/store"
)

func lokerctl(line ...string) (map[string]any, string, error) {
	var out strings.Builder
	err := runClient(context.Background(), line[0], line[1:], &out)
	var v map[string]any
	_ = json.Unmarshal([]byte(out.String()), &v)
	return v, out.String(), err
}

func TestClient(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "loker.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`INSERT INTO actors (name, token_hash) VALUES ('hermes', ?)`, api.HashToken("secret")); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO jobs (id, url, title) VALUES ('j1', 'https://example.test/1', ?)`, "Dev \x1b[2J"); err != nil {
		t.Fatal(err)
	}
	state := t.TempDir()
	if err := os.Mkdir(filepath.Join(state, "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(nil)
	_, port, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	srv.Config.Handler = api.New(api.Config{DB: db, Service: service.New(db), UI: fstest.MapFS{}, Port: port, StateDir: state})
	srv.Start()
	t.Cleanup(srv.Close)
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LOKER_URL", srv.URL)
	t.Setenv("LOKER_TOKEN_FILE", token)

	ok := func(line ...string) map[string]any {
		t.Helper()
		v, _, err := lokerctl(line...)
		if err != nil {
			t.Fatalf("%v: %v", line, err)
		}
		return v
	}
	count := func(line ...string) int {
		t.Helper()
		items, _ := ok(line...)["items"].([]any)
		return len(items)
	}

	ok("sessions", "ingest")
	ok("sessions", "list")
	if n := count("jobs", "list", "--new"); n != 1 {
		t.Fatalf("new jobs = %d", n)
	}
	ok("jobs", "triage", "j1", "reject", "--reason", "jauh")
	if n := count("jobs", "list", "--new"); n != 0 {
		t.Fatalf("new jobs after triage = %d", n)
	}
	ok("jobs", "untriage", "j1")
	if _, table, err := lokerctl("jobs", "list", "--human"); err != nil || strings.Contains(table, "\x1b") || !strings.Contains(table, "Dev") {
		t.Fatalf("table %q, %v", table, err)
	}

	w := ok("watch", "add", "--company", "PT A", "--role", "Dev", "--salary-text", "x", "--flow", "Tes, Wawancara")["id"].(string)
	if n := count("watch", "list", "--due", "--json"); n != 1 {
		t.Fatalf("due = %d", n)
	}
	ok("watch", "snooze", w, "3d")
	if n := count("watch", "list", "--due", "--json"); n != 0 {
		t.Fatalf("due after snooze = %d", n)
	}
	ok("watch", "unsnooze", w)
	ok("watch", "skip", w, "--note", "nanti")
	ok("watch", "reopen", w)
	ok("watch", "done", w)
	ok("watch", "reopen", w)
	app := ok("watch", "convert", w)["application"].(map[string]any)["id"].(string)
	ok("app", "mark-sent", app)
	advanced := ok("app", "step", "advance", app)
	ok("app", "step", "set", app, advanced["current_step_id"].(string))
	ok("app", "note", app, "--", "--bukan flag")
	ok("doc", "link", app, "--cv", "r1")
	ok("app", "archive", app)
	ok("app", "unarchive", app)
	shown := ok("app", "show", app)
	if len(shown["notes"].([]any)) != 1 || len(shown["documents"].([]any)) != 1 {
		t.Fatalf("app = %v", shown)
	}
	if n := ok("notify", "halo", "--ref", "app:"+app); n["ref"] != "app:"+app {
		t.Fatalf("notification = %v", n)
	}
	act := ok("action", "request", "set_status", "--ref", "app:"+app)["action"].(map[string]any)["id"].(string)
	if n := count("action", "list", "--proposed"); n != 1 {
		t.Fatalf("proposed = %d", n)
	}
	if a := ok("action", "approve", act); a["status"] != "approved" {
		t.Fatalf("action = %v", a)
	}
	if _, _, err := lokerctl("action", "reject", act); err == nil || !strings.Contains(err.Error(), "/problems/already-decided") {
		t.Fatalf("second decision: %v", err)
	}
	if n := count("action", "list", "--proposed"); n != 0 {
		t.Fatalf("proposed after approve = %d", n)
	}
	var actor string
	if err := db.QueryRow(`SELECT actor FROM events WHERE type = 'notification.created'`).Scan(&actor); err != nil || actor != "hermes" {
		t.Fatalf("actor %q, %v", actor, err)
	}

	for _, c := range []struct {
		want string
		line []string
	}{
		{"/problems/not-found", []string{"app", "show", "nope"}},
		{"/problems/invalid-transition", []string{"watch", "unsnooze", w}},
		{"/problems/invalid-input", []string{"notify", "  "}},
		{"exactly one of", []string{"doc", "link", app}},
		{"usage: lokerctl watch done", []string{"watch", "done"}},
		{"lokerctl app step advance", []string{"app", "bogus"}},
	} {
		if _, _, err := lokerctl(c.line...); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v: %v, want %s", c.line, err, c.want)
		}
	}

	// Without any token file, reads work and writes are refused.
	t.Setenv("LOKER_TOKEN_FILE", "")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	ok("app", "list")
	if _, _, err := lokerctl("notify", "x"); err == nil || !strings.Contains(err.Error(), "forbidden-origin") {
		t.Errorf("anonymous write: %v", err)
	}
}

func TestClientPagesRedirectsAndSnooze(t *testing.T) {
	t.Setenv("LOKER_TOKEN_FILE", "")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	followed := false
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { followed = true }))
	defer target.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path != "/api/v1/applications":
			http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
		case r.URL.Query().Get("cursor") == "":
			io.WriteString(w, `{"items":[1],"next_cursor":"a"}`)
		default:
			io.WriteString(w, `{"items":[2],"next_cursor":null}`)
		}
	}))
	defer srv.Close()
	t.Setenv("LOKER_URL", srv.URL)
	if _, out, err := lokerctl("app", "list"); err != nil || out != "{\"items\":[1,2]}\n" {
		t.Fatalf("pages: %q, %v", out, err)
	}
	if _, _, err := lokerctl("app", "show", "x"); err == nil || followed {
		t.Fatalf("redirect: followed %v, %v", followed, err)
	}
	if got, err := snoozeDate("3d", time.Date(2026, 12, 30, 23, 0, 0, 0, time.UTC)); err != nil || got != "2027-01-02" {
		t.Fatal(got, err)
	}
}
