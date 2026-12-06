package importer

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"loker/internal/store"
)

const (
	scanActor     = "cron"
	eventIngested = "session.ingested"
)

// scanMu keeps the periodic scan and Scan from ingesting the same file twice.
var scanMu sync.Mutex

// Scan scans dir once, now. It returns the ids of the ingested sessions and the files it skipped.
func Scan(ctx context.Context, db *sql.DB, dir string) (ingested, skipped []string, err error) {
	ingested, err = scan(ctx, db, dir, func(msg string) { skipped = append(skipped, msg) })
	return ingested, skipped, err
}

// Run scans dir for new or changed session files now and every interval until ctx is done.
// Failures are logged and retried at the next scan; it never gives up.
func Run(ctx context.Context, db *sql.DB, dir string, interval time.Duration) error {
	logged := map[string]bool{} // so that a lasting problem is not logged at every scan
	warn := func(msg string) {
		if !logged[msg] {
			logged[msg] = true
			slog.Warn("scanner", "problem", msg)
		}
	}
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		if _, err := scan(ctx, db, dir, warn); err != nil && ctx.Err() == nil {
			warn(err.Error())
		}
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}

// scan ingests sessions whose session or verdicts file mtime differs from the stored one.
func scan(ctx context.Context, db *sql.DB, dir string, warn func(string)) ([]string, error) {
	scanMu.Lock()
	defer scanMu.Unlock()
	files, unknown, err := listSessions(dir)
	if err != nil {
		return nil, err
	}
	rows, err := store.New(db).ListSessionMtimes(ctx)
	if err != nil {
		return nil, err
	}
	known := map[string]store.ListSessionMtimesRow{}
	for _, r := range rows {
		known[r.ID] = r
	}

	var bad []badFile
	for _, name := range unknown {
		bad = append(bad, badFile{name, errors.New("unknown file")})
	}
	var batch []*session
	for _, f := range files {
		old, ok := known[f.id]
		sessionChanged := !ok || old.SessionMtime.Int64 != f.sessionMtime
		verdictsChanged := f.verdictsMtime != 0 && old.VerdictsMtime.Int64 != f.verdictsMtime
		if !sessionChanged && !verdictsChanged {
			continue
		}
		s, problems := f.load()
		bad = append(bad, problems...)
		// An unreadable verdicts file alone is nothing new to ingest.
		if s != nil && (sessionChanged || s.verdicts != nil) {
			batch = append(batch, s)
		}
	}
	if len(batch) == 0 && len(bad) == 0 {
		return nil, nil
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	q := store.New(tx)
	var rep Report
	if err := ingest(ctx, q, batch, &rep); err != nil {
		return nil, err
	}
	for _, s := range batch {
		payload, err := json.Marshal(map[string]any{"candidates": len(s.data.Candidates), "verdicts": s.verdicts != nil})
		if err != nil {
			return nil, err
		}
		if err := q.InsertEvent(ctx, store.InsertEventParams{
			ID: store.NewID(), Actor: scanActor, Type: eventIngested, Ref: text("session:" + s.id), Payload: text(string(payload)),
		}); err != nil {
			return nil, err
		}
	}
	for _, b := range bad {
		warn(fmt.Sprintf("sessions/%s skipped: %v", b.name, b.err))
		// One notification per file, ever.
		if err := q.NotifyOnce(ctx, store.NotifyOnceParams{
			ID: store.NewID(), Body: fmt.Sprintf("File sesi sessions/%s dilewati: %v", b.name, b.err), Ref: text("file:sessions/" + b.name),
		}); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	var ids []string
	for _, s := range batch {
		ids = append(ids, s.id)
	}
	if len(batch) > 0 {
		slog.Info("scanner ingested", "sessions", len(batch), "skipped_rows", len(rep.Skipped))
	}
	return ids, nil
}
