package worker

// Fakes only: no Hermes, no Telegram, files only under t.TempDir().

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"loker/internal/hermes"
	"loker/internal/service"
	"loker/internal/store"
)

var ctx = context.Background()

type fake struct {
	mu   sync.Mutex
	reqs []hermes.Request
	run  func(context.Context, hermes.Callbacks) hermes.Result
}

func (f *fake) Chat(c context.Context, r hermes.Request, cb hermes.Callbacks) hermes.Result {
	f.mu.Lock()
	f.reqs = append(f.reqs, r)
	f.mu.Unlock()
	return f.run(c, cb)
}

func (f *fake) calls() []hermes.Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.reqs)
}

func answer(text string) func(context.Context, hermes.Callbacks) hermes.Result {
	return func(_ context.Context, cb hermes.Callbacks) hermes.Result {
		cb.Tool(hermes.ToolStep{Tool: "web", ToolCallID: "1", Status: "running"})
		cb.Tool(hermes.ToolStep{Tool: "web", ToolCallID: "1", Status: "completed"})
		cb.Delta(text)
		return hermes.Result{Status: hermes.StatusOK, Content: text, Usage: hermes.Usage{PromptTokens: 7, CompletionTokens: 3, TotalTokens: 10}}
	}
}

// hang blocks until the call is cancelled or times out, like the real client.
func hang(c context.Context, cb hermes.Callbacks) hermes.Result {
	cb.Delta("half")
	<-c.Done()
	if errors.Is(c.Err(), context.Canceled) {
		return hermes.Result{Status: hermes.StatusCancelled, Content: "half", Err: c.Err()}
	}
	return hermes.Result{Status: hermes.StatusFailed, Content: "half", Err: c.Err()}
}

type outbox struct {
	mu   sync.Mutex
	sent []string
}

func (o *outbox) Send(_ context.Context, s string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.sent = append(o.sent, s)
	return nil
}

func (o *outbox) all() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return strings.Join(o.sent, "|")
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func setup(t *testing.T) (*service.Service, *sql.DB, string) {
	db := must(store.Open(filepath.Join(t.TempDir(), "t.db")))
	t.Cleanup(func() { db.Close() })
	must(db.Exec(`INSERT INTO jobs (id, url, title, company, verdict, verdict_reason) VALUES ('j1', 'https://x/1', 'AI {url}', 'Acme', 'picked', 'cocok sekali')`))
	return service.New(db), db, "job:j1"
}

func start(t *testing.T, w *Worker) (stop func()) {
	c, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); _ = w.Run(c) }()
	stop = func() { cancel(); <-done }
	t.Cleanup(stop)
	return stop
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal("timed out: " + what)
}

func last(s *service.Service, thread string) store.Message {
	m := must(s.Messages(ctx, thread))
	return m[len(m)-1]
}

func waitStatus(t *testing.T, s *service.Service, thread, status string) store.Message {
	t.Helper()
	eventually(t, status, func() bool { return last(s, thread).Status == status })
	return last(s, thread)
}

func TestChat(t *testing.T) {
	s, db, ref := setup(t)
	f := &fake{run: answer("halo")}
	w := New(s, db, Config{Hermes: f, DailyTokenLimit: 20})
	events, unsubscribe := s.Bus().Subscribe(100)
	defer unsubscribe()
	th := must(s.OpenThread(ctx, "evan", ref))
	first := must(s.Send(ctx, "evan", th.ID, "hai"))
	again := must(s.Send(ctx, "evan", th.ID, "hai"))
	if !first.Created || again.Created || again.Reply.ID != first.Reply.ID {
		t.Fatal("double click must give one turn")
	}
	if _, err := s.Send(ctx, "evan", th.ID, "lain"); !errors.Is(err, service.ErrInvalidTransition) {
		t.Fatal(err)
	}
	start(t, w)
	m := waitStatus(t, s, th.ID, "ok")
	if m.Content != "halo" || m.TotalTokens.Int64 != 10 || m.CostUsd.Valid ||
		!strings.Contains(m.ToolSteps.String, "completed") || strings.Contains(m.ToolSteps.String, "running") {
		t.Fatalf("%+v", m)
	}
	var kinds []string
	for len(events) > 0 {
		kinds = append(kinds, (<-events).Type)
	}
	if got := strings.Join(kinds, " "); !strings.Contains(got, "message.tool message.tool message.delta message.ok") {
		t.Fatal(got)
	}
	must(s.Send(ctx, "evan", th.ID, "lagi"))
	waitStatus(t, s, th.ID, "ok")
	r := f.calls()
	if len(r) != 2 || r[0].SessionID == "" || r[0].SessionID != r[1].SessionID || r[1].Messages[0].Content != "lagi" {
		t.Fatalf("%+v", r)
	}
	for _, want := range []string{"cocok sekali", "Easy Apply", "https://x/1", "hai"} {
		if !strings.Contains(r[0].Messages[0].Content, want) {
			t.Error("preamble lacks " + want)
		}
	}
	if _, err := s.Send(ctx, "evan", th.ID, "tiga"); !errors.Is(err, service.ErrDailyLimit) {
		t.Fatal(err)
	}
}

func TestCancelRetryTimeout(t *testing.T) {
	s, db, ref := setup(t)
	f := &fake{run: hang}
	w := New(s, db, Config{Hermes: f})
	w.timeout = time.Second
	start(t, w)
	th := must(s.OpenThread(ctx, "evan", ref))
	turn := must(s.Send(ctx, "evan", th.ID, "hai"))
	eventually(t, "delta", func() bool { return last(s, th.ID).Content == "half" })
	must(s.Cancel(ctx, "evan", turn.Reply.ID))
	eventually(t, "call aborted", func() bool { w.mu.Lock(); defer w.mu.Unlock(); return len(w.cancels) == 0 })
	if m := last(s, th.ID); m.Status != "cancelled" {
		t.Fatal(m.Status)
	}
	retried := must(s.Retry(ctx, "evan", turn.Reply.ID))
	if m := waitStatus(t, s, th.ID, "failed"); m.ID != retried.Reply.ID || !m.Error.Valid {
		t.Fatalf("%+v", m)
	}
	r := f.calls()
	if r[0].IdempotencyKey == r[1].IdempotencyKey || r[0].Messages[0] != r[1].Messages[0] {
		t.Fatal("retry: new key, same request")
	}
}

func TestRestart(t *testing.T) {
	s, db, ref := setup(t)
	f := &fake{run: hang}
	th := must(s.OpenThread(ctx, "evan", ref))
	must(s.Send(ctx, "evan", th.ID, "hai"))
	for i := 1; i <= 2; i++ {
		stop := start(t, New(s, db, Config{Hermes: f}))
		eventually(t, "call", func() bool { return len(f.calls()) == i })
		stop()
		if m := last(s, th.ID); m.Status != "running" {
			t.Fatal(m.Status)
		}
	}
	start(t, New(s, db, Config{Hermes: f}))
	waitStatus(t, s, th.ID, "failed")
	if r := f.calls(); len(r) != 2 || r[0].IdempotencyKey != r[1].IdempotencyKey {
		t.Fatalf("%+v", r)
	}
}

func TestActions(t *testing.T) {
	s, db, ref := setup(t)
	f, tg := &fake{run: answer("usulan")}, &outbox{}
	start(t, New(s, db, Config{Hermes: f, Telegram: tg}))
	if _, err := s.RequestAction(ctx, "evan", service.ActionRequest{Kind: "apply", Ref: ref}); !errors.Is(err, service.ErrForbiddenAction) {
		t.Fatal(err)
	}
	req := service.ActionRequest{Kind: service.KindWriteCV, Ref: ref}
	a := must(s.RequestAction(ctx, "evan", req))
	if b := must(s.RequestAction(ctx, "evan", req)); !a.Created || b.Created || b.Action.ID != a.Action.ID {
		t.Fatal("dedupe")
	}
	eventually(t, "telegram", func() bool { return tg.all() != "" })
	if !strings.Contains(tg.all(), "Tune CV - dari dashboard loker") || !strings.Contains(tg.all(), "usulan") {
		t.Fatal(tg.all())
	}
	prompt := f.calls()[0].Messages[0].Content
	if !strings.Contains(prompt, "Judul: AI {url}\n") || !strings.Contains(prompt, "Baca ~/resume/resume.md") {
		t.Fatal(prompt)
	}
	th := must(s.Threads(ctx))[0]
	if th.Ref != ref || last(s, th.ID).Content != "usulan" {
		t.Fatal("proposal not in the job thread")
	}
	now := must(s.Actions(ctx, service.ActionProposed))[0]
	if _, err := s.Approve(ctx, "evan", now.ID, now.Version-1); !errors.Is(err, service.ErrVersionConflict) {
		t.Fatal(err)
	}
	must(s.Approve(ctx, "evan", now.ID, now.Version))
	if _, err := s.Reject(ctx, "hermes", now.ID, now.Version); !errors.Is(err, service.ErrAlreadyDecided) {
		t.Fatal(err)
	}
}

func TestTelegram(t *testing.T) {
	t.Setenv("LOKER_TELEGRAM", "")
	if senderFromEnv() != nil {
		t.Fatal("sending must be off by default")
	}
	if p := split("aaaa\nbbbb\ncc", 9); strings.Join(p, "|") != "aaaa\nbbbb|cc" {
		t.Fatalf("%q", p)
	}
	// A stand-in script, never the real hermes: it fails the first target.
	dir := t.TempDir()
	bin, log := filepath.Join(dir, "fake"), filepath.Join(dir, "log")
	script := "#!/bin/sh\necho $3 >>" + log + "\n[ $3 = good ] && echo '{\"success\":true}'\n"
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := (hermesSend{bin, []string{"bad", "good"}}).Send(ctx, "x"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(log); string(b) != "bad\ngood\n" {
		t.Fatalf("%q", b)
	}
}

func TestExecution(t *testing.T) {
	s, db, ref := setup(t)
	f, tg := &fake{run: answer("usulan")}, &outbox{}
	stop := start(t, New(s, db, Config{Hermes: f, Telegram: tg}))
	find := func(id string) store.Action {
		all := must(s.Actions(ctx, ""))
		return all[slices.IndexFunc(all, func(a store.Action) bool { return a.ID == id })]
	}
	sends := 0
	propose := func(kind string) store.Action {
		t.Helper()
		id := must(s.RequestAction(ctx, "evan", service.ActionRequest{Kind: kind, Ref: ref})).Action.ID
		if kind != service.KindFetchJD {
			sends++
		}
		eventually(t, "proposed", func() bool {
			return find(id).Status == service.ActionProposed && len(strings.Split(tg.all(), "|")) >= sends
		})
		return find(id)
	}

	// Hermes executes its own approvals; other kinds have nothing to execute.
	for _, c := range []struct{ kind, actor string }{{service.KindWriteCV, "hermes"}, {service.KindFetchJD, "evan"}} {
		a := propose(c.kind)
		if got := must(s.Approve(ctx, c.actor, a.ID, a.Version)); got.Status != service.ActionApproved {
			t.Fatal(c, got.Status)
		}
	}
	var queued int
	if err := db.QueryRow(`SELECT COUNT(*) FROM tasks WHERE json_extract(payload, '$.execute')`).Scan(&queued); err != nil || queued != 0 {
		t.Fatal(queued, err)
	}

	a := propose(service.KindWriteCoverLetter)
	th := must(s.Threads(ctx))[0]
	stop()
	sent, n := tg.all(), len(f.calls())
	got := must(s.Approve(ctx, "evan", a.ID, a.Version))
	if got.Status != service.ActionQueued {
		t.Fatal(got.Status)
	}
	if _, err := s.Approve(ctx, "hermes", a.ID, got.Version); !errors.Is(err, service.ErrAlreadyDecided) {
		t.Fatal(err)
	}

	// Interrupted by a restart: error, never run again on its own.
	f.run = hang
	stop = start(t, New(s, db, Config{Hermes: f, Telegram: tg}))
	eventually(t, "execution", func() bool { return len(f.calls()) == n+1 })
	stop()
	r := f.calls()[n]
	for _, want := range []string{"coverletter-<company>-<role>.md", "<<<\nusulan\n>>>", "production-resume"} {
		if !strings.Contains(r.Messages[0].Content, want) {
			t.Error("instruction lacks " + want)
		}
	}
	if r.SessionID == "" || r.SessionID != must(s.Threads(ctx))[0].HermesSessionID.String || th.Ref != ref {
		t.Fatal("not the item's session")
	}
	stop = start(t, New(s, db, Config{Hermes: f, Telegram: tg}))
	eventually(t, "error", func() bool { return find(a.ID).Status == service.ActionError })
	stop()
	if len(f.calls()) != n+1 {
		t.Fatal("execution ran twice")
	}

	failed := last(s, th.ID)
	if _, err := s.Retry(ctx, "hermes", failed.ID); !errors.Is(err, service.ErrForbiddenAction) {
		t.Fatal(err)
	}
	must(s.Retry(ctx, "evan", failed.ID))
	f.run = answer("file jadi")
	start(t, New(s, db, Config{Hermes: f, Telegram: tg}))
	eventually(t, "completed", func() bool { return find(a.ID).Status == service.ActionCompleted })
	if last(s, th.ID).Content != "file jadi" || tg.all() != sent {
		t.Fatal("result goes to the thread only", tg.all())
	}
}
