// Package service holds all business rules (docs.md 3 and 6). Every command is one
// transaction writing data and events; after the commit the events are published on
// the bus and the OnCommit hooks run.
//
// Commands on an existing resource take the version the caller saw and fail with
// *VersionConflictError if it is stale. Refused commands return *Error.
// Reverse commands rely only on server state.
package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"loker/internal/store"
)

// Service runs commands against the database.
type Service struct {
	db    *sql.DB
	bus   Bus
	mu    sync.Mutex // one command at a time, so events publish in commit order
	hooks []func(Change)
	now   func() time.Time

	// DailyTokenLimit refuses new Hermes runs once this many tokens were used today
	// (server local time); 0 means no limit. Set it before use.
	DailyTokenLimit int64
	// Execute makes Approve queue the execution of write actions; set when a worker
	// runs tasks. Set it before use.
	Execute bool
}

// New returns a Service on a database opened by store.Open.
func New(db *sql.DB) *Service { return &Service{db: db, now: time.Now} }

// Bus is the in-memory event bus of committed events.
func (s *Service) Bus() *Bus { return &s.bus }

// OnCommit registers a hook that runs after each commit, in commit order. It runs
// inside the command: it must return quickly (signal a channel) and must not call
// a command.
func (s *Service) OnCommit(hook func(Change)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hooks = append(s.hooks, hook)
}

// unit is one command's transaction. Query only through it: the pool has one connection.
type unit struct {
	ctx    context.Context
	q      *store.Queries
	actor  string
	now    string
	change Change
}

func (s *Service) run(ctx context.Context, actor string, command func(*unit) error) error {
	if actor == "" {
		return errors.New("service: command without actor")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	u := &unit{ctx: ctx, q: store.New(tx), actor: actor, now: s.now().UTC().Format(time.RFC3339)}
	if err := command(u); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if len(u.change.Events) == 0 {
		return nil // nothing was written
	}
	for _, e := range u.change.Events {
		s.bus.Publish(e)
	}
	for _, hook := range s.hooks {
		hook(u.change)
	}
	return nil
}

type payload = map[string]any

func (u *unit) event(kind, ref string, data payload) error {
	var raw []byte
	if data != nil {
		var err error
		if raw, err = json.Marshal(data); err != nil {
			return err
		}
	}
	row, err := u.q.AppendEvent(u.ctx, store.AppendEventParams{
		ID: store.NewID(), Actor: u.actor, Type: kind, Ref: text(ref), Payload: text(string(raw)),
	})
	if err != nil {
		return err
	}
	u.change.Events = append(u.change.Events, Event{ID: row.ID, At: row.At, Actor: row.Actor, Type: row.Type, Ref: ref, Payload: raw})
	return nil
}

// lastEvent decodes into data the payload of the newest event of that type and ref
// for which match returns true; false if there is none.
func lastEvent[T any](u *unit, kind, ref string, data *T, match func(T) bool) (bool, error) {
	rows, err := u.q.ListEvents(u.ctx, store.ListEventsParams{Type: kind, Ref: ref, Lim: -1})
	if err != nil {
		return false, err
	}
	for _, r := range rows { // newest first
		var v T
		if err := json.Unmarshal([]byte(r.Payload.String), &v); err != nil {
			return false, err
		}
		if match == nil || match(v) {
			*data = v
			return true, nil
		}
	}
	return false, nil
}

// load fetches a row, turning a missing one into ErrNotFound.
func load[T any](u *unit, get func(context.Context, string) (T, error), ref, id string) (T, error) {
	row, err := get(u.ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		err = refused(ErrNotFound, "%s:%s not found", ref, id)
	}
	return row, err
}

// check refuses deleted rows (or, when restoring, live ones) and stale versions.
func check(ref string, deleted sql.NullString, restoring bool, current, expected int64) error {
	if deleted.Valid && !restoring {
		return refused(ErrNotFound, "%s not found", ref)
	}
	if current != expected {
		return &VersionConflictError{Ref: ref, Expected: expected, Current: current}
	}
	if !deleted.Valid && restoring {
		return badMove("%s is not deleted", ref)
	}
	return nil
}

func text(s string) sql.NullString { return sql.NullString{String: s, Valid: s != ""} }

func trimmed(s string) sql.NullString { return text(strings.TrimSpace(s)) }
