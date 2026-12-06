package service

// Chat threads (docs.md 7). A turn is a user message, a queued assistant message and
// a task; internal/worker runs the task. Events carry ref thread:<id>.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"loker/internal/hermes"
	"loker/internal/store"
)

// Message statuses before a run ends. A finished assistant message has a hermes.Status.
const (
	MessageQueued  = "queued"
	MessageRunning = "running"
)

// RefGeneral is the ref of the thread that is about nothing in particular.
const RefGeneral = "umum"

const (
	taskChat   = "chat"
	taskAction = "action"
	// maxAttempts: a task interrupted by a restart is run again once.
	maxAttempts = 2
	// executor is the only actor whose approvals and retries the app executes.
	executor = "evan"
	// workerActor is the actor of events written while running a task.
	workerActor = "hermes"
)

// TypeDailyLimit refuses a run once DailyTokenLimit is used up.
const TypeDailyLimit = "/problems/daily-limit"

// ErrDailyLimit is the errors.Is target.
var ErrDailyLimit = &Error{TypeDailyLimit, http.StatusTooManyRequests, "daily token limit reached"}

// ErrNotRunning tells the worker that a message no longer takes output.
var ErrNotRunning = errors.New("service: message is not running")

// Turn is the outcome of Send and Retry. User is zero for Retry.
type Turn struct {
	User, Reply store.Message
	Created     bool // false: Send found the same turn already queued or running
}

type taskPayload struct {
	MessageID string           `json:"message_id"`
	ActionID  string           `json:"action_id,omitempty"`
	Execute   bool             `json:"execute,omitempty"` // carries out an approved action: has side effects
	Messages  []hermes.Message `json:"messages"`
}

// Threads lists the threads, newest first.
func (s *Service) Threads(ctx context.Context) ([]store.Thread, error) {
	return store.New(s.db).ChatListThreads(ctx)
}

// Messages lists a thread's messages, oldest first.
func (s *Service) Messages(ctx context.Context, threadID string) ([]store.Message, error) {
	q := store.New(s.db)
	if _, err := q.GetThread(ctx, threadID); errors.Is(err, sql.ErrNoRows) {
		return nil, refused(ErrNotFound, "thread:%s not found", threadID)
	} else if err != nil {
		return nil, err
	}
	return q.ChatListMessages(ctx, threadID)
}

// OpenThread returns the thread of ref (job:<id>, watch:<id>, app:<id> or umum), creating it if needed.
func (s *Service) OpenThread(ctx context.Context, actor, ref string) (store.Thread, error) {
	var out store.Thread
	err := s.run(ctx, actor, func(u *unit) error {
		var err error
		out, err = u.thread(ref)
		return err
	})
	return out, err
}

func (u *unit) thread(ref string) (store.Thread, error) {
	t, err := u.q.GetThreadByRef(u.ctx, ref)
	if !errors.Is(err, sql.ErrNoRows) {
		return t, err
	}
	if ref != RefGeneral {
		if _, err := u.subject(ref); err != nil {
			return t, err
		}
	}
	if t, err = u.q.CreateThread(u.ctx, store.CreateThreadParams{ID: store.NewID(), Ref: ref}); err != nil {
		return t, err
	}
	return t, u.event("thread.created", "thread:"+t.ID, payload{"ref": ref})
}

// session gives the thread its Hermes session id on first use.
func (u *unit) session(t store.Thread) (store.Thread, error) {
	if t.HermesSessionID.Valid {
		return t, nil
	}
	return u.q.SetThreadSession(u.ctx, store.SetThreadSessionParams{ID: t.ID, HermesSessionID: text("loker-" + t.ID)})
}

// Send queues a turn. While a reply of the thread is queued or running, the same
// content returns that turn (a double click runs once) and other content is refused.
func (s *Service) Send(ctx context.Context, actor, threadID, content string) (Turn, error) {
	var out Turn
	if content = strings.TrimSpace(content); content == "" {
		return out, invalid("a message needs content")
	}
	err := s.run(ctx, actor, func(u *unit) error {
		t, err := load(u, u.q.GetThread, "thread", threadID)
		if err != nil {
			return err
		}
		msgs, err := u.q.ChatListMessages(u.ctx, t.ID)
		if err != nil {
			return err
		}
		if i := slices.IndexFunc(msgs, active); i >= 0 {
			if i > 0 && msgs[i-1].Role == "user" && msgs[i-1].Content == content {
				out = Turn{User: msgs[i-1], Reply: msgs[i]}
				return nil
			}
			return badMove("the thread is still answering; wait or cancel")
		}
		if err := u.withinLimit(s.DailyTokenLimit); err != nil {
			return err
		}
		if t, err = u.session(t); err != nil {
			return err
		}
		prompt := content
		answered, err := u.q.CountAnsweredChats(u.ctx, text("thread:"+t.ID))
		if err != nil {
			return err
		}
		if answered == 0 {
			pre, err := u.preamble(t.Ref)
			if err != nil {
				return err
			}
			prompt = pre + "\n\nPesan Evan:\n" + content
		}
		if out.User, err = u.q.CreateMessage(u.ctx, store.CreateMessageParams{
			ID: store.NewID(), ThreadID: t.ID, Role: "user", Content: content, Status: string(hermes.StatusOK),
		}); err != nil {
			return err
		}
		out.Reply, err = u.enqueue(t.ID, taskChat, taskPayload{Messages: []hermes.Message{{Role: "user", Content: prompt}}})
		out.Created = true
		return err
	})
	if err != nil {
		return Turn{}, err
	}
	return out, nil
}

func active(m store.Message) bool { return m.Status == MessageQueued || m.Status == MessageRunning }

// enqueue creates the queued reply and its task. The request is stored as sent, so a
// rerun under the same Idempotency-Key has the same payload.
func (u *unit) enqueue(threadID, kind string, p taskPayload) (store.Message, error) {
	m, err := u.q.CreateMessage(u.ctx, store.CreateMessageParams{ID: store.NewID(), ThreadID: threadID, Role: "assistant", Status: MessageQueued})
	if err != nil {
		return m, err
	}
	p.MessageID = m.ID
	raw, err := json.Marshal(p)
	if err != nil {
		return m, err
	}
	if err := u.q.CreateTask(u.ctx, store.CreateTaskParams{ID: store.NewID(), Kind: kind, Ref: text("thread:" + threadID), Payload: text(string(raw))}); err != nil {
		return m, err
	}
	return m, u.messageEvent(m)
}

// messageEvent records message.<status>.
func (u *unit) messageEvent(m store.Message) error {
	data := payload{"message_id": m.ID}
	if m.Error.Valid {
		data["error"] = m.Error.String
	}
	return u.event("message."+m.Status, "thread:"+m.ThreadID, data)
}

func (u *unit) saveMessage(m store.Message) (store.Message, error) {
	return u.q.SaveMessage(u.ctx, store.SaveMessageParams{
		ID: m.ID, Content: m.Content, Status: m.Status, ToolSteps: m.ToolSteps, Error: m.Error,
		PromptTokens: m.PromptTokens, CompletionTokens: m.CompletionTokens, TotalTokens: m.TotalTokens,
	})
}

func (u *unit) withinLimit(limit int64) error {
	if limit <= 0 {
		return nil
	}
	now, err := time.Parse(time.RFC3339, u.now)
	if err != nil {
		return err
	}
	y, m, d := now.Local().Date()
	used, err := u.q.SumTokensSince(u.ctx, time.Date(y, m, d, 0, 0, 0, 0, time.Local).UTC().Format(time.RFC3339))
	if err == nil && used >= limit {
		err = refused(ErrDailyLimit, "daily token limit reached: %d of %d used", used, limit)
	}
	return err
}

func (u *unit) taskOf(messageID string) (store.Task, taskPayload, error) {
	var p taskPayload
	task, err := u.q.GetTaskByMessage(u.ctx, messageID)
	if errors.Is(err, sql.ErrNoRows) {
		return task, p, badMove("the message has no run")
	} else if err != nil {
		return task, p, err
	}
	return task, p, json.Unmarshal([]byte(task.Payload.String), &p)
}

// Cancel stops a queued or running reply. The worker aborts the call on the event.
func (s *Service) Cancel(ctx context.Context, actor, messageID string) (store.Message, error) {
	var out store.Message
	err := s.run(ctx, actor, func(u *unit) error {
		m, err := load(u, u.q.GetMessage, "message", messageID)
		if err != nil {
			return err
		}
		if !active(m) {
			return badMove("only a queued or running message can be cancelled; this one is %s", m.Status)
		}
		task, p, err := u.taskOf(m.ID)
		if err != nil {
			return err
		}
		m.Status = string(hermes.StatusCancelled)
		out, _, err = u.end(task, p, m)
		return err
	})
	if err != nil {
		return store.Message{}, err
	}
	return out, nil
}

// Retry queues a new reply for the last one of a thread if that is failed, cancelled
// or partial. The old reply is kept.
func (s *Service) Retry(ctx context.Context, actor, messageID string) (Turn, error) {
	var out Turn
	err := s.run(ctx, actor, func(u *unit) error {
		m, err := load(u, u.q.GetMessage, "message", messageID)
		if err != nil {
			return err
		}
		msgs, err := u.q.ChatListMessages(u.ctx, m.ThreadID)
		if err != nil {
			return err
		}
		if m.Role != "assistant" || msgs[len(msgs)-1].ID != m.ID || active(m) || m.Status == string(hermes.StatusOK) {
			return badMove("only the last reply, if failed, cancelled or partial, can be retried")
		}
		task, p, err := u.taskOf(m.ID)
		if err != nil {
			return err
		}
		if p.Execute && actor != executor {
			return refused(ErrForbiddenAction, "only %s can retry an execution", executor)
		}
		if err := u.withinLimit(s.DailyTokenLimit); err != nil {
			return err
		}
		if p.ActionID != "" {
			if err := u.requeueAction(p.ActionID); err != nil {
				return err
			}
		}
		out.Reply, err = u.enqueue(m.ThreadID, task.Kind, p)
		out.Created = true
		return err
	})
	if err != nil {
		return Turn{}, err
	}
	return out, nil
}

// Run is a claimed task.
type Run struct {
	TaskID, MessageID string
	Request           hermes.Request
}

// ClaimTask marks the oldest runnable task running; nil if there is none.
func (s *Service) ClaimTask(ctx context.Context) (*Run, error) {
	var out *Run
	err := s.run(ctx, workerActor, func(u *unit) error {
		task, err := u.q.NextTask(u.ctx)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		} else if err != nil {
			return err
		}
		var p taskPayload
		if err := json.Unmarshal([]byte(task.Payload.String), &p); err != nil {
			return fmt.Errorf("task %s: %w", task.ID, err)
		}
		m, err := u.q.GetMessage(u.ctx, p.MessageID)
		if err != nil {
			return err
		}
		t, err := u.q.GetThread(u.ctx, m.ThreadID)
		if err != nil {
			return err
		}
		if err := u.q.SaveTask(u.ctx, store.SaveTaskParams{ID: task.ID, Status: "running", Attempts: task.Attempts + 1}); err != nil {
			return err
		}
		m.Status = MessageRunning
		if m, err = u.saveMessage(m); err != nil {
			return err
		}
		if p.ActionID != "" {
			if _, err := u.setAction(p.ActionID, ActionRunning, nil); err != nil {
				return err
			}
		}
		out = &Run{task.ID, m.ID, hermes.Request{SessionID: t.HermesSessionID.String, IdempotencyKey: task.ID, Messages: p.Messages}}
		return u.messageEvent(m)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Progress stores a text delta, or a tool step, of a running reply and publishes it as
// message.delta or message.tool. Those events have no ID and are not in the events
// table: a subscriber that missed some reads the message again.
//
// shortcut: one write per delta; batch them if the database gets busy.
func (s *Service) Progress(ctx context.Context, messageID, delta string, step *hermes.ToolStep) error {
	s.mu.Lock() // keeps the publish in order with committed events
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	u := &unit{ctx: ctx, q: store.New(tx)}
	m, err := u.q.GetMessage(ctx, messageID)
	if err != nil {
		return err
	}
	if m.Status != MessageRunning {
		return ErrNotRunning
	}
	if delta == "" && step == nil {
		return nil
	}
	kind, data := "message.delta", payload{"message_id": m.ID, "text": delta, "offset": utf8.RuneCountInString(m.Content)}
	m.Content += delta
	if step != nil {
		var steps []hermes.ToolStep
		if m.ToolSteps.Valid {
			if err := json.Unmarshal([]byte(m.ToolSteps.String), &steps); err != nil {
				return err
			}
		}
		if i := slices.IndexFunc(steps, func(x hermes.ToolStep) bool { return x.ToolCallID == step.ToolCallID }); i >= 0 {
			steps[i] = *step
		} else {
			steps = append(steps, *step)
		}
		b, err := json.Marshal(steps)
		if err != nil {
			return err
		}
		m.ToolSteps = text(string(b))
		kind, data = "message.tool", payload{"message_id": m.ID, "step": step}
	}
	if _, err := u.saveMessage(m); err != nil {
		return err
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	var after int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(rowid), 0) FROM events`).Scan(&after); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.bus.Publish(Event{After: after, At: s.now().UTC().Format(time.RFC3339), Actor: workerActor, Type: kind, Ref: "thread:" + m.ThreadID, Payload: raw})
	return nil
}

// FinishTask stores the result of a run. The returned action is non-nil if the task
// belonged to one and this call ended it. A result for a message cancelled meanwhile
// only adds its token counts.
func (s *Service) FinishTask(ctx context.Context, taskID string, res hermes.Result) (*store.Action, error) {
	var out *store.Action
	err := s.run(ctx, workerActor, func(u *unit) error {
		task, err := u.q.GetTask(u.ctx, taskID)
		if err != nil {
			return err
		}
		var p taskPayload
		if err := json.Unmarshal([]byte(task.Payload.String), &p); err != nil {
			return err
		}
		m, err := u.q.GetMessage(u.ctx, p.MessageID)
		if err != nil {
			return err
		}
		if res.Usage.TotalTokens > 0 {
			m.PromptTokens = sql.NullInt64{Int64: res.Usage.PromptTokens, Valid: true}
			m.CompletionTokens = sql.NullInt64{Int64: res.Usage.CompletionTokens, Valid: true}
			m.TotalTokens = sql.NullInt64{Int64: res.Usage.TotalTokens, Valid: true}
		}
		if task.Status != "running" || m.Status != MessageRunning {
			if res.Usage.TotalTokens == 0 {
				return nil
			}
			if _, err := u.saveMessage(m); err != nil {
				return err
			}
			return u.event("message.usage", "thread:"+m.ThreadID, payload{"message_id": m.ID})
		}
		m.Status = string(res.Status)
		if res.Content != "" {
			m.Content = res.Content
		}
		if res.Err != nil {
			m.Error = text(res.Err.Error())
		}
		_, out, err = u.end(task, p, m)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// end closes a task with the final state of its reply, and moves its action along.
func (u *unit) end(task store.Task, p taskPayload, m store.Message) (store.Message, *store.Action, error) {
	status := "done"
	if m.Status == string(hermes.StatusFailed) {
		status = "failed"
	}
	if err := u.q.SaveTask(u.ctx, store.SaveTaskParams{ID: task.ID, Status: status, Attempts: task.Attempts, Error: m.Error}); err != nil {
		return m, nil, err
	}
	m, err := u.saveMessage(m)
	if err != nil {
		return m, nil, err
	}
	if err := u.messageEvent(m); err != nil {
		return m, nil, err
	}
	if p.ActionID == "" {
		return m, nil, nil
	}
	proposal := strings.TrimSpace(m.Content)
	next, data := ActionError, map[string]any{"error": strings.TrimSpace("run " + m.Status + " " + m.Error.String)}
	switch {
	case m.Status == string(hermes.StatusCancelled):
		next = ActionCancelled
	case p.Execute:
		if m.Status == string(hermes.StatusOK) && proposal != "" {
			next, data = ActionCompleted, map[string]any{"result": proposal, "result_message_id": m.ID, "executed_at": u.now, "error": nil}
		}
	case m.Status == string(hermes.StatusOK) && proposal != "":
		next, data = ActionProposed, map[string]any{"proposal": proposal, "message_id": m.ID, "proposed_at": u.now, "error": nil}
	}
	a, err := u.setAction(p.ActionID, next, data)
	return m, &a, err
}

// RecoverTasks handles tasks left running by a stopped process: requeued the first
// time, failed the second; an execution is failed at once, as it has side effects. It returns the actions that failed. Call it before claiming.
func (s *Service) RecoverTasks(ctx context.Context) ([]store.Action, error) {
	var failed []store.Action
	err := s.run(ctx, workerActor, func(u *unit) error {
		tasks, err := u.q.ListRunningTasks(u.ctx)
		if err != nil {
			return err
		}
		for _, task := range tasks {
			var p taskPayload
			if err := json.Unmarshal([]byte(task.Payload.String), &p); err != nil {
				return fmt.Errorf("task %s: %w", task.ID, err)
			}
			m, err := u.q.GetMessage(u.ctx, p.MessageID)
			if err != nil {
				return err
			}
			if p.Execute || task.Attempts >= maxAttempts {
				reason := "interrupted by a restart twice"
				if p.Execute {
					reason = "execution interrupted by a restart; not run again, check ~/resume before retrying"
				}
				m.Status, m.Error = string(hermes.StatusFailed), text(reason)
				_, a, err := u.end(task, p, m)
				if err != nil {
					return err
				}
				if a != nil {
					failed = append(failed, *a)
				}
				continue
			}
			if err := u.q.SaveTask(u.ctx, store.SaveTaskParams{ID: task.ID, Status: "queued", Attempts: task.Attempts}); err != nil {
				return err
			}
			m.Status, m.Content, m.ToolSteps = MessageQueued, "", sql.NullString{}
			if m, err = u.saveMessage(m); err != nil {
				return err
			}
			if err := u.messageEvent(m); err != nil {
				return err
			}
			if p.ActionID != "" {
				if _, err := u.setAction(p.ActionID, ActionQueued, nil); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return failed, nil
}
