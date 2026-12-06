package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"loker/internal/api"
	"loker/internal/service"
	"loker/internal/store"
	"loker/web"
)

func TestRoutes(t *testing.T) {
	index, err := os.ReadFile("../../web/index.html")
	if err != nil {
		t.Fatal(err)
	}
	// The UI shows API data only; links to personal documents must never be embedded again.
	for _, banned := range []string{"resume.example.com/edit", "~/resume/resume-"} {
		if bytes.Contains(index, []byte(banned)) {
			t.Errorf("web/index.html embeds %q", banned)
		}
	}
	h := api.New(api.Config{UI: web.FS, Port: "9140"})
	for path, want := range map[string]string{"/healthz": "ok\n", "/": string(index)} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9140"+path, nil))
		if rec.Code != http.StatusOK || rec.Body.String() != want {
			t.Errorf("GET %s: status %d, %d bytes, want 200, %d bytes", path, rec.Code, rec.Body.Len(), len(want))
		}
	}
}

// The whole server on a temporary folder: the mirror is off unless asked for, and an
// open event stream does not hold up shutdown.
func TestServe(t *testing.T) {
	for _, mirrored := range []string{"", "on"} {
		state := t.TempDir()
		if err := os.Mkdir(filepath.Join(state, "sessions"), 0o700); err != nil {
			t.Fatal(err)
		}
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := ln.Addr().String()
		ln.Close()
		t.Setenv("LOKER_ADDR", addr)
		t.Setenv("LOKER_DB", filepath.Join(t.TempDir(), "loker.db"))
		t.Setenv("LOKER_STATE_DIR", state)
		t.Setenv("LOKER_MIRROR", mirrored)
		// Chat in the second round, against an address nothing listens on.
		key := map[string]string{"on": "test-key"}[mirrored]
		t.Setenv("LOKER_HERMES_KEY", key)
		t.Setenv("LOKER_HERMES_URL", "http://127.0.0.1:1")
		t.Setenv("LOKER_TELEGRAM", "")
		t.Setenv("LOKER_DAILY_TOKEN_LIMIT", "")
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- runServe(ctx, nil) }()

		var res *http.Response
		for range 100 {
			if res, err = http.Get("http://" + addr + "/api/v1/events/stream"); err == nil {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if err != nil || res.StatusCode != http.StatusOK {
			t.Fatal(res, err)
		}
		defer res.Body.Close()
		caps, err := http.Get("http://" + addr + "/api/v1/capabilities")
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(caps.Body)
		caps.Body.Close()
		if want := fmt.Sprintf(`"chat_enabled":%t`, key != ""); err != nil || !strings.Contains(string(got), want) {
			t.Errorf("capabilities %s, want %s: %v", got, want, err)
		}
		start := time.Now()
		cancel()
		if err := <-done; err != nil || time.Since(start) > 5*time.Second {
			t.Fatalf("shutdown: %v after %v", err, time.Since(start))
		}
		for _, name := range []string{"applications.json", "watchlist.json"} {
			_, err := os.Stat(filepath.Join(state, name))
			if (err == nil) != (mirrored == "on") {
				t.Errorf("LOKER_MIRROR=%q, %s: %v", mirrored, name, err)
			}
		}
	}
}

// Without a worker (no Hermes key) the mirror still follows action decisions.
func TestMirrorPendingWithoutWorker(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "loker.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, decision := range []string{service.ActionApproved, service.ActionRejected} {
		dir, svc := t.TempDir(), service.New(db)
		stop := startMirror(db, svc, dir)
		out, err := svc.RequestAction(t.Context(), "evan", service.ActionRequest{Kind: service.KindSetStatus})
		if err != nil {
			t.Fatal(err)
		}
		has := func(status string) bool {
			b, _ := os.ReadFile(filepath.Join(dir, "pending_action.json"))
			return bytes.Contains(b, []byte(`"status": "`+status+`"`))
		}
		for range 200 {
			if has(service.ActionProposed) {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if !has(service.ActionProposed) {
			t.Fatal("proposal not mirrored")
		}
		decide := svc.Approve
		if decision == service.ActionRejected {
			decide = svc.Reject
		}
		if _, err := decide(t.Context(), "evan", out.Action.ID, out.Action.Version); err != nil {
			t.Fatal(err)
		}
		stop() // flushes
		if !has(decision) {
			t.Fatal("decision not mirrored:", decision)
		}
	}
}
