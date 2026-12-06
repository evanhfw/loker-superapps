package api

// Chat and action endpoints (docs.md 6.2, 6.3). Rules live in internal/service; the
// runs are done by internal/worker.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"

	"github.com/danielgtaylor/huma/v2"

	"loker/internal/hermes"
	"loker/internal/service"
	"loker/internal/store"
)

const typeChatDisabled = "/problems/chat-disabled"

// Capabilities tells the UI what this server can do.
type Capabilities struct {
	ChatEnabled     bool  `json:"chat_enabled" doc:"false: sending, retrying and requesting CV or cover letter actions answer 503"`
	DailyTokenLimit int64 `json:"daily_token_limit" doc:"0 means no limit"`
}

// Thread is the chat about one job, watch item or application, or the general one.
type Thread struct {
	ID        string `json:"id"`
	Version   int64  `json:"version"`
	Ref       string `json:"ref" doc:"job:<id>, watch:<id>, app:<id> or umum"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
}

// Message is one entry of a thread.
type Message struct {
	ID               string            `json:"id"`
	Version          int64             `json:"version"`
	ThreadID         string            `json:"thread_id"`
	Role             string            `json:"role" enum:"user,assistant"`
	Content          string            `json:"content" doc:"grows while running"`
	Status           string            `json:"status" doc:"queued, running, ok, partial, failed or cancelled"`
	Error            *string           `json:"error"`
	ToolSteps        []hermes.ToolStep `json:"tool_steps" nullable:"false"`
	PromptTokens     *int64            `json:"prompt_tokens"`
	CompletionTokens *int64            `json:"completion_tokens"`
	TotalTokens      *int64            `json:"total_tokens"`
	CreatedAt        string            `json:"created_at"`
	UpdatedAt        string            `json:"updated_at"`
}

// Turn is a queued run.
type Turn struct {
	User    *Message `json:"user,omitempty" doc:"absent on retry"`
	Reply   Message  `json:"reply"`
	Created bool     `json:"created" doc:"false: the same turn was already queued or running"`
}

// Action is something Hermes proposes and Evan decides on.
type Action struct {
	ID          string          `json:"id"`
	Version     int64           `json:"version"`
	LegacyID    *string         `json:"legacy_id"`
	Kind        string          `json:"kind"`
	Ref         *string         `json:"ref"`
	Status      string          `json:"status" doc:"queued, running, proposed, approved, rejected, completed, error, cancelled, or an imported status"`
	Payload     json.RawMessage `json:"payload" doc:"object; url, candidate, proposal, proposed_at, message_id, result, result_message_id, executed_at, error where known"`
	RequestedBy *string         `json:"requested_by"`
	DecidedBy   *string         `json:"decided_by"`
	DecidedAt   *string         `json:"decided_at"`
	CreatedAt   string          `json:"created_at"`
	UpdatedAt   string          `json:"updated_at"`
}

// NewThreadBody names what a thread is about.
type NewThreadBody struct {
	Ref string `json:"ref" minLength:"1" doc:"job:<id>, watch:<id>, app:<id> or umum"`
}

// SendBody is a user message.
type SendBody struct {
	Content string `json:"content" minLength:"1"`
}

// NewActionBody is an action to request.
type NewActionBody struct {
	Kind    string         `json:"kind" doc:"write_cv, write_cover_letter, publish_resume, fetch_jd or set_status"`
	Ref     string         `json:"ref,omitempty" doc:"job:<id>, watch:<id> or app:<id>"`
	Details map[string]any `json:"details,omitempty"`
}

// RequestedAction is the result of requesting an action.
type RequestedAction struct {
	Action  Action `json:"action"`
	Created bool   `json:"created" doc:"false: one of this kind was already open for the URL"`
}

func thread(t store.Thread) Thread {
	return Thread{t.ID, t.Version, t.Ref, t.CreatedAt, t.UpdatedAt}
}

func message(m store.Message) (Message, error) {
	out := Message{
		ID: m.ID, Version: m.Version, ThreadID: m.ThreadID, Role: m.Role, Content: m.Content, Status: m.Status,
		Error: str(m.Error), ToolSteps: []hermes.ToolStep{}, PromptTokens: num(m.PromptTokens),
		CompletionTokens: num(m.CompletionTokens), TotalTokens: num(m.TotalTokens), CreatedAt: m.CreatedAt, UpdatedAt: m.UpdatedAt,
	}
	if m.ToolSteps.Valid {
		if err := json.Unmarshal([]byte(m.ToolSteps.String), &out.ToolSteps); err != nil {
			return out, fmt.Errorf("tool steps of message %s: %w", m.ID, err)
		}
	}
	return out, nil
}

func turn(t service.Turn) (Turn, error) {
	out := Turn{Created: t.Created}
	var err error
	if out.Reply, err = message(t.Reply); err != nil {
		return out, err
	}
	if t.User.ID != "" {
		u, err := message(t.User)
		if err != nil {
			return out, err
		}
		out.User = &u
	}
	return out, nil
}

func action(a store.Action) Action {
	return Action{
		ID: a.ID, Version: a.Version, LegacyID: str(a.LegacyID), Kind: a.Kind, Ref: str(a.Ref), Status: a.Status,
		Payload: raw(a.Payload), RequestedBy: str(a.RequestedBy), DecidedBy: str(a.DecidedBy),
		DecidedAt: str(a.DecidedAt), CreatedAt: a.CreatedAt, UpdatedAt: a.UpdatedAt,
	}
}

// all is an unpaged list in the shape of the paged ones.
//
// shortcut: threads, messages and actions are returned whole; page them past a few hundred.
func all[R, T any](rows []R, convert func(R) (T, error)) (*body[list[T]], error) {
	out := list[T]{Items: []T{}}
	for _, r := range rows {
		v, err := convert(r)
		if err != nil {
			return nil, err
		}
		out.Items = append(out.Items, v)
	}
	return &body[list[T]]{out}, nil
}

type threadsInput struct {
	Ref string `query:"ref" doc:"only the thread of this ref"`
}

type actionsInput struct {
	Status string `query:"status" doc:"exact status, e.g. proposed"`
}

func registerChat(api huma.API, c Config) {
	s := c.Service
	enabled := func() error {
		if c.Chat {
			return nil
		}
		return &service.Error{Type: typeChatDisabled, Status: http.StatusServiceUnavailable, Detail: "chat is not enabled on this server: LOKER_HERMES_KEY is not set"}
	}

	get(api, "get-capabilities", "/capabilities", func(context.Context, *struct{}) (*body[Capabilities], error) {
		return &body[Capabilities]{Capabilities{c.Chat, s.DailyTokenLimit}}, nil
	})
	get(api, "list-threads", "/threads", func(ctx context.Context, in *threadsInput) (*body[list[Thread]], error) {
		rows, err := s.Threads(ctx)
		if err != nil {
			return nil, err
		}
		if in.Ref != "" {
			rows = slices.DeleteFunc(rows, func(t store.Thread) bool { return t.Ref != in.Ref })
		}
		return all(rows, func(t store.Thread) (Thread, error) { return thread(t), nil })
	})
	post(api, "open-thread", "/threads", func(ctx context.Context, actor string, in *struct{ Body NewThreadBody }) (Thread, error) {
		t, err := s.OpenThread(ctx, actor, in.Body.Ref)
		return thread(t), err
	})
	get(api, "list-messages", "/threads/{id}/messages", func(ctx context.Context, in *byID) (*body[list[Message]], error) {
		rows, err := s.Messages(ctx, in.ID)
		if err != nil {
			return nil, err
		}
		return all(rows, message)
	})
	command(api, "send-message", http.MethodPost, "/threads/{id}/messages", http.StatusAccepted, func(ctx context.Context, actor string, in *newChild[SendBody]) (Turn, error) {
		if err := enabled(); err != nil {
			return Turn{}, err
		}
		t, err := s.Send(ctx, actor, in.ID, in.Body.Content)
		if err != nil {
			return Turn{}, err
		}
		return turn(t)
	})
	post(api, "cancel-message", "/messages/{id}:cancel", func(ctx context.Context, actor string, in *byID) (Message, error) {
		m, err := s.Cancel(ctx, actor, in.ID)
		if err != nil {
			return Message{}, err
		}
		return message(m)
	})
	command(api, "retry-message", http.MethodPost, "/messages/{id}:retry", http.StatusAccepted, func(ctx context.Context, actor string, in *byID) (Turn, error) {
		if err := enabled(); err != nil {
			return Turn{}, err
		}
		t, err := s.Retry(ctx, actor, in.ID)
		if err != nil {
			return Turn{}, err
		}
		return turn(t)
	})

	get(api, "list-actions", "/actions", func(ctx context.Context, in *actionsInput) (*body[list[Action]], error) {
		rows, err := s.Actions(ctx, in.Status)
		if err != nil {
			return nil, err
		}
		return all(rows, func(a store.Action) (Action, error) { return action(a), nil })
	})
	post(api, "request-action", "/actions", func(ctx context.Context, actor string, in *struct{ Body NewActionBody }) (RequestedAction, error) {
		b := in.Body
		// These two queue a run; without a worker it would wait forever.
		if b.Kind == service.KindWriteCV || b.Kind == service.KindWriteCoverLetter {
			if err := enabled(); err != nil {
				return RequestedAction{}, err
			}
		}
		var details json.RawMessage
		if b.Details != nil {
			var err error
			if details, err = json.Marshal(b.Details); err != nil {
				return RequestedAction{}, err
			}
		}
		out, err := s.RequestAction(ctx, actor, service.ActionRequest{Kind: b.Kind, Ref: b.Ref, Details: details})
		if err != nil {
			return RequestedAction{}, err
		}
		return RequestedAction{action(out.Action), out.Created}, nil
	})
	post(api, "approve-action", "/actions/{id}:approve", versioned(s.Approve, plain(action)))
	post(api, "reject-action", "/actions/{id}:reject", versioned(s.Reject, plain(action)))
}
