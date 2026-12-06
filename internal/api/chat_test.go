package api

// End to end: API, service, worker and the real Hermes client against a fake server.
// Nothing leaves the test process.

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"loker/internal/hermes"
	"loker/internal/worker"
)

const hermesKey = "sk-fake-hermes-key-0123456789"

type fakeHermes struct {
	mu       sync.Mutex
	sessions []string
	release  chan struct{} // each good run waits for one value after its first delta
}

func (f *fakeHermes) calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.sessions...)
}

func (f *fakeHermes) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Messages []hermes.Message `json:"messages"`
	}
	err := json.NewDecoder(r.Body).Decode(&req)
	f.mu.Lock()
	f.sessions = append(f.sessions, r.Header.Get("X-Hermes-Session-Id"))
	f.mu.Unlock()
	if err != nil || r.Header.Get("Authorization") != "Bearer "+hermesKey || strings.HasSuffix(req.Messages[0].Content, "boom") {
		// a careless server echoing the key
		http.Error(w, "broken, got "+r.Header.Get("Authorization"), http.StatusInternalServerError)
		return
	}
	out := func(s string) {
		_, _ = io.WriteString(w, s+"\n\n")
		w.(http.Flusher).Flush()
	}
	out("event: hermes.tool.progress\ndata: " + `{"tool":"web","toolCallId":"1","status":"completed"}`)
	out(`data: {"choices":[{"delta":{"content":"Halo "}}]}`)
	select {
	case <-f.release:
	case <-r.Context().Done():
		return
	}
	out(`data: {"choices":[{"delta":{"content":"Evan"},"finish_reason":"stop"}],"usage":{"prompt_tokens":7,"completion_tokens":3,"total_tokens":10}}`)
	out("data: [DONE]")
}

func TestChat(t *testing.T) {
	e := newEnv(t)
	fake := &fakeHermes{release: make(chan struct{}, 10)}
	upstream := httptest.NewServer(fake)
	t.Cleanup(upstream.Close)
	wrk := worker.New(e.svc, e.db, worker.Config{Hermes: hermes.New(hermes.Config{BaseURL: upstream.URL, Key: hermesKey}), DailyTokenLimit: 20})
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() { defer close(stopped); _ = wrk.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-stopped })

	srv := httptest.NewUnstartedServer(nil)
	_, port, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	srv.Config.Handler = New(Config{DB: e.db, Service: e.svc, UI: fstest.MapFS{}, Port: port, Chat: true})
	srv.Start()
	t.Cleanup(srv.Close)

	var seen strings.Builder // every API response, checked for the key at the end
	do := func(method, path, body string, status int, headers ...string) map[string]any {
		t.Helper()
		req, err := http.NewRequest(method, srv.URL+"/api/v1"+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Origin", "http://127.0.0.1:"+port)
		for i := 0; i < len(headers); i += 2 {
			req.Header.Set(headers[i], headers[i+1])
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != status {
			t.Fatalf("%s %s = %d, want %d: %s %v", method, path, res.StatusCode, status, b, err)
		}
		seen.Write(b)
		var out map[string]any
		_ = json.Unmarshal(b, &out)
		return out
	}

	res, err := (&http.Client{Timeout: 30 * time.Second}).Get(srv.URL + "/api/v1/events/stream")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { res.Body.Close() })
	lines := bufio.NewScanner(res.Body)
	// until reads SSE frames up to the first event of that type and returns all their types.
	until := func(kind string) (types []string) {
		t.Helper()
		var id string
		for lines.Scan() {
			line := lines.Text()
			seen.WriteString(line)
			if v, ok := strings.CutPrefix(line, "id: "); ok {
				id = v
			}
			if line == "" {
				id = ""
			}
			data, ok := strings.CutPrefix(line, "data: ")
			if !ok {
				continue
			}
			var ev Event
			if err := json.Unmarshal([]byte(data), &ev); err != nil {
				t.Fatal(err)
			}
			busOnly := ev.Type == "message.delta" || ev.Type == "message.tool"
			if busOnly != (id == "") || ev.ID != id {
				t.Errorf("%s: id line %q, id %q", ev.Type, id, ev.ID)
			}
			types = append(types, ev.Type)
			if ev.Type == kind {
				return types
			}
		}
		t.Fatalf("stream ended waiting for %s: %v", kind, lines.Err())
		return nil
	}

	if got := do("GET", "/capabilities", "", 200); got["chat_enabled"] != true {
		t.Errorf("capabilities %v", got)
	}
	th := do("POST", "/threads", `{"ref":"umum"}`, 200)
	msgs := "/threads/" + th["id"].(string) + "/messages"
	if got := do("GET", "/threads?ref=umum", "", 200); at(got, "items.0.id") != th["id"] {
		t.Errorf("threads %v", got)
	}

	// send, double click, stream
	first := do("POST", msgs, `{"content":"hai"}`, 202, "Idempotency-Key", "s1")
	again := do("POST", msgs, `{"content":"hai"}`, 202, "Idempotency-Key", "s1")
	unkeyed := do("POST", msgs, `{"content":"hai"}`, 202)
	if id := at(first, "reply.id"); id == nil || at(again, "reply.id") != id || at(unkeyed, "reply.id") != id || unkeyed["created"] != false {
		t.Errorf("double click: %v, %v, %v", first, again, unkeyed)
	}
	if got := strings.Join(until("message.delta"), " "); !strings.HasSuffix(got, "message.running message.tool message.delta") {
		t.Errorf("order: %s", got)
	}
	fake.release <- struct{}{}
	if got := strings.Join(until("message.ok"), " "); got != "message.delta message.ok" {
		t.Errorf("order: %s", got)
	}
	got := do("GET", msgs, "", 200)
	if at(got, "items.1.content") != "Halo Evan" || at(got, "items.1.total_tokens") != 10.0 || at(got, "items.1.tool_steps.0.tool") != "web" {
		t.Errorf("messages %v", got)
	}

	// second turn, same session
	fake.release <- struct{}{}
	do("POST", msgs, `{"content":"lagi"}`, 202)
	until("message.ok")
	if s := fake.calls(); len(s) != 2 || s[0] == "" || s[0] != s[1] {
		t.Errorf("sessions %q", s)
	}
	if got := do("GET", "/stats", "", 200); at(got, "tokens.0.total_tokens") != 20.0 {
		t.Errorf("tokens %v", got["tokens"])
	}
	problemType(t, do("POST", msgs, `{"content":"tiga"}`, 429), "daily-limit")
	problemType(t, do("POST", "/actions", `{"kind":"write_cv","ref":"job:j1"}`, 429), "daily-limit")
	e.svc.DailyTokenLimit = 0 // no run is active

	// failure, then retry
	bad := do("POST", msgs, `{"content":"boom"}`, 202)
	until("message.failed")
	got = do("GET", msgs, "", 200)
	if at(got, "items.5.status") != "failed" || !strings.Contains(fmt.Sprint(at(got, "items.5.error")), "[redacted]") {
		t.Errorf("failed reply %v", at(got, "items.5"))
	}
	retry := do("POST", "/messages/"+at(bad, "reply.id").(string)+":retry", "", 202)
	until("message.failed")
	problemType(t, do("POST", "/messages/"+at(retry, "reply.id").(string)+":cancel", "", 409), "invalid-transition")

	// cancel a running reply
	slow := do("POST", msgs, `{"content":"pelan"}`, 202)
	until("message.delta")
	if got := do("POST", "/messages/"+at(slow, "reply.id").(string)+":cancel", "", 200); got["status"] != "cancelled" {
		t.Errorf("cancel %v", got)
	}
	until("message.cancelled")

	// actions
	problemType(t, do("POST", "/actions", `{"kind":"apply"}`, 403), "forbidden-action")
	fake.release <- struct{}{}
	req := do("POST", "/actions", `{"kind":"write_cv","ref":"job:j1"}`, 200)
	until("action.proposed")
	got = do("GET", "/actions?status=proposed", "", 200)
	a := "/actions/" + at(req, "action.id").(string)
	if at(got, "items.0.id") != at(req, "action.id") || at(got, "items.0.payload.proposal") != "Halo Evan" {
		t.Fatalf("proposed %v", got)
	}
	v := version(got, "items.0.version")
	problemType(t, do("POST", a+":approve", "", 428), "precondition-required")
	problemType(t, do("POST", a+":approve", "", 412, "If-Match", "1"), "version-conflict")
	if got := do("POST", a+":approve", "", 200, "If-Match", v); got["status"] != "queued" || got["decided_by"] != "evan" {
		t.Errorf("approve %v", got)
	}
	problemType(t, do("POST", a+":reject", "", 409, "If-Match", v), "already-decided")
	other := do("POST", "/actions", `{"kind":"fetch_jd","ref":"job:j1","details":{"x":1}}`, 200)
	if got := do("POST", "/actions/"+at(other, "action.id").(string)+":reject", "", 200, "If-Match", version(other, "action.version")); got["status"] != "rejected" {
		t.Errorf("reject %v", got)
	}

	do("GET", "/events?limit=200", "", 200)
	do("GET", "/openapi.json", "", 200)
	if strings.Contains(seen.String(), hermesKey) {
		t.Error("the Hermes key appears in an API response")
	}
}

func TestChatDisabled(t *testing.T) {
	e := newEnv(t)
	if got := e.do("GET", "/capabilities", "", 200); got["chat_enabled"] != false {
		t.Errorf("capabilities %v", got)
	}
	th := e.do("POST", "/threads", `{"ref":"umum"}`, 200)
	msgs := "/threads/" + th["id"].(string) + "/messages"
	e.do("GET", msgs, "", 200)
	problemType(t, e.do("POST", msgs, `{"content":"hai"}`, 503), "chat-disabled")
	problemType(t, e.do("POST", "/messages/x:retry", "", 503), "chat-disabled")
	problemType(t, e.do("POST", "/actions", `{"kind":"write_cv","ref":"job:j1"}`, 503), "chat-disabled")
	e.do("POST", "/actions", `{"kind":"fetch_jd","ref":"job:j1"}`, 200)
}
