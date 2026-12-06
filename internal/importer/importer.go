// Package importer loads Hermes loker_state files into the database (docs.md 5.4).
// It only ever reads that folder.
package importer

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"loker/internal/store"
)

// Options controls Import.
type Options struct {
	DryRun bool // report only; roll back all writes
}

// Report summarizes one Import.
type Report struct {
	Rows    map[string]int `json:"rows"`    // rows per table
	Skipped []string       `json:"skipped"` // skipped input, with reason
}

func (r *Report) skip(format string, args ...any) {
	r.Skipped = append(r.Skipped, fmt.Sprintf(format, args...))
}

// Import upserts the contents of dir into db in one transaction.
//
// Watch items, applications and actions are only overwritten while their version
// is 1, so edits made in the app survive a re-import.
func Import(ctx context.Context, db *sql.DB, dir string, opts Options) (Report, error) {
	var rep Report
	// A wrong --from must not look like a successful, empty import.
	files, unknown, err := listSessions(dir)
	if err != nil {
		return rep, fmt.Errorf("not a loker_state folder: %w", err)
	}
	for _, name := range unknown {
		rep.skip("sessions/%s: unknown file", name)
	}
	if _, err := os.Stat(filepath.Join(dir, "sessions", supplement)); err == nil {
		rep.skip("sessions/%s: not a session file", supplement)
	}
	var batch []*session
	for _, f := range files {
		s, bad := f.load()
		for _, b := range bad {
			rep.skip("sessions/%s: %v", b.name, b.err)
		}
		if s != nil {
			batch = append(batch, s)
		}
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return rep, err
	}
	defer tx.Rollback()
	q := store.New(tx)
	if err := ingest(ctx, q, batch, &rep); err != nil {
		return rep, err
	}
	for _, step := range []func(context.Context, *store.Queries, string, *Report) error{
		importWatchlist, importApplications, importActions, // actions after sessions: they reference jobs
	} {
		if err := step(ctx, q, dir, &rep); err != nil {
			return rep, err
		}
	}
	n, err := q.CountRows(ctx)
	if err != nil {
		return rep, err
	}
	rep.Rows = map[string]int{
		"sessions": int(n.Sessions), "jobs": int(n.Jobs), "job_sightings": int(n.JobSightings),
		"applications": int(n.Applications), "steps": int(n.Steps), "notes": int(n.Notes),
		"watch_items": int(n.WatchItems), "actions": int(n.Actions),
	}
	slices.Sort(rep.Skipped)
	if opts.DryRun {
		return rep, nil // deferred rollback
	}
	return rep, tx.Commit()
}
