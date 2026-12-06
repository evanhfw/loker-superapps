package hermes

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const key = "test-secret-key"

func serve(t *testing.T, h http.HandlerFunc) *Client {
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return New(Config{BaseURL: s.URL + "/", Key: key})
}

func fixed(code int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(code)
		io.WriteString(w, body)
	}
}

func TestStreamOK(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if r.Method != "POST" || r.URL.Path != "/p/loker/v1/chat/completions" ||
			r.Header.Get("Authorization") != "Bearer "+key ||
			r.Header.Get("X-Hermes-Session-Id") != "s1" || r.Header.Get("Idempotency-Key") != "i1" ||
			!strings.Contains(string(b), `"stream":true`) || !strings.Contains(string(b), `"content":"hi"`) {
			t.Errorf("bad request: %s %s %v %s", r.Method, r.URL.Path, r.Header, b)
		}
		io.WriteString(w, `: keepalive

data: {"choices":[{"delta":{"role":"assistant"},"finish_reason":null}]}

data: {"choices":[{"delta":{"reasoning_content":"secret thought"}}]}

event: hermes.tool.progress
: keepalive
data: {"tool":"browser","toolCallId":"t1","status":"running"}

data: {"choices":[{"delta":{"content":"Hal"}}]}

data: {"choices":[{"delta":{"content":"o"}}]}

data: {"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}

data: [DONE]

`)
	})
	var deltas []string
	var tools []ToolStep
	res := c.Chat(context.Background(),
		Request{SessionID: "s1", IdempotencyKey: "i1", Messages: []Message{{"user", "hi"}}},
		Callbacks{Delta: func(s string) { deltas = append(deltas, s) }, Tool: func(s ToolStep) { tools = append(tools, s) }})
	if res.Status != StatusOK || res.Err != nil || res.Content != "Halo" || res.Usage != (Usage{3, 2, 5}) {
		t.Fatalf("result: %+v", res)
	}
	if strings.Join(deltas, "|") != "Hal|o" || len(tools) != 1 || tools[0] != (ToolStep{"browser", "t1", "running"}) {
		t.Fatalf("callbacks: %v %v", deltas, tools)
	}
}

func TestOutcomes(t *testing.T) {
	delta := `data: {"choices":[{"delta":{"content":"x"}}]}` + "\n\n"
	finish := func(reason, extra string) string {
		return `data: {"choices":[{"delta":{},"finish_reason":"` + reason + `"}]` + extra + "}\n\n"
	}
	done := "data: [DONE]\n\n"
	for name, tc := range map[string]struct {
		code   int
		body   string
		status Status
		errHas string
	}{
		"length":           {200, delta + finish("length", "") + done, StatusPartial, ""},
		"error":            {200, finish("error", `,"error":{"message":"admission_conflict"}`) + done, StatusFailed, "admission_conflict"},
		"error no message": {200, finish("error", ""), StatusFailed, "finish_reason error"},
		"no finish":        {200, delta + done, StatusFailed, "finish_reason"},
		"truncated":        {200, delta, StatusFailed, "no [DONE]"},
		"stop, no done":    {200, delta + finish("stop", ""), StatusFailed, "no [DONE]"},
		"bad json":         {200, "data: {\n\n", StatusFailed, "bad chunk"},
		"401":              {401, "bad key " + key, StatusFailed, "HTTP 401: bad key [redacted]"},
		"409":              {409, "admission_conflict", StatusFailed, "HTTP 409"},
		"429":              {429, "busy", StatusFailed, "HTTP 429"},
		"echoed key":       {200, finish("error", `,"error":{"message":"`+key+`"}`) + done, StatusFailed, "[redacted]"},
	} {
		res := serve(t, fixed(tc.code, tc.body)).Chat(context.Background(), Request{}, Callbacks{})
		msg := fmt.Sprint(res.Err)
		if res.Status != tc.status || (tc.errHas == "") != (res.Err == nil) ||
			!strings.Contains(msg, tc.errHas) && tc.errHas != "" || strings.Contains(msg, key) {
			t.Errorf("%s: status %q err %v", name, res.Status, res.Err)
		}
	}
}

func TestContext(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		io.WriteString(w, `data: {"choices":[{"delta":{"content":"x"}}]}`+"\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	res := c.Chat(ctx, Request{}, Callbacks{Delta: func(string) { cancel() }})
	if res.Status != StatusCancelled || res.Content != "x" {
		t.Errorf("cancel: %+v", res)
	}
	ctx, stop := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer stop()
	if res = c.Chat(ctx, Request{}, Callbacks{}); res.Status != StatusFailed {
		t.Errorf("deadline: %+v", res)
	}
}

func TestRedirectNotFollowed(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/elsewhere" {
			t.Error("redirect followed")
		}
		http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
	})
	if res := c.Chat(context.Background(), Request{}, Callbacks{}); res.Status != StatusFailed {
		t.Errorf("%+v", res)
	}
}

func TestKeyNotPrintable(t *testing.T) {
	cfg := Config{BaseURL: "http://127.0.0.1:1", Key: key}
	j, _ := json.Marshal(cfg)
	c := New(cfg)
	out := fmt.Sprintf("%v %+v %#v %s %v %+v %#v %s", cfg, &cfg, cfg, cfg, c, *c, c, j)
	if strings.Contains(out, key) {
		t.Error(out)
	}
	cfg.Key += "\n" // invalid header value: net/http refuses before dialing
	res := New(cfg).Chat(context.Background(), Request{}, Callbacks{})
	if res.Err == nil || strings.Contains(res.Err.Error(), key) {
		t.Error(res.Err)
	}
}
