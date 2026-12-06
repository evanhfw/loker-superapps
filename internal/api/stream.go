package api

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"loker/internal/service"
)

const (
	// pollInterval finds events written outside the service, such as by the scanner.
	pollInterval = time.Second
	// writeTimeout drops a client that stopped reading; it reconnects with Last-Event-ID.
	writeTimeout = 10 * time.Second
	streamBatch  = 200
	// busBuffer is how many bus events may wait while a client is written to.
	busBuffer = 1024
)

// stream serves GET /api/v1/events/stream. It tails the events table in commit (rowid)
// order; for those rows the bus only wakes it up early. So a lagging subscriber loses
// none, and replay and live delivery are the same code. Bus-only events (message.delta,
// message.tool) are sent from the bus, without an id line, in their place between rows;
// a lagging or reconnecting client misses some and reads the message again.
type stream struct {
	c         Config
	heartbeat time.Duration
}

func newStream(c Config) stream { return stream{c, cmp.Or(c.Heartbeat, 15*time.Second)} }

type position struct {
	rowid int64
	id    string
}

func (s stream) head(ctx context.Context) (p position, err error) {
	err = s.c.DB.QueryRowContext(ctx, `SELECT rowid, id FROM events ORDER BY rowid DESC LIMIT 1`).Scan(&p.rowid, &p.id)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return p, err
}

// start is where the stream begins: after last, or at the newest event. reset tells
// that last is unknown, so the client has to reload.
func (s stream) start(ctx context.Context, last string) (p position, reset bool, err error) {
	if last != "" {
		p.id = last
		err = s.c.DB.QueryRowContext(ctx, `SELECT rowid FROM events WHERE id = ?`, last).Scan(&p.rowid)
		if !errors.Is(err, sql.ErrNoRows) {
			return p, false, err
		}
	}
	p, err = s.head(ctx)
	return p, last != "", err
}

// after reads the next batch. The rows are closed before anything is sent: the pool
// has one connection.
func (s stream) after(ctx context.Context, p position) ([]position, []Event, error) {
	rows, err := s.c.DB.QueryContext(ctx,
		`SELECT rowid, id, at, actor, type, ref, payload FROM events WHERE rowid > ? ORDER BY rowid LIMIT ?`, p.rowid, streamBatch)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var at []position
	var out []Event
	for rows.Next() {
		var rowid int64
		var e Event
		var ref, payload sql.NullString
		if err := rows.Scan(&rowid, &e.ID, &e.At, &e.Actor, &e.Type, &ref, &payload); err != nil {
			return nil, nil, err
		}
		e.Ref, e.Payload = str(ref), raw(payload)
		at, out = append(at, position{rowid, e.ID}), append(out, e)
	}
	return at, out, rows.Err()
}

func (s stream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	wake, unsubscribe := s.c.Service.Bus().Subscribe(busBuffer)
	defer func() { unsubscribe() }()
	// ?last_event_id= lets a first connection resume from what it has already loaded.
	at, reset, err := s.start(ctx, cmp.Or(r.Header.Get("Last-Event-ID"), r.URL.Query().Get("last_event_id")))
	if err != nil {
		slog.Error("event stream", "err", err)
		problem(w, http.StatusInternalServerError, "", "internal error")
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no")
	if r.Method == http.MethodHead {
		return
	}
	rc := http.NewResponseController(w)
	// The deadline covers one write only, so the server's WriteTimeout does not cut the stream.
	send := func(text string) bool {
		_ = rc.SetWriteDeadline(time.Now().Add(writeTimeout)) // unsupported by test recorders
		if _, err := io.WriteString(w, text); err != nil || rc.Flush() != nil {
			return false
		}
		_ = rc.SetWriteDeadline(time.Time{})
		return true
	}
	// A lone id sets the client's Last-Event-ID before the first event arrives.
	hello := "retry: 2000\n"
	if at.id != "" {
		hello += "id: " + at.id + "\n"
	}
	hello += "\n"
	if reset {
		hello += "event: reset\ndata: {}\n\n"
	}
	if !send(hello) {
		return
	}
	poll, beat := time.NewTicker(pollInterval), time.NewTicker(s.heartbeat)
	defer poll.Stop()
	defer beat.Stop()
	var held []service.Event // bus-only events not sent yet
	take := func(e service.Event, ok bool) {
		switch {
		case !ok: // fell behind; the table has every row
			wake, unsubscribe = s.c.Service.Bus().Subscribe(busBuffer)
		case e.ID == "":
			held = append(held, e)
		}
	}
	emit := func(e Event) bool {
		data, err := json.Marshal(e)
		if err != nil {
			slog.Error("event stream", "event", e.ID, "err", err)
			return false
		}
		if e.ID == "" { // no id line: Last-Event-ID must keep naming a table row
			return send(fmt.Sprintf("data: %s\n\n", data))
		}
		return send(fmt.Sprintf("id: %s\ndata: %s\n\n", e.ID, data))
	}
	// release sends the held events that follow a row before rowid.
	release := func(rowid int64) bool {
		for len(held) > 0 && held[0].After < rowid {
			e := held[0]
			if !emit(Event{At: e.At, Actor: e.Actor, Type: e.Type, Ref: &e.Ref, Payload: e.Payload}) {
				return false
			}
			held = held[1:]
		}
		return true
	}
	for {
		for more := true; more; {
			positions, events, err := s.after(ctx, at)
			if err != nil {
				if ctx.Err() == nil {
					slog.Error("event stream", "err", err)
				}
				return
			}
			// Drain after the read: whatever was published before a row of this batch is here.
			for drained := false; !drained; {
				select {
				case e, ok := <-wake:
					take(e, ok)
				default:
					drained = true
				}
			}
			for i, e := range events {
				if !release(positions[i].rowid) || !emit(e) {
					return
				}
				at = positions[i]
			}
			full := len(events) == streamBatch
			if !full && !release(at.rowid+1) {
				return
			}
			select {
			case <-s.c.Done:
				return
			default:
			}
			more = full || len(held) > 0 // still held: its preceding row is newer than the read
		}
		select {
		case <-ctx.Done():
			return
		case <-s.c.Done:
			return
		case e, ok := <-wake:
			take(e, ok)
		case <-poll.C:
		case <-beat.C:
			if !send(": ping\n\n") {
				return
			}
		}
	}
}
