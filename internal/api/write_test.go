package api

import (
	"bufio"
	"database/sql"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"loker/internal/service"
	"loker/internal/store"
)

const origin = "http://127.0.0.1:9140"

type env struct {
	t     *testing.T
	db    *sql.DB
	svc   *service.Service
	state string
	h     http.Handler
}

func newEnv(t *testing.T) env {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "loker.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(seed); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO actors (name, token_hash) VALUES ('hermes', ?)`, HashToken("secret")); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO notifications (id, body) VALUES ('m1', 'halo')`); err != nil {
		t.Fatal(err)
	}
	e := env{t: t, db: db, svc: service.New(db), state: t.TempDir()}
	e.h = New(Config{DB: db, Service: e.svc, UI: fstest.MapFS{}, Port: "9140", StateDir: e.state})
	return e
}

// do sends a browser request; headers are name/value pairs that override the defaults.
func (e env) do(method, path, body string, status int, headers ...string) map[string]any {
	e.t.Helper()
	req := httptest.NewRequest(method, origin+"/api/v1"+path, strings.NewReader(body))
	req.Header.Set("Origin", origin)
	for i := 0; i < len(headers); i += 2 {
		if headers[i] == "Host" {
			req.Host = headers[i+1]
		} else {
			req.Header.Set(headers[i], headers[i+1])
		}
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	if rec.Code != status {
		e.t.Fatalf("%s %s = %d, want %d: %s", method, path, rec.Code, status, rec.Body)
	}
	if status >= 400 && rec.Header().Get("Content-Type") != "application/problem+json" {
		e.t.Errorf("%s %s: content type %s", method, path, rec.Header().Get("Content-Type"))
	}
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return out
}

// at reads a dotted path of a JSON object.
func at(v map[string]any, path string) any {
	var cur any = v
	for _, k := range strings.Split(path, ".") {
		switch c := cur.(type) {
		case map[string]any:
			cur = c[k]
		case []any:
			i, err := strconv.Atoi(k)
			if err != nil || i >= len(c) {
				return nil
			}
			cur = c[i]
		}
	}
	return cur
}

func version(v map[string]any, path string) string {
	n, _ := at(v, path).(float64)
	return strconv.Itoa(int(n))
}

func problemType(t *testing.T, v map[string]any, want string) {
	t.Helper()
	if v["type"] != "/problems/"+want {
		t.Errorf("problem %v, want %s", v, want)
	}
}

func TestSecurity(t *testing.T) {
	e := newEnv(t)
	for _, host := range []string{"127.0.0.1:9140", "localhost:9140", "loker.example.com"} {
		e.do("GET", "/stats", "", 200, "Host", host)
	}
	for _, host := range []string{"evil.test", "127.0.0.1:9999", "127.0.0.1", "loker.example.com.evil.test"} {
		problemType(t, e.do("GET", "/stats", "", 403, "Host", host), "forbidden-host")
		e.do("POST", "/jobs/j1:triage", "{}", 403, "Host", host, "Authorization", "Bearer secret")
	}
	for _, o := range []string{"", "null", "https://evil.test", "http://loker.example.com", "https://127.0.0.1:9140", "http://127.0.0.1:9999"} {
		problemType(t, e.do("POST", "/jobs/j1:triage", `{"decision":"reject"}`, 403, "Origin", o), "forbidden-origin")
	}
	problemType(t, e.do("POST", "/jobs/j1:triage", `{"decision":"reject"}`, 401, "Authorization", "Bearer nope"), "unauthorized")
	e.do("GET", "/stats", "", 401, "Authorization", "Bearer nope")

	e.do("POST", "/jobs/j1:triage", `{"decision":"reject"}`, 200, "If-Match", "1", "Origin", "https://loker.example.com")
	e.do("POST", "/jobs/j3:triage", `{"decision":"reject"}`, 200, "If-Match", "1", "Origin", "", "Authorization", "Bearer secret")
	for ref, want := range map[string]string{"job:j1": "evan", "job:j3": "hermes"} {
		if got := at(e.do("GET", "/events?type=job.rejected&ref="+ref, "", 200), "items.0.actor"); got != want {
			t.Errorf("%s actor %v, want %s", ref, got, want)
		}
	}
}

func TestCommands(t *testing.T) {
	e := newEnv(t)

	// triage, version conflict and undo
	problemType(t, e.do("POST", "/jobs/j1:triage", `{"decision":"save"}`, 428), "precondition-required")
	problemType(t, e.do("POST", "/jobs/j1:triage", `{"decision":"save"}`, 412, "If-Match", "9"), "version-conflict")
	problemType(t, e.do("POST", "/jobs/j1:triage", `{"decision":"maybe"}`, 422, "If-Match", "1"), "invalid-input")
	problemType(t, e.do("POST", "/jobs/zz:triage", `{"decision":"save"}`, 404, "If-Match", "1"), "not-found")
	saved := e.do("POST", "/jobs/j1:triage", `{"decision":"save"}`, 200, "If-Match", `"1"`)
	problemType(t, e.do("POST", "/jobs/j1:triage", `{"decision":"save"}`, 409, "If-Match", version(saved, "job.version")), "invalid-transition")
	e.do("POST", "/jobs/j1:untriage", "", 200, "If-Match", version(saved, "job.version"))

	// idempotency
	create := `{"company":"Gamma","role":"MT","flow":"tes, wawancara","gates":["a"]}`
	first := e.do("POST", "/watch-items", create, 201, "Idempotency-Key", "k1")
	again := e.do("POST", "/watch-items", create, 201, "Idempotency-Key", "k1")
	if first["id"] == nil || first["id"] != again["id"] {
		t.Errorf("replay made another item: %v, %v", first["id"], again["id"])
	}
	problemType(t, e.do("POST", "/watch-items", `{"company":"Other","role":"MT"}`, 409, "Idempotency-Key", "k1"), "idempotency-conflict")
	// a refused request does not consume its key
	e.do("POST", "/jobs/j3:triage", `{"decision":"reject"}`, 412, "If-Match", "7", "Idempotency-Key", "k2")
	e.do("POST", "/jobs/j3:triage", `{"decision":"reject"}`, 200, "If-Match", "1", "Idempotency-Key", "k2")

	// watch item commands and their inverses
	w := "/watch-items/" + first["id"].(string)
	item := first
	step := func(method, cmd, body string) {
		t.Helper()
		item = e.do(method, w+cmd, body, 200, "If-Match", version(item, "version"))
	}
	step("POST", ":done", "")
	step("POST", ":reopen", "")
	step("POST", ":skip", `{"note":"no"}`)
	step("POST", ":reopen", "")
	step("POST", ":snooze", `{"until":"2999-01-01"}`)
	step("POST", ":unsnooze", "")
	step("DELETE", "", "")
	e.do("GET", w, "", 404)
	step("POST", ":restore", "")
	converted := e.do("POST", w+":convert", "", 200, "If-Match", version(item, "version"))
	undone := e.do("POST", w+":unconvert", "", 200, "If-Match", version(converted, "watch_item.version"))
	e.do("GET", "/applications/"+undone["removed_application_id"].(string), "", 404)
	converted = e.do("POST", w+":convert", "", 200, "If-Match", version(undone, "watch_item.version"))

	// application and step commands
	app := converted["application"].(map[string]any)
	a := "/applications/" + app["id"].(string)
	do := func(method, cmd, body string) {
		t.Helper()
		app = e.do(method, a+cmd, body, 200, "If-Match", version(app, "version"))
	}
	do("POST", ":mark-sent", "")
	do("POST", "/steps:advance", "")
	do("POST", "/steps:set-current", `{"step_id":"`+at(app, "steps.0.id").(string)+`"}`)
	do("POST", ":move", `{"phase":"preparing"}`)
	do("POST", "/steps", `{"label":"MCU","phase":"offer"}`)
	last := at(app, "steps.2.id").(string)
	do("DELETE", "/steps/"+last, "")
	do("POST", "/steps/"+last+":restore", "")
	do("POST", "/steps:reorder", `{"step_ids":["`+at(app, "steps.0.id").(string)+`","`+at(app, "steps.1.id").(string)+`","`+last+`"]}`)
	do("PUT", "/lesson", `{"lesson":"x"}`)
	do("POST", ":archive", "")
	do("POST", ":unarchive", "")

	// notes and documents
	for kind, body := range map[string]string{"notes": `{"body":"hai"}`, "documents": `{"kind":"cv","resume_id":"r"}`} {
		rec := e.do("POST", a+"/"+kind, body, 201)
		p := "/" + kind + "/" + rec["id"].(string)
		e.do("DELETE", "/applications/a1"+p, "", 404, "If-Match", "1") // another application's
		method := map[string]string{"notes": "PATCH", "documents": "PUT"}[kind]
		rec = e.do(method, a+p, body, 200, "If-Match", version(rec, "version"))
		rec = e.do("DELETE", a+p, "", 200, "If-Match", version(rec, "version"))
		if got := e.do("GET", a, "", 200)[kind].([]any); len(got) != 0 {
			t.Errorf("deleted %s still read: %v", kind, got)
		}
		e.do("POST", a+p+":restore", "", 200, "If-Match", version(rec, "version"))
	}

	n := e.do("POST", "/notifications/m1:read", "", 200, "If-Match", "1")
	if got := e.do("GET", "/notifications?unread=true", "", 200)["items"].([]any); len(got) != 0 {
		t.Errorf("unread: %v", got)
	}
	e.do("POST", "/notifications/m1:unread", "", 200, "If-Match", version(n, "version"))

	if err := os.MkdirAll(filepath.Join(e.state, "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.state, "sessions", "20260301-080000.json"),
		[]byte(`{"created_at":"2026-03-01T08:00:00+07:00","kind":"auto","candidates":[{"url":"u9","title":"T"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := e.do("POST", "/sessions:ingest", "", 200); at(got, "sessions.0") != "20260301-080000" {
		t.Errorf("ingested %v", got)
	}

	spec := httptest.NewRecorder()
	e.h.ServeHTTP(spec, httptest.NewRequest("GET", origin+"/api/v1/openapi.json", nil))
	for _, want := range []string{`"/api/v1/jobs/{id}:triage"`, `"/api/v1/applications/{id}/steps:advance"`} {
		if !strings.Contains(spec.Body.String(), want) {
			t.Errorf("openapi lacks %s", want)
		}
	}
}

func TestStream(t *testing.T) {
	e := newEnv(t)
	srv := httptest.NewUnstartedServer(nil)
	srv.Config.WriteTimeout = 100 * time.Millisecond
	_, port, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	srv.Config.Handler = New(Config{DB: e.db, Service: e.svc, UI: fstest.MapFS{}, Port: port, Done: done, Heartbeat: 50 * time.Millisecond})
	srv.Start()
	t.Cleanup(srv.Close) // after the response bodies are closed

	open := func(last string) *bufio.Scanner {
		t.Helper()
		req, err := http.NewRequest("GET", srv.URL+"/api/v1/events/stream", nil)
		if err != nil {
			t.Fatal(err)
		}
		if last != "" {
			req.Header.Set("Last-Event-ID", last)
		}
		res, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { res.Body.Close() })
		if res.Header.Get("Content-Type") != "text/event-stream" {
			t.Fatal(res.Status)
		}
		return bufio.NewScanner(res.Body)
	}
	// next returns the next line starting with prefix.
	next := func(s *bufio.Scanner, prefix string) string {
		t.Helper()
		for s.Scan() {
			if strings.HasPrefix(s.Text(), prefix) {
				return s.Text()
			}
		}
		t.Fatalf("stream ended waiting for %q: %v", prefix, s.Err())
		return ""
	}

	replay := open("e1") // seed has e1, e2
	if got := next(replay, "data:"); !strings.Contains(got, `"id":"e2"`) {
		t.Errorf("replay: %s", got)
	}
	live := open("")
	if got := next(live, "id:"); got != "id: e2" {
		t.Errorf("hello: %s", got)
	}
	next(open("gone"), "event: reset")

	time.Sleep(300 * time.Millisecond) // past WriteTimeout
	next(live, ": ping")
	// written outside the service, with an id that sorts before the others
	if _, err := e.db.Exec(`INSERT INTO events (id, actor, type) VALUES ('0', 'cron', 'session.ingested')`); err != nil {
		t.Fatal(err)
	}
	if got := next(live, "data:"); !strings.Contains(got, `"type":"session.ingested"`) {
		t.Errorf("outside event: %s", got)
	}
	// a burst larger than the bus buffer and one batch arrives complete
	for range streamBatch + 5 {
		if _, err := e.svc.AddNote(t.Context(), "evan", "a1", "n"); err != nil {
			t.Fatal(err)
		}
	}
	for range streamBatch + 5 {
		if got := next(live, "data:"); !strings.Contains(got, "note.added") {
			t.Fatalf("burst: %s", got)
		}
	}
	close(done)
	for live.Scan() {
	}
	if err := live.Err(); err != nil {
		t.Errorf("stream after shutdown: %v", err)
	}
}
