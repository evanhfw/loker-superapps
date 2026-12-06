package service

// Step rules, ported from goStep and moveToPhase in web/index.html. Invariants:
// along ord the phase never goes backwards; the phase of an application is that of
// its current step (preparing without one); exactly the steps before the current one
// are done. Every command bumps the application version, which is the version callers
// pass, and the version of each step row it changes.

import (
	"context"
	"database/sql"
	"slices"
	"strings"

	"loker/internal/store"
)

// Application is an application with its live steps in order.
type Application struct {
	store.Application
	Steps []store.Step
}

// Phase is the phase of the current step.
func (a Application) Phase() string {
	if i := a.current(); i >= 0 {
		return a.Steps[i].Phase
	}
	return PhasePreparing
}

// current is the index of the current step, -1 in preparing.
func (a Application) current() int { return a.index(a.CurrentStepID.String) }

func (a Application) index(stepID string) int {
	return slices.IndexFunc(a.Steps, func(s store.Step) bool { return s.ID == stepID })
}

// after is where a new step of phase goes: behind the last step of that phase or an earlier one.
func (a Application) after(phase string) int {
	at := 0
	for k, s := range a.Steps {
		if phaseIndex(s.Phase) <= phaseIndex(phase) {
			at = k + 1
		}
	}
	return at
}

func ordered(steps []store.Step) bool {
	return slices.IsSortedFunc(steps, func(a, b store.Step) int { return phaseIndex(a.Phase) - phaseIndex(b.Phase) })
}

func (u *unit) app(id string, version int64) (Application, error) {
	var a Application
	row, err := load(u, u.q.GetApplication, "app", id)
	if err != nil {
		return a, err
	}
	if err := check("app:"+id, row.DeletedAt, false, row.Version, version); err != nil {
		return a, err
	}
	a.Application = row
	a.Steps, err = u.q.ListSteps(u.ctx, id)
	return a, err
}

func (u *unit) saveApp(a store.Application) (store.Application, error) {
	u.change.Applications = true
	return u.q.SaveApplication(u.ctx, store.SaveApplicationParams{
		ID: a.ID, LegacyKey: a.LegacyKey, CurrentStepID: a.CurrentStepID, ArchivedAt: a.ArchivedAt, Lesson: a.Lesson, DeletedAt: a.DeletedAt,
	})
}

func (u *unit) saveStep(s store.Step) (store.Step, error) {
	u.change.Applications = true
	return u.q.SaveStep(u.ctx, store.SaveStepParams{ID: s.ID, Ord: s.Ord, DoneAt: s.DoneAt, DeletedAt: s.DeletedAt})
}

// insert creates a step at position at of a.Steps; settle assigns the final ord.
func (u *unit) insert(a *Application, at int, label, phase string) (string, error) {
	s, err := u.q.CreateStep(u.ctx, store.CreateStepParams{ID: store.NewID(), ApplicationID: a.ID, Ord: int64(at + 1), Label: label, Phase: phase})
	if err != nil {
		return "", err
	}
	a.Steps = slices.Insert(a.Steps, at, s)
	return s.ID, nil
}

// settle renumbers the steps, marks those before the current one done, and writes the changed rows.
func (u *unit) settle(a *Application) error {
	current := a.current()
	for i, s := range a.Steps {
		next := s
		next.Ord = int64(i + 1)
		switch {
		case i >= current:
			next.DoneAt = sql.NullString{}
		case !next.DoneAt.Valid:
			next.DoneAt = text(u.now)
		}
		if next == s {
			continue
		}
		saved, err := u.saveStep(next)
		if err != nil {
			return err
		}
		a.Steps[i] = saved
	}
	return nil
}

// editSteps runs one command on an application. edit changes a and returns the event
// payload; a nil payload means there was nothing to do, so nothing is written.
func (s *Service) editSteps(ctx context.Context, actor, id string, version int64, kind string,
	edit func(*unit, *Application) (payload, error)) (Application, error) {
	var out Application
	err := s.run(ctx, actor, func(u *unit) error {
		a, err := u.app(id, version)
		if err != nil {
			return err
		}
		if a.ArchivedAt.Valid {
			return badMove("the application is archived")
		}
		from, prev := a.Phase(), a.CurrentStepID.String
		data, err := edit(u, &a)
		if err != nil || data == nil {
			out = a
			return err
		}
		if err := u.settle(&a); err != nil {
			return err
		}
		data["phase_from"], data["phase_to"] = from, a.Phase()
		data["prev_current"], data["new_current"] = prev, a.CurrentStepID.String
		if a.Application, err = u.saveApp(a.Application); err != nil {
			return err
		}
		out = a
		return u.event(kind, "app:"+a.ID, data)
	})
	if err != nil {
		return Application{}, err
	}
	return out, nil
}

// Advance moves to the next step. Without any steps it inserts a generic one for the
// next phase.
func (s *Service) Advance(ctx context.Context, actor, appID string, version int64) (Application, error) {
	return s.editSteps(ctx, actor, appID, version, "application.step_advanced", func(u *unit, a *Application) (payload, error) {
		next := a.current() + 1
		if len(a.Steps) == 0 {
			id, err := u.insert(a, 0, phaseLabels[PhaseApplied], PhaseApplied)
			a.CurrentStepID = text(id)
			return payload{}, err
		}
		if next >= len(a.Steps) {
			return nil, badMove("there is no next step; add one first")
		}
		a.CurrentStepID = text(a.Steps[next].ID)
		return payload{}, nil
	})
}

// SetCurrent makes any step the current one, also an earlier one (a correction).
// MoveToPhase with preparing goes back before the first step.
func (s *Service) SetCurrent(ctx context.Context, actor, appID string, version int64, stepID string) (Application, error) {
	return s.editSteps(ctx, actor, appID, version, "application.step_set", func(_ *unit, a *Application) (payload, error) {
		if a.index(stepID) < 0 {
			return nil, refused(ErrNotFound, "the application has no step %q", stepID)
		}
		if a.CurrentStepID.String == stepID {
			return nil, nil
		}
		a.CurrentStepID = text(stepID)
		return payload{}, nil
	})
}

// MoveToPhase is a drag on the board. Preparing resets the progress and keeps the
// steps. Any other phase makes its first step current, inserting a generic one if
// the application has none there.
func (s *Service) MoveToPhase(ctx context.Context, actor, appID string, version int64, phase string) (Application, error) {
	if phaseIndex(phase) < 0 {
		return Application{}, invalid("unknown phase %q", phase)
	}
	return s.editSteps(ctx, actor, appID, version, "application.phase_moved", func(u *unit, a *Application) (payload, error) {
		if a.Phase() == phase {
			return nil, nil
		}
		return payload{}, u.moveTo(a, phase)
	})
}

func (u *unit) moveTo(a *Application, phase string) error {
	if phase == PhasePreparing {
		a.CurrentStepID = sql.NullString{}
		return nil
	}
	i := slices.IndexFunc(a.Steps, func(s store.Step) bool { return s.Phase == phase })
	if i >= 0 {
		a.CurrentStepID = text(a.Steps[i].ID)
		return nil
	}
	id, err := u.insert(a, a.after(phase), phaseLabels[phase], phase)
	a.CurrentStepID = text(id)
	return err
}

// MarkSent records that Evan sent the application himself: from preparing to the
// first step. MoveToPhase with preparing undoes it.
func (s *Service) MarkSent(ctx context.Context, actor, appID string, version int64) (Application, error) {
	return s.editSteps(ctx, actor, appID, version, "application.marked_sent", func(u *unit, a *Application) (payload, error) {
		if a.CurrentStepID.Valid {
			return nil, badMove("the application was already sent")
		}
		if len(a.Steps) == 0 {
			return payload{}, u.moveTo(a, PhaseApplied)
		}
		a.CurrentStepID = text(a.Steps[0].ID)
		return payload{}, nil
	})
}

// AddStep inserts a step in phase order. RemoveStep undoes it.
func (s *Service) AddStep(ctx context.Context, actor, appID string, version int64, label, phase string) (Application, error) {
	label = strings.TrimSpace(label)
	if label == "" || phaseIndex(phase) <= 0 {
		return Application{}, invalid("a step needs a label and a phase: applied, test, interview or offer")
	}
	return s.editSteps(ctx, actor, appID, version, "application.step_added", func(u *unit, a *Application) (payload, error) {
		id, err := u.insert(a, a.after(phase), label, phase)
		return payload{"step_id": id, "label": label}, err
	})
}

type removedStep struct {
	StepID      string `json:"step_id"`
	Index       int    `json:"index"`
	PrevCurrent string `json:"prev_current"`
	NewCurrent  string `json:"new_current"`
}

// RemoveStep soft-deletes a step. Removing the current one makes the following step
// current, or the preceding one if it was last. RestoreStep undoes it.
func (s *Service) RemoveStep(ctx context.Context, actor, appID string, version int64, stepID string) (Application, error) {
	return s.editSteps(ctx, actor, appID, version, "application.step_removed", func(u *unit, a *Application) (payload, error) {
		i := a.index(stepID)
		if i < 0 {
			return nil, refused(ErrNotFound, "the application has no step %q", stepID)
		}
		gone := a.Steps[i]
		a.Steps = slices.Delete(a.Steps, i, i+1)
		if a.CurrentStepID.String == stepID {
			a.CurrentStepID = sql.NullString{}
			if len(a.Steps) > 0 {
				a.CurrentStepID = text(a.Steps[min(i, len(a.Steps)-1)].ID)
			}
		}
		gone.DeletedAt = text(u.now)
		if _, err := u.saveStep(gone); err != nil {
			return nil, err
		}
		return payload{"step_id": stepID, "label": gone.Label, "index": i}, nil
	})
}

// RestoreStep brings a removed step back to its place. If removing it moved the
// current step and nothing moved it since, that is undone too.
func (s *Service) RestoreStep(ctx context.Context, actor, appID string, version int64, stepID string) (Application, error) {
	return s.editSteps(ctx, actor, appID, version, "application.step_restored", func(u *unit, a *Application) (payload, error) {
		gone, err := load(u, u.q.GetStep, "step", stepID)
		if err != nil {
			return nil, err
		}
		if gone.ApplicationID != a.ID {
			return nil, refused(ErrNotFound, "the application has no step %q", stepID)
		}
		if !gone.DeletedAt.Valid {
			return nil, badMove("the step is not removed")
		}
		var was removedStep
		found, err := lastEvent(u, "application.step_removed", "app:"+a.ID, &was, func(r removedStep) bool { return r.StepID == stepID })
		if err != nil {
			return nil, err
		}
		gone.DeletedAt = sql.NullString{}
		at := a.after(gone.Phase)
		if found && was.Index <= len(a.Steps) && ordered(slices.Insert(slices.Clone(a.Steps), was.Index, gone)) {
			at = was.Index
		}
		// settle only writes rows that differ from what it is given, so store the revival first.
		if gone, err = u.saveStep(gone); err != nil {
			return nil, err
		}
		a.Steps = slices.Insert(a.Steps, at, gone)
		if found && a.CurrentStepID.String == was.NewCurrent && (was.PrevCurrent == "" || a.index(was.PrevCurrent) >= 0) {
			a.CurrentStepID = text(was.PrevCurrent)
		}
		return payload{"step_id": stepID}, nil
	})
}

// ReorderSteps puts the steps in the order of stepIDs, which must name each live
// step once. An order in which the phase goes backwards is refused.
func (s *Service) ReorderSteps(ctx context.Context, actor, appID string, version int64, stepIDs []string) (Application, error) {
	return s.editSteps(ctx, actor, appID, version, "application.steps_reordered", func(_ *unit, a *Application) (payload, error) {
		if len(stepIDs) != len(a.Steps) {
			return nil, invalid("list every step exactly once")
		}
		next := make([]store.Step, 0, len(a.Steps))
		before := make([]string, 0, len(a.Steps))
		for _, st := range a.Steps {
			before = append(before, st.ID)
		}
		for k, id := range stepIDs {
			i := a.index(id)
			if i < 0 || slices.Contains(stepIDs[:k], id) {
				return nil, invalid("list every step exactly once")
			}
			next = append(next, a.Steps[i])
		}
		if !ordered(next) {
			return nil, badMove("the phase cannot go backwards along the steps")
		}
		if slices.Equal(before, stepIDs) {
			return nil, nil
		}
		a.Steps = next
		return payload{"prev_order": before}, nil
	})
}

// editApp runs a command that changes only the application row, archived or not.
func (s *Service) editApp(ctx context.Context, actor, id string, version int64, kind string,
	edit func(*unit, *Application) (payload, error)) (Application, error) {
	var out Application
	err := s.run(ctx, actor, func(u *unit) error {
		a, err := u.app(id, version)
		if err != nil {
			return err
		}
		data, err := edit(u, &a)
		if err != nil {
			return err
		}
		if a.Application, err = u.saveApp(a.Application); err != nil {
			return err
		}
		out = a
		return u.event(kind, "app:"+a.ID, data)
	})
	if err != nil {
		return Application{}, err
	}
	return out, nil
}

// Archive moves an application to the lesson archive. Unarchive undoes it.
func (s *Service) Archive(ctx context.Context, actor, appID string, version int64) (Application, error) {
	return s.editApp(ctx, actor, appID, version, "application.archived", func(u *unit, a *Application) (payload, error) {
		if a.ArchivedAt.Valid {
			return nil, badMove("the application is already archived")
		}
		a.ArchivedAt = text(u.now)
		return payload{"phase": a.Phase()}, nil
	})
}

// Unarchive puts an archived application back on the board.
func (s *Service) Unarchive(ctx context.Context, actor, appID string, version int64) (Application, error) {
	return s.editApp(ctx, actor, appID, version, "application.unarchived", func(_ *unit, a *Application) (payload, error) {
		if !a.ArchivedAt.Valid {
			return nil, badMove("the application is not archived")
		}
		a.ArchivedAt = sql.NullString{}
		return nil, nil
	})
}

// SetLesson stores what was learned; empty clears it.
func (s *Service) SetLesson(ctx context.Context, actor, appID string, version int64, lesson string) (Application, error) {
	return s.editApp(ctx, actor, appID, version, "application.lesson_saved", func(_ *unit, a *Application) (payload, error) {
		prev := a.Lesson.String
		a.Lesson = trimmed(lesson)
		return payload{"prev_lesson": prev}, nil
	})
}
