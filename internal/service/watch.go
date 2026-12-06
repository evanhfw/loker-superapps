package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"loker/internal/store"
)

const (
	statusPending   = "pending"
	statusDone      = "done"
	statusSkipped   = "skipped"
	statusConverted = "converted"
)

// NewWatch is the input of AddWatch. Company and Role are required; leave unknown fields empty.
type NewWatch struct {
	JobID, Company, Role, URL, Type, Location, SalaryText string
	Deadline, DeadlineNote, HowToApply, WhyFit, Gap       string
	Flow                                                  string          // selection steps, comma separated
	Gates                                                 json.RawMessage // any JSON
}

// AddWatch adds a pending watch item. DeleteWatch undoes it.
func (s *Service) AddWatch(ctx context.Context, actor string, in NewWatch) (store.WatchItem, error) {
	var out store.WatchItem
	company, role := strings.TrimSpace(in.Company), strings.TrimSpace(in.Role)
	if company == "" || role == "" {
		return out, invalid("company and role are required")
	}
	if len(in.Gates) > 0 && !json.Valid(in.Gates) {
		return out, invalid("gates is not valid JSON")
	}
	var flow string
	if f := strings.TrimSpace(in.Flow); f != "" {
		b, err := json.Marshal(f)
		if err != nil {
			return out, err
		}
		flow = string(b)
	}
	err := s.run(ctx, actor, func(u *unit) error {
		if in.JobID != "" {
			job, err := load(u, u.q.GetJob, "job", in.JobID)
			if err != nil {
				return err
			}
			if job.DeletedAt.Valid {
				return refused(ErrNotFound, "job:%s not found", in.JobID)
			}
		}
		var err error
		out, err = u.createWatch(store.CreateWatchItemParams{
			JobID: text(in.JobID), Company: company, Role: role, Url: trimmed(in.URL), Type: trimmed(in.Type),
			Location: trimmed(in.Location), SalaryText: trimmed(in.SalaryText), Deadline: trimmed(in.Deadline),
			DeadlineNote: trimmed(in.DeadlineNote), Gates: text(string(in.Gates)), HowToApply: trimmed(in.HowToApply),
			Flow: text(flow), WhyFit: trimmed(in.WhyFit), Gap: trimmed(in.Gap),
		})
		return err
	})
	return out, err
}

func (u *unit) createWatch(p store.CreateWatchItemParams) (store.WatchItem, error) {
	p.ID = store.NewID()
	w, err := u.q.CreateWatchItem(u.ctx, p)
	if err != nil {
		return w, err
	}
	u.change.Watchlist = true
	return w, u.event("watch.added", "watch:"+w.ID, nil)
}

func (u *unit) saveWatch(w store.WatchItem, kind string, data payload) (store.WatchItem, error) {
	w, err := u.q.SaveWatchItem(u.ctx, store.SaveWatchItemParams{
		ID: w.ID, Status: w.Status, StatusNote: w.StatusNote, SnoozeUntil: w.SnoozeUntil, DeletedAt: w.DeletedAt,
	})
	if err != nil {
		return w, err
	}
	u.change.Watchlist = true
	return w, u.event(kind, "watch:"+w.ID, data)
}

func (u *unit) watch(id string, version int64, restoring bool) (store.WatchItem, error) {
	w, err := load(u, u.q.GetWatchItem, "watch", id)
	if err != nil {
		return w, err
	}
	return w, check("watch:"+id, w.DeletedAt, restoring, w.Version, version)
}

// editWatch runs one command on a watch item: edit changes it and returns the event payload.
func (s *Service) editWatch(ctx context.Context, actor, id string, version int64, restoring bool, kind string,
	edit func(*unit, *store.WatchItem) (payload, error)) (store.WatchItem, error) {
	var out store.WatchItem
	err := s.run(ctx, actor, func(u *unit) error {
		w, err := u.watch(id, version, restoring)
		if err != nil {
			return err
		}
		data, err := edit(u, &w)
		if err != nil {
			return err
		}
		out, err = u.saveWatch(w, kind, data)
		return err
	})
	return out, err
}

// DeleteWatch soft-deletes an item that is not an application.
func (s *Service) DeleteWatch(ctx context.Context, actor, id string, version int64) (store.WatchItem, error) {
	return s.editWatch(ctx, actor, id, version, false, "watch.deleted", func(u *unit, w *store.WatchItem) (payload, error) {
		if w.Status == statusConverted {
			return nil, badMove("the item is an application; undo the conversion first")
		}
		w.DeletedAt = text(u.now)
		return nil, nil
	})
}

// RestoreWatch undoes DeleteWatch.
func (s *Service) RestoreWatch(ctx context.Context, actor, id string, version int64) (store.WatchItem, error) {
	return s.editWatch(ctx, actor, id, version, true, "watch.restored", func(_ *unit, w *store.WatchItem) (payload, error) {
		w.DeletedAt = sql.NullString{}
		return nil, nil
	})
}

type closedPayload struct {
	PrevNote   string `json:"prev_note"`
	PrevSnooze string `json:"prev_snooze"`
	Note       string `json:"note,omitempty"`
}

func (s *Service) closeWatch(ctx context.Context, actor, id string, version int64, status, note string) (store.WatchItem, error) {
	return s.editWatch(ctx, actor, id, version, false, "watch."+status, func(_ *unit, w *store.WatchItem) (payload, error) {
		if w.Status != statusPending {
			return nil, badMove("only a pending item can be marked %s; this one is %s", status, w.Status)
		}
		data := payload{"prev_note": w.StatusNote.String, "prev_snooze": w.SnoozeUntil.String}
		if n := strings.TrimSpace(note); n != "" {
			w.StatusNote, data["note"] = text(n), n
		}
		w.Status, w.SnoozeUntil = status, sql.NullString{}
		return data, nil
	})
}

// DoneWatch marks a pending item done. ReopenWatch undoes it.
func (s *Service) DoneWatch(ctx context.Context, actor, id string, version int64, note string) (store.WatchItem, error) {
	return s.closeWatch(ctx, actor, id, version, statusDone, note)
}

// SkipWatch marks a pending item skipped. ReopenWatch undoes it.
func (s *Service) SkipWatch(ctx context.Context, actor, id string, version int64, note string) (store.WatchItem, error) {
	return s.closeWatch(ctx, actor, id, version, statusSkipped, note)
}

// ReopenWatch makes a done or skipped item pending again, with the note and snooze
// it had before. An item closed outside the app keeps its note.
func (s *Service) ReopenWatch(ctx context.Context, actor, id string, version int64) (store.WatchItem, error) {
	return s.editWatch(ctx, actor, id, version, false, "watch.reopened", func(u *unit, w *store.WatchItem) (payload, error) {
		if w.Status != statusDone && w.Status != statusSkipped {
			return nil, badMove("only a done or skipped item can be reopened; this one is %s", w.Status)
		}
		var prev closedPayload
		found, err := lastEvent(u, "watch."+w.Status, "watch:"+w.ID, &prev, nil)
		if err != nil {
			return nil, err
		}
		was := w.Status
		if found {
			w.StatusNote, w.SnoozeUntil = text(prev.PrevNote), text(prev.PrevSnooze)
		}
		w.Status = statusPending
		return payload{"was": was}, nil
	})
}

// SnoozeWatch hides a pending item from reminders until the date (YYYY-MM-DD, after
// today in server local time). UnsnoozeWatch undoes it.
func (s *Service) SnoozeWatch(ctx context.Context, actor, id string, version int64, until string) (store.WatchItem, error) {
	if _, err := time.Parse(time.DateOnly, until); err != nil || until <= s.now().Format(time.DateOnly) {
		return store.WatchItem{}, invalid("until must be a date (YYYY-MM-DD) after today")
	}
	return s.editWatch(ctx, actor, id, version, false, "watch.snoozed", func(_ *unit, w *store.WatchItem) (payload, error) {
		if w.Status != statusPending {
			return nil, badMove("only a pending item can be snoozed; this one is %s", w.Status)
		}
		w.SnoozeUntil = text(until)
		return payload{"until": until}, nil
	})
}

// UnsnoozeWatch clears the snooze.
func (s *Service) UnsnoozeWatch(ctx context.Context, actor, id string, version int64) (store.WatchItem, error) {
	return s.editWatch(ctx, actor, id, version, false, "watch.unsnoozed", func(_ *unit, w *store.WatchItem) (payload, error) {
		if !w.SnoozeUntil.Valid {
			return nil, badMove("the item is not snoozed")
		}
		was := w.SnoozeUntil.String
		w.SnoozeUntil = sql.NullString{}
		return payload{"was": was}, nil
	})
}

// Converted is the result of ConvertWatch and UnconvertWatch.
type Converted struct {
	Watch       store.WatchItem
	Application Application
}

// ConvertWatch turns a pending item into an application in preparing, with steps
// taken from its flow. UnconvertWatch undoes it.
func (s *Service) ConvertWatch(ctx context.Context, actor, id string, version int64) (Converted, error) {
	var out Converted
	err := s.run(ctx, actor, func(u *unit) error {
		w, err := u.watch(id, version, false)
		if err != nil {
			return err
		}
		if w.Status != statusPending {
			return badMove("only a pending item can become an application; this one is %s", w.Status)
		}
		// The importer's key, so a re-import of the mirrored JSON does not duplicate the
		// application. Left empty if another one holds it.
		key := text(w.Company + "|" + w.Role)
		if _, err := u.q.GetApplicationByLegacyKey(u.ctx, key); err == nil {
			key = sql.NullString{}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		app, err := u.q.CreateApplication(u.ctx, store.CreateApplicationParams{
			ID: store.NewID(), LegacyKey: key, Company: w.Company, Role: w.Role, Url: w.Url, WatchID: text(w.ID), JobID: w.JobID,
		})
		if err != nil {
			return err
		}
		out.Application = Application{app, []store.Step{}}
		for i, st := range FlowToSteps(flowText(w.Flow.String)) {
			row, err := u.q.CreateStep(u.ctx, store.CreateStepParams{
				ID: store.NewID(), ApplicationID: app.ID, Ord: int64(i + 1), Label: st.Label, Phase: st.Phase,
			})
			if err != nil {
				return err
			}
			out.Application.Steps = append(out.Application.Steps, row)
		}
		u.change.Applications = true
		prevSnooze := w.SnoozeUntil.String
		w.Status, w.SnoozeUntil = statusConverted, sql.NullString{}
		out.Watch, err = u.saveWatch(w, "watch.converted", payload{"application_id": app.ID, "prev_snooze": prevSnooze})
		return err
	})
	return out, err
}

// UnconvertWatch removes the application made by ConvertWatch and makes the item
// pending again. It is refused once the application was sent, archived, or got
// notes or documents.
func (s *Service) UnconvertWatch(ctx context.Context, actor, id string, version int64) (Converted, error) {
	var out Converted
	err := s.run(ctx, actor, func(u *unit) error {
		w, err := u.watch(id, version, false)
		if err != nil {
			return err
		}
		if w.Status != statusConverted {
			return badMove("the item is not converted")
		}
		var prev struct {
			closedPayload
			ApplicationID string `json:"application_id"`
		}
		if _, err := lastEvent(u, "watch.converted", "watch:"+w.ID, &prev, nil); err != nil {
			return err
		}
		app, err := u.q.FindApplicationForWatch(u.ctx, text(w.ID))
		if errors.Is(err, sql.ErrNoRows) {
			return badMove("the item has no application")
		} else if err != nil {
			return err
		}
		notes, err := u.q.ListNotes(u.ctx, app.ID)
		if err != nil {
			return err
		}
		docs, err := u.q.ListDocuments(u.ctx, app.ID)
		if err != nil {
			return err
		}
		if app.CurrentStepID.Valid || app.ArchivedAt.Valid || app.Lesson.Valid || len(notes)+len(docs) > 0 {
			return badMove("the application has progress, notes or documents; archive it instead")
		}
		steps, err := u.q.ListSteps(u.ctx, app.ID)
		if err != nil {
			return err
		}
		for _, st := range steps {
			st.DeletedAt = text(u.now)
			if _, err := u.saveStep(st); err != nil {
				return err
			}
		}
		app.DeletedAt, app.LegacyKey = text(u.now), sql.NullString{} // free the key for a new conversion
		if app, err = u.saveApp(app); err != nil {
			return err
		}
		out.Application = Application{app, []store.Step{}}
		w.Status, w.SnoozeUntil = statusPending, text(prev.PrevSnooze)
		out.Watch, err = u.saveWatch(w, "watch.unconverted", payload{"application_id": app.ID})
		return err
	})
	return out, err
}

// flowText reads watch_items.flow: a JSON string, or a list of step names.
func flowText(raw string) string {
	var s string
	if json.Unmarshal([]byte(raw), &s) == nil {
		return s
	}
	var list []string
	if json.Unmarshal([]byte(raw), &list) == nil {
		return strings.Join(list, ",")
	}
	return ""
}
