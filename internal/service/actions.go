package service

// Actions (docs.md 6.2, 6.3). Events carry ref action:<id>.

import (
	"cmp"
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"

	"loker/internal/hermes"
	"loker/internal/store"
)

// Action kinds. None applies, submits or messages anyone (brief.md 6.1).
const (
	KindWriteCV          = "write_cv"
	KindWriteCoverLetter = "write_cover_letter"
	KindPublishResume    = "publish_resume"
	KindFetchJD          = "fetch_jd"
	KindSetStatus        = "set_status"
)

var actionKinds = []string{KindWriteCV, KindWriteCoverLetter, KindPublishResume, KindFetchJD, KindSetStatus}

// Action statuses. Imported actions keep theirs.
const (
	ActionQueued    = "queued"
	ActionRunning   = "running"
	ActionProposed  = "proposed"
	ActionApproved  = "approved"
	ActionRejected  = "rejected"
	ActionError     = "error"
	ActionCancelled = "cancelled"
	ActionCompleted = "completed" // an approved action that the app executed
)

// Problem types of actions.
const (
	TypeForbiddenAction = "/problems/forbidden-action"
	TypeAlreadyDecided  = "/problems/already-decided"
)

// errors.Is targets.
var (
	ErrForbiddenAction = &Error{TypeForbiddenAction, http.StatusForbidden, "forbidden action"}
	ErrAlreadyDecided  = &Error{TypeAlreadyDecided, http.StatusConflict, "already decided"}
)

// The CV and cover letter prompts of loker-dashboard/action_runner.py, verbatim.
var (
	//go:embed prompts/cv.txt
	cvPrompt string
	//go:embed prompts/cl.txt
	clPrompt string
	//go:embed prompts/execute.txt
	executePrompt string
)

var resumeDir = cmp.Or(os.Getenv("LOKER_RESUME_DIR"), "~/resume") // only named in the prompt; the backend never opens it

// ActionRequest is the input of RequestAction.
type ActionRequest struct {
	Kind    string
	Ref     string          // job:<id>, watch:<id> or app:<id>; required for write_cv and write_cover_letter
	Details json.RawMessage // optional JSON object, kept in the payload
}

// ActionPayload is the part of actions.payload the backend reads.
type ActionPayload struct {
	URL       string    `json:"url"`
	SessionID string    `json:"session_id"`
	Candidate Candidate `json:"candidate"`
	Proposal  string    `json:"proposal"`
}

// Requested is the result of RequestAction.
type Requested struct {
	Action  store.Action
	Created bool // false: the same kind for the same URL was already queued, running or proposed
}

// Actions lists actions, newest first; an empty status means all.
func (s *Service) Actions(ctx context.Context, status string) ([]store.Action, error) {
	return store.New(s.db).ChatListActions(ctx, text(status))
}

// RequestAction creates an action. The two write kinds queue a Hermes run in the
// subject's thread that makes the proposal; the others are proposed at once.
func (s *Service) RequestAction(ctx context.Context, actor string, in ActionRequest) (Requested, error) {
	var out Requested
	if !slices.Contains(actionKinds, in.Kind) {
		return out, refused(ErrForbiddenAction, "action kind %q is not allowed", in.Kind)
	}
	template := map[string]string{KindWriteCV: cvPrompt, KindWriteCoverLetter: clPrompt}[in.Kind]
	data := map[string]any{}
	if len(in.Details) > 0 {
		if err := json.Unmarshal(in.Details, &data); err != nil || data == nil {
			return out, invalid("details must be a JSON object")
		}
		delete(data, "proposal") // only a run writes it
	}
	err := s.run(ctx, actor, func(u *unit) error {
		var sub subject
		if in.Ref != "" {
			var err error
			if sub, err = u.subject(in.Ref); err != nil {
				return err
			}
		}
		if template != "" && sub.URL == "" {
			return invalid("%s needs a ref with a job URL", in.Kind)
		}
		if sub.URL != "" {
			a, err := u.q.FindLiveAction(u.ctx, store.FindLiveActionParams{Kind: in.Kind, Url: sub.URL})
			if err == nil {
				out.Action = a
				return nil
			} else if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		maps.Copy(data, map[string]any{"url": sub.URL, "session_id": sub.SessionID, "candidate": sub.Candidate})
		status := ActionProposed
		if template != "" {
			status = ActionQueued
			if err := u.withinLimit(s.DailyTokenLimit); err != nil {
				return err
			}
		} else {
			data["proposed_at"] = u.now
		}
		raw, err := json.Marshal(data)
		if err != nil {
			return err
		}
		if out.Action, err = u.q.CreateAction(u.ctx, store.CreateActionParams{
			ID: store.NewID(), Kind: in.Kind, Ref: text(in.Ref), Payload: text(string(raw)), Status: status, RequestedBy: text(actor),
		}); err != nil {
			return err
		}
		out.Created = true
		if err := u.actionEvent("action.requested", out.Action); err != nil {
			return err
		}
		if template == "" {
			return nil
		}
		t, err := u.thread(in.Ref)
		if err != nil {
			return err
		}
		if t, err = u.session(t); err != nil {
			return err
		}
		c := sub.Candidate
		prompt := strings.NewReplacer("{title}", c.Title, "{company}", c.Company, "{location}", c.Location,
			"{work_type}", c.WorkType, "{salary}", c.Salary, "{extra}", c.Extra, "{url}", sub.URL, "{resume}", resumeDir).Replace(template)
		_, err = u.enqueue(t.ID, taskAction, taskPayload{ActionID: out.Action.ID, Messages: []hermes.Message{{Role: "user", Content: prompt}}})
		return err
	})
	if err != nil {
		return Requested{}, err
	}
	return out, nil
}

func (u *unit) actionEvent(kind string, a store.Action) error {
	u.change.Actions = true
	return u.event(kind, "action:"+a.ID, payload{"kind": a.Kind, "ref": a.Ref.String, "status": a.Status})
}

func (u *unit) action(id string) (store.Action, error) {
	return load(u, u.q.GetAction, "action", id)
}

// setAction moves an action and merges data into its payload (a nil value removes the key).
func (u *unit) setAction(id, status string, data map[string]any) (store.Action, error) {
	a, err := u.action(id)
	if err != nil {
		return a, err
	}
	if data != nil {
		all := map[string]any{}
		if a.Payload.Valid {
			if err := json.Unmarshal([]byte(a.Payload.String), &all); err != nil {
				return a, err
			}
		}
		for k, v := range data {
			if v == nil {
				delete(all, k)
			} else {
				all[k] = v
			}
		}
		raw, err := json.Marshal(all)
		if err != nil {
			return a, err
		}
		a.Payload = text(string(raw))
	}
	a.Status = status
	return u.saveAction(a)
}

// saveAction writes the action and records action.<status>.
func (u *unit) saveAction(a store.Action) (store.Action, error) {
	a, err := u.q.SaveAction(u.ctx, store.SaveActionParams{ID: a.ID, Status: a.Status, Payload: a.Payload, DecidedBy: a.DecidedBy, DecidedAt: a.DecidedAt})
	if err != nil {
		return a, err
	}
	return a, u.actionEvent("action."+a.Status, a)
}

// requeueAction readies a failed or cancelled action for a retry of its run.
func (u *unit) requeueAction(id string) error {
	a, err := u.action(id)
	if err != nil {
		return err
	}
	if a.Status != ActionError && a.Status != ActionCancelled {
		return badMove("the action is %s", a.Status)
	}
	var p ActionPayload
	if err := json.Unmarshal([]byte(a.Payload.String), &p); err != nil {
		return err
	}
	if _, err := u.q.FindLiveAction(u.ctx, store.FindLiveActionParams{Kind: a.Kind, Url: p.URL}); err == nil {
		return badMove("a newer action of this kind is already open for the URL")
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	_, err = u.setAction(a.ID, ActionQueued, map[string]any{"error": nil})
	return err
}

// Approve records the decision on a proposed action; id may be the legacy id. The
// first decision wins. If evan approves a write action and Execute is set, a run that
// carries it out is queued and the action goes on to queued, running, then completed,
// error or cancelled. Hermes executes what it approves itself.
func (s *Service) Approve(ctx context.Context, actor, id string, version int64) (store.Action, error) {
	return s.decide(ctx, actor, id, version, ActionApproved)
}

// Reject is the other decision.
func (s *Service) Reject(ctx context.Context, actor, id string, version int64) (store.Action, error) {
	return s.decide(ctx, actor, id, version, ActionRejected)
}

func (s *Service) decide(ctx context.Context, actor, id string, version int64, status string) (store.Action, error) {
	var out store.Action
	err := s.run(ctx, actor, func(u *unit) error {
		a, err := u.action(id)
		if err != nil {
			return err
		}
		// Before the version check: the loser of a race must learn that it was decided.
		// DecidedAt: an executing action has moved past approved.
		if a.DecidedAt.Valid || a.Status == ActionApproved || a.Status == ActionRejected {
			return refused(ErrAlreadyDecided, "action already %s by %s", a.Status, a.DecidedBy.String)
		}
		if err := check("action:"+a.ID, a.DeletedAt, false, a.Version, version); err != nil {
			return err
		}
		if a.Status != ActionProposed {
			return badMove("only a proposed action can be decided; this one is %s", a.Status)
		}
		a.Status, a.DecidedBy, a.DecidedAt = status, text(actor), text(u.now)
		if out, err = u.saveAction(a); err != nil || !s.Execute || actor != executor || status != ActionApproved {
			return err
		}
		out, err = u.execution(out, s.DailyTokenLimit)
		return err
	})
	if err != nil {
		return store.Action{}, err
	}
	return out, nil
}

// execution queues the run that carries out an approved write action, in the thread
// of its subject. Other actions, and imported ones without ref or proposal, stay approved.
func (u *unit) execution(a store.Action, limit int64) (store.Action, error) {
	what := map[string]string{KindWriteCV: "CV turunan resume-<company>-<role>.md", KindWriteCoverLetter: "cover letter coverletter-<company>-<role>.md"}[a.Kind]
	if what == "" || a.Ref.String == "" {
		return a, nil
	}
	var p ActionPayload
	if err := json.Unmarshal([]byte(a.Payload.String), &p); err != nil || strings.TrimSpace(p.Proposal) == "" {
		return a, err
	}
	if err := u.withinLimit(limit); err != nil {
		return a, err
	}
	t, err := u.thread(a.Ref.String)
	if err != nil {
		return a, err
	}
	if t, err = u.session(t); err != nil {
		return a, err
	}
	if a, err = u.setAction(a.ID, ActionQueued, nil); err != nil {
		return a, err
	}
	c := p.Candidate
	prompt := strings.NewReplacer("{what}", what, "{title}", c.Title, "{company}", c.Company, "{url}", p.URL,
		"{resume}", resumeDir, "{proposal}", p.Proposal).Replace(executePrompt)
	_, err = u.enqueue(t.ID, taskAction, taskPayload{ActionID: a.ID, Execute: true, Messages: []hermes.Message{{Role: "user", Content: prompt}}})
	return a, err
}

// DeliveryFailed records that a proposal did not reach Telegram.
func (s *Service) DeliveryFailed(ctx context.Context, actionID string, cause error) error {
	return s.run(ctx, workerActor, func(u *unit) error {
		return u.event("action.delivery_failed", "action:"+actionID, payload{"error": cause.Error()})
	})
}
