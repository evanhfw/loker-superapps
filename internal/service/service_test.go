package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"loker/internal/store"
)

var ctx = context.Background()

func setup(t *testing.T) (*Service, *sql.DB) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return New(db), db
}

func must[T any](t *testing.T) func(T, error) T {
	return func(v T, err error) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

func refuses(t *testing.T, err error, want *Error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Errorf("error %v, want %s", err, want.Type)
	}
}

// show renders steps as "label/phase", done ones with +, the current one with *.
func show(a Application) string {
	var out []string
	for i, s := range a.Steps {
		mark := ""
		if s.DoneAt.Valid {
			mark = "+"
		}
		if s.ID == a.CurrentStepID.String {
			mark += "*"
		}
		if s.Ord != int64(i+1) {
			mark += "!ord"
		}
		out = append(out, s.Label+"/"+s.Phase+mark)
	}
	return a.Phase() + ": " + strings.Join(out, ", ")
}

func is(t *testing.T, a Application, want string) {
	t.Helper()
	if got := show(a); got != want {
		t.Errorf("\n got %s\nwant %s", got, want)
	}
}

func TestFlowToSteps(t *testing.T) {
	got := fmt.Sprint(FlowToSteps("seleksi administrasi, tes online, wawancara HR, tes tertulis, , pemeriksaan kesehatan"))
	want := "[{Seleksi administrasi applied} {Tes online test} {Wawancara HR interview} {Tes tertulis interview} {Pemeriksaan kesehatan offer}]"
	if got != want {
		t.Error(got)
	}
}

func TestConvertAndSteps(t *testing.T) {
	s, db := setup(t)
	var changes []Change
	s.OnCommit(func(c Change) { changes = append(changes, c) })
	events, cancel := s.Bus().Subscribe(100)
	defer cancel()
	w := must[store.WatchItem](t)(s.AddWatch(ctx, "hermes", NewWatch{Company: "Acme", Role: "MT", Flow: "administrasi, tes online, wawancara"}))
	w = must[store.WatchItem](t)(s.SnoozeWatch(ctx, "evan", w.ID, w.Version, "2999-01-01"))
	c := must[Converted](t)(s.ConvertWatch(ctx, "evan", w.ID, w.Version))
	is(t, c.Application, "preparing: Administrasi/applied, Tes online/test, Wawancara/interview")
	if c.Watch.Status != "converted" || c.Application.LegacyKey.String != "Acme|MT" || c.Application.Version != 2 {
		t.Errorf("converted %+v", c)
	}
	// Undo and redo.
	u := must[Converted](t)(s.UnconvertWatch(ctx, "evan", w.ID, c.Watch.Version))
	if u.Watch.Status != "pending" || u.Watch.SnoozeUntil.String != "2999-01-01" || !u.Application.DeletedAt.Valid {
		t.Errorf("unconverted %+v", u)
	}
	c = must[Converted](t)(s.ConvertWatch(ctx, "evan", w.ID, u.Watch.Version))
	a := c.Application

	step := must[Application]
	a = step(t)(s.MarkSent(ctx, "evan", a.ID, a.Version))
	is(t, a, "applied: Administrasi/applied*, Tes online/test, Wawancara/interview")
	_, err := s.MarkSent(ctx, "evan", a.ID, a.Version)
	refuses(t, err, ErrInvalidTransition)
	_, err = s.UnconvertWatch(ctx, "evan", w.ID, c.Watch.Version)
	refuses(t, err, ErrInvalidTransition)
	a = step(t)(s.Advance(ctx, "evan", a.ID, a.Version))
	is(t, a, "test: Administrasi/applied+, Tes online/test*, Wawancara/interview")

	// Reorder may not make the phase go backwards.
	ids := []string{a.Steps[1].ID, a.Steps[0].ID, a.Steps[2].ID}
	_, err = s.ReorderSteps(ctx, "evan", a.ID, a.Version, ids)
	refuses(t, err, ErrInvalidTransition)
	_, err = s.ReorderSteps(ctx, "evan", a.ID, a.Version, []string{ids[0], ids[0], ids[2]})
	refuses(t, err, ErrInvalidInput)

	a = step(t)(s.AddStep(ctx, "evan", a.ID, a.Version, "Psikotes", "test"))
	is(t, a, "test: Administrasi/applied+, Tes online/test*, Psikotes/test, Wawancara/interview")
	a = step(t)(s.ReorderSteps(ctx, "evan", a.ID, a.Version, []string{a.Steps[0].ID, a.Steps[2].ID, a.Steps[1].ID, a.Steps[3].ID}))
	is(t, a, "test: Administrasi/applied+, Psikotes/test+, Tes online/test*, Wawancara/interview")

	// Remove the current step, then undo.
	gone := a.CurrentStepID.String
	a = step(t)(s.RemoveStep(ctx, "evan", a.ID, a.Version, gone))
	is(t, a, "interview: Administrasi/applied+, Psikotes/test+, Wawancara/interview*")
	a = step(t)(s.RestoreStep(ctx, "evan", a.ID, a.Version, gone))
	is(t, a, "test: Administrasi/applied+, Psikotes/test+, Tes online/test*, Wawancara/interview")

	// A missing phase gets its step; preparing resets but keeps the steps.
	a = step(t)(s.MoveToPhase(ctx, "evan", a.ID, a.Version, "offer"))
	is(t, a, "offer: Administrasi/applied+, Psikotes/test+, Tes online/test+, Wawancara/interview+, Offer/offer*")
	_, err = s.Advance(ctx, "evan", a.ID, a.Version)
	refuses(t, err, ErrInvalidTransition)
	a = step(t)(s.MoveToPhase(ctx, "evan", a.ID, a.Version, "preparing"))
	is(t, a, "preparing: Administrasi/applied, Psikotes/test, Tes online/test, Wawancara/interview, Offer/offer")
	same := step(t)(s.MoveToPhase(ctx, "evan", a.ID, a.Version, "preparing"))
	if same.Version != a.Version {
		t.Error("a no-op must not bump the version")
	}
	a = step(t)(s.SetCurrent(ctx, "evan", a.ID, a.Version, a.Steps[3].ID))
	is(t, a, "interview: Administrasi/applied+, Psikotes/test+, Tes online/test+, Wawancara/interview*, Offer/offer")
	a = step(t)(s.Archive(ctx, "evan", a.ID, a.Version))
	_, err = s.Advance(ctx, "evan", a.ID, a.Version)
	refuses(t, err, ErrInvalidTransition)
	a = step(t)(s.Unarchive(ctx, "evan", a.ID, a.Version))

	// Version conflict: typed, mappable, and nothing written or published.
	before := len(changes)
	_, err = s.Advance(ctx, "evan", a.ID, a.Version-1)
	var conflict *VersionConflictError
	var problem *Error
	if !errors.As(err, &conflict) || conflict.Current != a.Version || !errors.As(err, &problem) || problem.Status != 412 {
		t.Errorf("conflict: %v", err)
	}
	refuses(t, err, ErrVersionConflict)
	if len(changes) != before {
		t.Error("a refused command must not publish")
	}

	n := must[store.Note](t)(s.AddNote(ctx, "hermes", a.ID, "hi"))
	n = must[store.Note](t)(s.DeleteNote(ctx, "evan", n.ID, n.Version))
	_, err = s.UpdateNote(ctx, "evan", n.ID, n.Version, "x")
	refuses(t, err, ErrNotFound)
	n = must[store.Note](t)(s.RestoreNote(ctx, "evan", n.ID, n.Version))
	d := must[store.Document](t)(s.AddDocument(ctx, "evan", a.ID, DocumentInput{Kind: "cv"}))
	d = must[store.Document](t)(s.UpdateDocument(ctx, "evan", d.ID, d.Version, DocumentInput{Kind: "cv", Status: "terbit"}))
	d = must[store.Document](t)(s.DeleteDocument(ctx, "evan", d.ID, d.Version))
	d = must[store.Document](t)(s.RestoreDocument(ctx, "evan", d.ID, d.Version))
	if n.Version != 3 || d.Version != 4 || d.Status != "terbit" {
		t.Errorf("note %+v doc %+v", n, d)
	}

	// Without steps, advancing inserts the next phase's.
	w2 := must[store.WatchItem](t)(s.AddWatch(ctx, "evan", NewWatch{Company: "B", Role: "R"}))
	b := must[Converted](t)(s.ConvertWatch(ctx, "evan", w2.ID, w2.Version)).Application
	b = step(t)(s.Advance(ctx, "evan", b.ID, b.Version))
	is(t, b, "applied: Melamar/applied*")

	var rows, untouched int
	if err := db.QueryRow(`SELECT (SELECT COUNT(*) FROM events), (SELECT COUNT(*) FROM applications WHERE version = 1)`).Scan(&rows, &untouched); err != nil {
		t.Fatal(err)
	}
	published := 0
	for _, c := range changes {
		published += len(c.Events)
	}
	if rows != published || rows != len(events) || untouched != 0 || !changes[0].Watchlist || changes[0].Applications {
		t.Errorf("events %d, published %d, bus %d, v1 apps %d", rows, published, len(events), untouched)
	}
}

func TestTriageAndWatch(t *testing.T) {
	s, db := setup(t)
	if _, err := db.Exec(`INSERT INTO jobs (id, url, title, company) VALUES ('j', 'u', 'T', 'C'), ('k', 'v', 'U', NULL)`); err != nil {
		t.Fatal(err)
	}
	triaged := must[Triaged]
	r := triaged(t)(s.Triage(ctx, "evan", "k", 1, Reject, "senior"))
	if r.Job.Triage.String != "rejected" || r.Job.TriageReason.String != "senior" || r.Watch != nil || r.Job.Version != 2 {
		t.Errorf("reject %+v", r)
	}
	_, err := s.Triage(ctx, "evan", "k", 2, Save, "")
	refuses(t, err, ErrInvalidTransition)
	_, err = s.Triage(ctx, "evan", "k", 1, Save, "")
	refuses(t, err, ErrVersionConflict)
	r = triaged(t)(s.Untriage(ctx, "evan", "k", 2))
	if r.Job.Triage.Valid || r.Job.TriageReason.Valid {
		t.Errorf("restore %+v", r.Job)
	}

	r = triaged(t)(s.Triage(ctx, "evan", "j", 1, Save, ""))
	w := *r.Watch
	if w.JobID.String != "j" || w.Role != "T" || w.Status != "pending" {
		t.Errorf("saved %+v", w)
	}
	c := must[Converted](t)(s.ConvertWatch(ctx, "evan", w.ID, w.Version))
	_, err = s.Untriage(ctx, "evan", "j", r.Job.Version)
	refuses(t, err, ErrInvalidTransition)
	w = must[Converted](t)(s.UnconvertWatch(ctx, "evan", w.ID, c.Watch.Version)).Watch

	watch := must[store.WatchItem]
	w = watch(t)(s.SnoozeWatch(ctx, "evan", w.ID, w.Version, "2999-01-01"))
	_, err = s.SnoozeWatch(ctx, "evan", w.ID, w.Version, "2000-01-01")
	refuses(t, err, ErrInvalidInput)
	w = watch(t)(s.SkipWatch(ctx, "hermes", w.ID, w.Version, "no"))
	_, err = s.DoneWatch(ctx, "evan", w.ID, w.Version, "")
	refuses(t, err, ErrInvalidTransition)
	w = watch(t)(s.ReopenWatch(ctx, "evan", w.ID, w.Version))
	if w.Status != "pending" || w.StatusNote.Valid || w.SnoozeUntil.String != "2999-01-01" {
		t.Errorf("reopened %+v", w)
	}
	w = watch(t)(s.UnsnoozeWatch(ctx, "evan", w.ID, w.Version))
	w = watch(t)(s.DoneWatch(ctx, "evan", w.ID, w.Version, ""))
	w = watch(t)(s.ReopenWatch(ctx, "evan", w.ID, w.Version))

	r = triaged(t)(s.Untriage(ctx, "evan", "j", r.Job.Version))
	if r.Watch == nil || !r.Watch.DeletedAt.Valid {
		t.Errorf("untriage kept the watch item %+v", r.Watch)
	}
	w = watch(t)(s.RestoreWatch(ctx, "evan", w.ID, r.Watch.Version))
	// Saving again finds the item and therefore does not own it.
	r = triaged(t)(s.Triage(ctx, "evan", "j", r.Job.Version, Save, ""))
	r = triaged(t)(s.Untriage(ctx, "evan", "j", r.Job.Version))
	if r.Watch != nil {
		t.Error("an existing item must survive")
	}
	watch(t)(s.DeleteWatch(ctx, "evan", w.ID, w.Version))
}

func TestIdempotencyStore(t *testing.T) {
	_, db := setup(t)
	_, ok, err := store.ReserveIdempotencyKey(ctx, db, "evan", "k", "h")
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	row, ok, err := store.ReserveIdempotencyKey(ctx, db, "evan", "k", "other")
	if err != nil || ok || row.RequestHash != "h" || row.Status.Valid {
		t.Fatal(row, ok, err)
	}
	if err := store.CompleteIdempotency(ctx, db, "evan", "k", 201, []byte("r")); err != nil {
		t.Fatal(err)
	}
	if err := store.New(db).ReleaseIdempotencyKey(ctx, store.ReleaseIdempotencyKeyParams{Actor: "evan", Key: "k"}); err != nil {
		t.Fatal(err)
	}
	row, ok, err = store.ReserveIdempotencyKey(ctx, db, "evan", "k", "h")
	if err != nil || ok || row.Status.Int64 != 201 || string(row.Response) != "r" {
		t.Fatal(row, ok, err)
	}
}
