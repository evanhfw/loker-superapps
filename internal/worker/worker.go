// Package worker runs the tasks table against Hermes (plan stage 4 task 2, stage 5 tasks 2 and 3).
package worker

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"loker/internal/hermes"
	"loker/internal/service"
	"loker/internal/store"
)

const (
	concurrency = 2 // the API server allows 10
	runTimeout  = 600 * time.Second
	poll        = 5 * time.Second // catches what no commit hook announced
)

// Chatter is the part of *hermes.Client the worker needs.
type Chatter interface {
	Chat(context.Context, hermes.Request, hermes.Callbacks) hermes.Result
}

// Config of a Worker.
type Config struct {
	Hermes          Chatter // required
	Telegram        Sender  // nil: nothing is sent
	DailyTokenLimit int64   // 0: no limit
}

// ConfigFromEnv reads LOKER_HERMES_URL (default http://127.0.0.1:8642), LOKER_HERMES_KEY
// (required), LOKER_TELEGRAM (only "on" enables sending) and LOKER_DAILY_TOKEN_LIMIT.
func ConfigFromEnv() (Config, error) {
	url := os.Getenv("LOKER_HERMES_URL")
	if url == "" {
		url = "http://127.0.0.1:8642"
	}
	key := os.Getenv("LOKER_HERMES_KEY")
	if key == "" {
		return Config{}, errors.New("LOKER_HERMES_KEY is not set")
	}
	c := Config{Hermes: hermes.New(hermes.Config{BaseURL: url, Key: key}), Telegram: senderFromEnv()}
	if v := os.Getenv("LOKER_DAILY_TOKEN_LIMIT"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			return Config{}, fmt.Errorf("LOKER_DAILY_TOKEN_LIMIT: %q is not a token count", v)
		}
		c.DailyTokenLimit = n
	}
	return c, nil
}

// Worker runs queued tasks. Use one per database.
type Worker struct {
	svc     *service.Service
	db      *sql.DB
	cfg     Config
	timeout time.Duration
	wake    chan struct{}

	mu      sync.Mutex
	cancels map[string]context.CancelFunc // by message id
}

// New returns a Worker on the service and its database. Call it before serving
// requests: it sets the service's token limit and turns on execution. Nothing runs until Run.
func New(svc *service.Service, db *sql.DB, cfg Config) *Worker {
	w := &Worker{svc: svc, db: db, cfg: cfg, timeout: runTimeout,
		wake: make(chan struct{}, 1), cancels: map[string]context.CancelFunc{}}
	svc.DailyTokenLimit, svc.Execute = cfg.DailyTokenLimit, true
	svc.OnCommit(w.committed)
	return w
}

func notify(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

// committed is the commit hook: it must not block or call a command.
func (w *Worker) committed(c service.Change) {
	for _, e := range c.Events {
		if !strings.HasPrefix(e.Type, "message.") {
			continue
		}
		if e.Type == "message.cancelled" {
			var p struct {
				MessageID string `json:"message_id"`
			}
			if json.Unmarshal(e.Payload, &p) == nil {
				w.mu.Lock()
				if cancel := w.cancels[p.MessageID]; cancel != nil {
					cancel()
				}
				w.mu.Unlock()
			}
		}
		notify(w.wake)
	}
}

// Run recovers interrupted tasks, then runs the queue until ctx is done. Tasks cut
// off by that stay running and are recovered by the next Run.
func (w *Worker) Run(ctx context.Context) error {
	failed, err := w.svc.RecoverTasks(ctx)
	if err != nil {
		return err
	}
	var wg sync.WaitGroup
	defer wg.Wait()
	for _, a := range failed {
		wg.Go(func() { w.deliver(ctx, a) })
	}
	slots := make(chan struct{}, concurrency)
	tick := time.NewTicker(poll)
	defer tick.Stop()
	for {
		for len(slots) < cap(slots) && ctx.Err() == nil {
			run, err := w.svc.ClaimTask(ctx)
			if err != nil {
				if ctx.Err() == nil {
					slog.Error("claim task", "err", err)
				}
				break
			}
			if run == nil {
				break
			}
			slots <- struct{}{}
			wg.Go(func() {
				defer func() { <-slots; notify(w.wake) }()
				w.execute(ctx, run)
			})
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-w.wake:
		case <-tick.C:
		}
	}
}

func (w *Worker) execute(ctx context.Context, run *service.Run) {
	call, cancel := context.WithTimeout(ctx, w.timeout)
	defer cancel()
	w.mu.Lock()
	w.cancels[run.MessageID] = cancel
	w.mu.Unlock()
	defer func() {
		w.mu.Lock()
		delete(w.cancels, run.MessageID)
		w.mu.Unlock()
	}()

	progress := func(delta string, step *hermes.ToolStep) {
		err := w.svc.Progress(context.WithoutCancel(ctx), run.MessageID, delta, step)
		switch {
		case errors.Is(err, service.ErrNotRunning):
			cancel()
		case err != nil:
			slog.Error("store progress", "message", run.MessageID, "err", err)
		}
	}
	progress("", nil) // catches a cancel that came before the cancel func was registered
	res := hermes.Result{Status: hermes.StatusCancelled}
	if call.Err() == nil {
		res = w.cfg.Hermes.Chat(call, run.Request, hermes.Callbacks{
			Delta: func(s string) { progress(s, nil) },
			Tool:  func(s hermes.ToolStep) { progress("", &s) },
		})
	}
	if ctx.Err() != nil && res.Status != hermes.StatusOK && res.Status != hermes.StatusPartial {
		return // shutting down: leave it for RecoverTasks
	}
	// shortcut: if this write fails the task stays running until the next restart.
	a, err := w.svc.FinishTask(context.WithoutCancel(ctx), run.TaskID, res)
	if err != nil {
		slog.Error("finish task", "task", run.TaskID, "err", err)
		return
	}
	if a != nil {
		w.deliver(ctx, *a)
	}
}

// deliver tells Telegram how an action run ended.
//
// shortcut: sent after the commit, so a restart in between loses the message; the
// proposal stays in the thread. Add an outbox task if Telegram outlives the transition.
func (w *Worker) deliver(ctx context.Context, a store.Action) {
	// A decided action is an execution: its result stays in the thread.
	if w.cfg.Telegram == nil || a.DecidedAt.Valid || (a.Status != service.ActionProposed && a.Status != service.ActionError) {
		return
	}
	var p service.ActionPayload
	if err := json.Unmarshal([]byte(a.Payload.String), &p); err != nil {
		slog.Error("action payload", "action", a.ID, "err", err)
		return
	}
	if err := w.cfg.Telegram.Send(ctx, compose(a, p)); err != nil {
		slog.Error("telegram delivery", "action", a.ID, "err", err)
		if err := w.svc.DeliveryFailed(context.WithoutCancel(ctx), a.ID, err); err != nil {
			slog.Error("record delivery failure", "action", a.ID, "err", err)
		}
	}
}
