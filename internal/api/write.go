package api

// Command endpoints (docs.md 6.2) on top of internal/service. Rules live there.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"loker/internal/importer"
	"loker/internal/service"
	"loker/internal/store"
)

const typePreconditionRequired = "/problems/precondition-required"

// Match is the version a change is based on.
type Match struct {
	IfMatch string `header:"If-Match" doc:"version of the resource, required"`
}

func (m Match) version() (int64, error) {
	if m.IfMatch == "" {
		return 0, &service.Error{Type: typePreconditionRequired, Status: http.StatusPreconditionRequired, Detail: "send If-Match: <version>"}
	}
	v, err := strconv.ParseInt(strings.Trim(m.IfMatch, `"`), 10, 64)
	if err != nil {
		return 0, &service.Error{Type: service.TypeInvalidInput, Status: http.StatusUnprocessableEntity, Detail: "If-Match must be a version number"}
	}
	return v, nil
}

// Target addresses a resource and the version the caller saw.
type Target struct {
	ID string `path:"id"`
	Match
}

type withBody[T any] struct {
	Target
	Body T
}

// NoteBody is the optional note of closing a watch item.
type NoteBody struct {
	Note string `json:"note,omitempty"`
}

type closeInput struct {
	Target
	Body *NoteBody `required:"false"`
}

// TextBody is the content of a note.
type TextBody struct {
	Body string `json:"body" minLength:"1"`
}

// DocumentBody is the content of a document.
type DocumentBody struct {
	Kind       string `json:"kind" enum:"cv,cover_letter"`
	SourcePath string `json:"source_path,omitempty"`
	ResumeID   string `json:"resume_id,omitempty"`
	Status     string `json:"status,omitempty" enum:"draf,terbit"`
}

func (d DocumentBody) input() service.DocumentInput {
	return service.DocumentInput{Kind: d.Kind, SourcePath: d.SourcePath, ResumeID: d.ResumeID, Status: d.Status}
}

// NewWatchBody is a watch item to add.
type NewWatchBody struct {
	Company      string `json:"company" minLength:"1"`
	Role         string `json:"role" minLength:"1"`
	JobID        string `json:"job_id,omitempty"`
	URL          string `json:"url,omitempty"`
	Type         string `json:"type,omitempty"`
	Location     string `json:"location,omitempty"`
	SalaryText   string `json:"salary_text,omitempty"`
	Deadline     string `json:"deadline,omitempty"`
	DeadlineNote string `json:"deadline_note,omitempty"`
	HowToApply   string `json:"how_to_apply,omitempty"`
	WhyFit       string `json:"why_fit,omitempty"`
	Gap          string `json:"gap,omitempty"`
	Flow         string `json:"flow,omitempty" doc:"selection steps, comma separated"`
	Gates        any    `json:"gates,omitempty" doc:"any JSON"`
}

// TriageBody is Evan's decision on a job.
type TriageBody struct {
	Decision string `json:"decision" enum:"save,reject"`
	Reason   string `json:"reason,omitempty"`
}

// SnoozeBody hides a watch item until a date.
type SnoozeBody struct {
	Until string `json:"until" format:"date" doc:"YYYY-MM-DD after today"`
}

// MoveBody is a drag on the board.
type MoveBody struct {
	Phase string `json:"phase" enum:"preparing,applied,test,interview,offer"`
}

// LessonBody is what was learned from an application.
type LessonBody struct {
	Lesson string `json:"lesson" doc:"empty clears it"`
}

// SetStepBody names the step to make current.
type SetStepBody struct {
	StepID string `json:"step_id"`
}

// ReorderBody is the new order of all steps.
type ReorderBody struct {
	StepIDs []string `json:"step_ids" nullable:"false"`
}

// NewStepBody is a step to add.
type NewStepBody struct {
	Label string `json:"label" minLength:"1"`
	Phase string `json:"phase" enum:"applied,test,interview,offer"`
}

// Triaged is the result of a triage command.
type Triaged struct {
	Job       Job        `json:"job"`
	WatchItem *WatchItem `json:"watch_item,omitempty" doc:"the item that saving created or found, or undoing removed"`
}

// Converted is the result of converting a watch item.
type Converted struct {
	WatchItem   WatchItem   `json:"watch_item"`
	Application Application `json:"application"`
}

// Unconverted is the result of undoing a conversion.
type Unconverted struct {
	WatchItem            WatchItem `json:"watch_item"`
	RemovedApplicationID string    `json:"removed_application_id"`
}

// Notification is a message to Evan.
type Notification struct {
	ID        string  `json:"id"`
	Version   int64   `json:"version"`
	Body      string  `json:"body"`
	Ref       *string `json:"ref"`
	ReadAt    *string `json:"read_at"`
	CreatedAt string  `json:"created_at"`
}

// NewNotificationBody is a message to add.
type NewNotificationBody struct {
	Body string `json:"body" minLength:"1"`
	Ref  string `json:"ref,omitempty" doc:"what it is about, e.g. app:<id>"`
}

// Ingested is the result of a scan.
type Ingested struct {
	Sessions []string `json:"sessions" nullable:"false" doc:"ids of the sessions ingested by this call"`
	Skipped  []string `json:"skipped" nullable:"false" doc:"unreadable or unknown files"`
}

func watchRow(w store.WatchItem) WatchItem { return watchItem(store.ListWatchItemsRow{WatchItem: w}) }

func note(n store.Note) Note {
	return Note{n.ID, n.Version, str(n.Author), n.Body, n.CreatedAt, n.UpdatedAt}
}

func document(d store.Document) Document {
	return Document{d.ID, d.Version, d.Kind, str(d.SourcePath), str(d.ResumeID), d.Status, d.CreatedAt, d.UpdatedAt}
}

func notification(n store.Notification) Notification {
	return Notification{n.ID, n.Version, n.Body, str(n.Ref), str(n.ReadAt), n.CreatedAt}
}

type notificationsInput struct {
	Page
	Unread bool `query:"unread"`
}

func (r reader) listNotifications(ctx context.Context, in *notificationsInput) (*body[list[Notification]], error) {
	var unread any
	if in.Unread {
		unread = 1
	}
	rows, err := store.New(r.db).ListNotifications(ctx, store.ListNotificationsParams{Before: opt(in.Cursor), Unread: unread, Lim: int64(in.Limit) + 1})
	if err != nil {
		return nil, err
	}
	return paginate(rows, in.Limit, notification, func(n Notification) string { return n.ID }), nil
}

// command registers a write; h gets the actor of the request.
func command[I, O any](api huma.API, id, method, path string, status int, h func(context.Context, string, *I) (O, error)) {
	handle(api, huma.Operation{OperationID: id, Method: method, Path: "/api/v1" + path, DefaultStatus: status},
		func(ctx context.Context, in *I) (*body[O], error) {
			out, err := h(ctx, Actor(ctx), in)
			if err != nil {
				return nil, err
			}
			return &body[O]{out}, nil
		})
}

func post[I, O any](api huma.API, id, path string, h func(context.Context, string, *I) (O, error)) {
	command(api, id, http.MethodPost, path, http.StatusOK, h)
}

// versioned adapts a service command that takes only the id and version.
func versioned[T, O any](run func(context.Context, string, string, int64) (T, error), convert func(context.Context, T) (O, error)) func(context.Context, string, *Target) (O, error) {
	return func(ctx context.Context, actor string, in *Target) (O, error) {
		var zero O
		v, err := in.version()
		if err != nil {
			return zero, err
		}
		out, err := run(ctx, actor, in.ID, v)
		if err != nil {
			return zero, err
		}
		return convert(ctx, out)
	}
}

// with adapts a service command that takes the id, the version and something from the body.
func with[B, T, O any](run func(context.Context, string, string, int64, B) (T, error), convert func(context.Context, T) (O, error)) func(context.Context, string, Target, B) (O, error) {
	return func(ctx context.Context, actor string, in Target, arg B) (O, error) {
		return versioned(func(ctx context.Context, actor, id string, v int64) (T, error) {
			return run(ctx, actor, id, v, arg)
		}, convert)(ctx, actor, &in)
	}
}

func plain[T, O any](convert func(T) O) func(context.Context, T) (O, error) {
	return func(_ context.Context, v T) (O, error) { return convert(v), nil }
}

func registerWrite(api huma.API, c Config) {
	s, r := c.Service, reader{c.DB}

	// reload reads a committed application with its steps, notes and documents.
	reload := func(ctx context.Context, a service.Application) (Application, error) {
		out, err := r.getApplication(context.WithoutCancel(ctx), &byID{a.ID})
		if err != nil {
			return Application{}, err
		}
		return out.Body, nil
	}
	triaged := plain(func(t service.Triaged) Triaged {
		out := Triaged{Job: job(store.ListJobsRow{Job: t.Job})}
		if t.Watch != nil {
			w := watchRow(*t.Watch)
			out.WatchItem = &w
		}
		return out
	})
	watched := plain(watchRow)

	post(api, "ingest-sessions", "/sessions:ingest", func(ctx context.Context, _ string, _ *struct{}) (Ingested, error) {
		ids, skipped, err := importer.Scan(ctx, c.DB, c.StateDir)
		return Ingested{append([]string{}, ids...), append([]string{}, skipped...)}, err
	})

	triage := with(func(ctx context.Context, actor, id string, v int64, b TriageBody) (service.Triaged, error) {
		return s.Triage(ctx, actor, id, v, service.Decision(b.Decision), b.Reason)
	}, triaged)
	post(api, "triage-job", "/jobs/{id}:triage", func(ctx context.Context, actor string, in *withBody[TriageBody]) (Triaged, error) {
		return triage(ctx, actor, in.Target, in.Body)
	})
	post(api, "untriage-job", "/jobs/{id}:untriage", versioned(s.Untriage, triaged))

	command(api, "add-watch-item", http.MethodPost, "/watch-items", http.StatusCreated, func(ctx context.Context, actor string, in *struct{ Body NewWatchBody }) (WatchItem, error) {
		b := in.Body
		var gates json.RawMessage
		if b.Gates != nil {
			var err error
			if gates, err = json.Marshal(b.Gates); err != nil {
				return WatchItem{}, err
			}
		}
		w, err := s.AddWatch(ctx, actor, service.NewWatch{
			JobID: b.JobID, Company: b.Company, Role: b.Role, URL: b.URL, Type: b.Type, Location: b.Location, SalaryText: b.SalaryText,
			Deadline: b.Deadline, DeadlineNote: b.DeadlineNote, HowToApply: b.HowToApply, WhyFit: b.WhyFit, Gap: b.Gap, Flow: b.Flow, Gates: gates,
		})
		if err != nil {
			return WatchItem{}, err
		}
		return watchRow(w), nil
	})
	command(api, "delete-watch-item", http.MethodDelete, "/watch-items/{id}", http.StatusOK, versioned(s.DeleteWatch, watched))
	post(api, "restore-watch-item", "/watch-items/{id}:restore", versioned(s.RestoreWatch, watched))
	closing := func(name string, run func(context.Context, string, string, int64, string) (store.WatchItem, error)) {
		h := with(run, watched)
		post(api, name+"-watch-item", "/watch-items/{id}:"+name, func(ctx context.Context, actor string, in *closeInput) (WatchItem, error) {
			var b NoteBody
			if in.Body != nil {
				b = *in.Body
			}
			return h(ctx, actor, in.Target, b.Note)
		})
	}
	closing("done", s.DoneWatch)
	closing("skip", s.SkipWatch)
	post(api, "reopen-watch-item", "/watch-items/{id}:reopen", versioned(s.ReopenWatch, watched))
	snooze := with(s.SnoozeWatch, watched)
	post(api, "snooze-watch-item", "/watch-items/{id}:snooze", func(ctx context.Context, actor string, in *withBody[SnoozeBody]) (WatchItem, error) {
		return snooze(ctx, actor, in.Target, in.Body.Until)
	})
	post(api, "unsnooze-watch-item", "/watch-items/{id}:unsnooze", versioned(s.UnsnoozeWatch, watched))
	post(api, "convert-watch-item", "/watch-items/{id}:convert", versioned(s.ConvertWatch, func(ctx context.Context, out service.Converted) (Converted, error) {
		a, err := reload(ctx, out.Application)
		w := watchRow(out.Watch)
		w.ApplicationID = &a.ID
		return Converted{w, a}, err
	}))
	post(api, "unconvert-watch-item", "/watch-items/{id}:unconvert", versioned(s.UnconvertWatch, plain(func(out service.Converted) Unconverted {
		return Unconverted{watchRow(out.Watch), out.Application.ID}
	})))

	post(api, "mark-application-sent", "/applications/{id}:mark-sent", versioned(s.MarkSent, reload))
	post(api, "archive-application", "/applications/{id}:archive", versioned(s.Archive, reload))
	post(api, "unarchive-application", "/applications/{id}:unarchive", versioned(s.Unarchive, reload))
	move := with(s.MoveToPhase, reload)
	post(api, "move-application", "/applications/{id}:move", func(ctx context.Context, actor string, in *withBody[MoveBody]) (Application, error) {
		return move(ctx, actor, in.Target, in.Body.Phase)
	})
	lesson := with(s.SetLesson, reload)
	command(api, "set-lesson", http.MethodPut, "/applications/{id}/lesson", http.StatusOK, func(ctx context.Context, actor string, in *withBody[LessonBody]) (Application, error) {
		return lesson(ctx, actor, in.Target, in.Body.Lesson)
	})

	post(api, "advance-step", "/applications/{id}/steps:advance", versioned(s.Advance, reload))
	setCurrent := with(s.SetCurrent, reload)
	post(api, "set-current-step", "/applications/{id}/steps:set-current", func(ctx context.Context, actor string, in *withBody[SetStepBody]) (Application, error) {
		return setCurrent(ctx, actor, in.Target, in.Body.StepID)
	})
	reorder := with(s.ReorderSteps, reload)
	post(api, "reorder-steps", "/applications/{id}/steps:reorder", func(ctx context.Context, actor string, in *withBody[ReorderBody]) (Application, error) {
		return reorder(ctx, actor, in.Target, in.Body.StepIDs)
	})
	addStep := with(func(ctx context.Context, actor, id string, v int64, b NewStepBody) (service.Application, error) {
		return s.AddStep(ctx, actor, id, v, b.Label, b.Phase)
	}, reload)
	post(api, "add-step", "/applications/{id}/steps", func(ctx context.Context, actor string, in *withBody[NewStepBody]) (Application, error) {
		return addStep(ctx, actor, in.Target, in.Body)
	})
	removeStep, restoreStep := with(s.RemoveStep, reload), with(s.RestoreStep, reload)
	command(api, "remove-step", http.MethodDelete, "/applications/{id}/steps/{step_id}", http.StatusOK, func(ctx context.Context, actor string, in *stepInput) (Application, error) {
		return removeStep(ctx, actor, in.Target, in.StepID)
	})
	post(api, "restore-step", "/applications/{id}/steps/{step_id}:restore", func(ctx context.Context, actor string, in *stepInput) (Application, error) {
		return restoreStep(ctx, actor, in.Target, in.StepID)
	})

	registerRecords(api, c.DB, s)

	command(api, "add-notification", http.MethodPost, "/notifications", http.StatusCreated, func(ctx context.Context, actor string, in *struct{ Body NewNotificationBody }) (Notification, error) {
		n, err := s.Notify(ctx, actor, in.Body.Body, in.Body.Ref)
		if err != nil {
			return Notification{}, err
		}
		return notification(n), nil
	})
	post(api, "read-notification", "/notifications/{id}:read", versioned(s.ReadNotification, plain(notification)))
	post(api, "unread-notification", "/notifications/{id}:unread", versioned(s.UnreadNotification, plain(notification)))
}

type stepInput struct {
	Target
	StepID string `path:"step_id"`
}

// Child addresses a note or document under its application; If-Match is its own version.
type Child struct {
	Target
	ChildID string `path:"child_id"`
}

type childBody[T any] struct {
	Child
	Body T
}

type newChild[T any] struct {
	ID   string `path:"id"`
	Body T
}

func registerRecords(api huma.API, db *sql.DB, s *service.Service) {
	// owned checks that the child belongs to the application in the path (it never moves)
	// and returns the expected version.
	owned := func(ctx context.Context, in Child, owner func(context.Context, string) (string, error)) (int64, error) {
		v, err := in.version()
		if err != nil {
			return 0, err
		}
		app, err := owner(ctx, in.ChildID)
		if errors.Is(err, sql.ErrNoRows) || err == nil && app != in.ID {
			return 0, huma.Error404NotFound("the application has no such record")
		}
		return v, err
	}
	noteOwner := func(ctx context.Context, id string) (string, error) {
		n, err := store.New(db).GetNote(ctx, id)
		return n.ApplicationID, err
	}
	documentOwner := func(ctx context.Context, id string) (string, error) {
		d, err := store.New(db).GetDocument(ctx, id)
		return d.ApplicationID, err
	}

	command(api, "add-note", http.MethodPost, "/applications/{id}/notes", http.StatusCreated, func(ctx context.Context, actor string, in *newChild[TextBody]) (Note, error) {
		n, err := s.AddNote(ctx, actor, in.ID, in.Body.Body)
		if err != nil {
			return Note{}, err
		}
		return note(n), nil
	})
	command(api, "update-note", http.MethodPatch, "/applications/{id}/notes/{child_id}", http.StatusOK, func(ctx context.Context, actor string, in *childBody[TextBody]) (Note, error) {
		v, err := owned(ctx, in.Child, noteOwner)
		if err != nil {
			return Note{}, err
		}
		n, err := s.UpdateNote(ctx, actor, in.ChildID, v, in.Body.Body)
		if err != nil {
			return Note{}, err
		}
		return note(n), nil
	})
	noteCommand := func(id, method, suffix string, run func(context.Context, string, string, int64) (store.Note, error)) {
		command(api, id, method, "/applications/{id}/notes/{child_id}"+suffix, http.StatusOK, func(ctx context.Context, actor string, in *Child) (Note, error) {
			v, err := owned(ctx, *in, noteOwner)
			if err != nil {
				return Note{}, err
			}
			n, err := run(ctx, actor, in.ChildID, v)
			if err != nil {
				return Note{}, err
			}
			return note(n), nil
		})
	}
	noteCommand("delete-note", http.MethodDelete, "", s.DeleteNote)
	noteCommand("restore-note", http.MethodPost, ":restore", s.RestoreNote)

	command(api, "add-document", http.MethodPost, "/applications/{id}/documents", http.StatusCreated, func(ctx context.Context, actor string, in *newChild[DocumentBody]) (Document, error) {
		d, err := s.AddDocument(ctx, actor, in.ID, in.Body.input())
		if err != nil {
			return Document{}, err
		}
		return document(d), nil
	})
	command(api, "update-document", http.MethodPut, "/applications/{id}/documents/{child_id}", http.StatusOK, func(ctx context.Context, actor string, in *childBody[DocumentBody]) (Document, error) {
		v, err := owned(ctx, in.Child, documentOwner)
		if err != nil {
			return Document{}, err
		}
		d, err := s.UpdateDocument(ctx, actor, in.ChildID, v, in.Body.input())
		if err != nil {
			return Document{}, err
		}
		return document(d), nil
	})
	documentCommand := func(id, method, suffix string, run func(context.Context, string, string, int64) (store.Document, error)) {
		command(api, id, method, "/applications/{id}/documents/{child_id}"+suffix, http.StatusOK, func(ctx context.Context, actor string, in *Child) (Document, error) {
			v, err := owned(ctx, *in, documentOwner)
			if err != nil {
				return Document{}, err
			}
			d, err := run(ctx, actor, in.ChildID, v)
			if err != nil {
				return Document{}, err
			}
			return document(d), nil
		})
	}
	documentCommand("delete-document", http.MethodDelete, "", s.DeleteDocument)
	documentCommand("restore-document", http.MethodPost, ":restore", s.RestoreDocument)
}
