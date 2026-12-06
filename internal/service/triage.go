package service

import (
	"context"
	"database/sql"
	"errors"

	"loker/internal/store"
)

// Decision is Evan's triage of a job.
type Decision string

// Decisions.
const (
	Save   Decision = "save"
	Reject Decision = "reject"
)

// Triaged is the result of a triage command.
type Triaged struct {
	Job   store.Job
	Watch *store.WatchItem // the watch item that Save created or found, or Untriage removed
}

type savedPayload struct {
	WatchID string `json:"watch_id"`
	Created bool   `json:"created"`
}

// Triage saves or rejects an untriaged job. Saving puts it on the watchlist, unless
// an item for the job or its URL is already there.
func (s *Service) Triage(ctx context.Context, actor, jobID string, version int64, decision Decision, reason string) (Triaged, error) {
	var out Triaged
	if decision != Save && decision != Reject {
		return out, invalid("decision must be save or reject")
	}
	err := s.run(ctx, actor, func(u *unit) error {
		job, err := u.job(jobID, version)
		if err != nil {
			return err
		}
		if job.Triage.Valid {
			return badMove("job is already %s; undo that first", job.Triage.String)
		}
		triage, kind, data := "rejected", "job.rejected", payload{}
		if decision == Save {
			triage, kind = "saved", "job.saved"
			w, err := u.q.FindWatchItemForJob(u.ctx, store.FindWatchItemForJobParams{JobID: text(job.ID), Url: text(job.Url)})
			created := errors.Is(err, sql.ErrNoRows)
			if created {
				w, err = u.createWatch(store.CreateWatchItemParams{
					JobID: text(job.ID), Company: job.Company.String, Role: job.Title, Url: text(job.Url),
					Location: job.Location, SalaryText: job.SalaryText,
				})
			}
			if err != nil {
				return err
			}
			out.Watch = &w
			data = payload{"watch_id": w.ID, "created": created}
		}
		if reason != "" {
			data["reason"] = reason
		}
		if out.Job, err = u.q.SetJobTriage(u.ctx, store.SetJobTriageParams{ID: job.ID, Triage: text(triage), TriageReason: trimmed(reason)}); err != nil {
			return err
		}
		return u.event(kind, "job:"+job.ID, data)
	})
	return out, err
}

// Untriage undoes Triage. A watch item that saving created is removed; if it became
// an application, that conversion has to be undone first.
func (s *Service) Untriage(ctx context.Context, actor, jobID string, version int64) (Triaged, error) {
	var out Triaged
	err := s.run(ctx, actor, func(u *unit) error {
		job, err := u.job(jobID, version)
		if err != nil {
			return err
		}
		if !job.Triage.Valid {
			return badMove("job is not triaged")
		}
		data := payload{"was": job.Triage.String, "was_reason": job.TriageReason.String}
		if job.Triage.String == "saved" {
			var saved savedPayload
			if _, err := lastEvent(u, "job.saved", "job:"+job.ID, &saved, nil); err != nil {
				return err
			}
			if saved.Created {
				w, err := u.q.GetWatchItem(u.ctx, saved.WatchID)
				if err != nil {
					return err
				}
				if !w.DeletedAt.Valid {
					if w.Status == statusConverted {
						return badMove("the saved item is an application now; undo the conversion first")
					}
					w.DeletedAt = text(u.now)
					if w, err = u.saveWatch(w, "watch.deleted", nil); err != nil {
						return err
					}
					out.Watch = &w
				}
			}
		}
		if out.Job, err = u.q.SetJobTriage(u.ctx, store.SetJobTriageParams{ID: job.ID}); err != nil {
			return err
		}
		return u.event("job.restored", "job:"+job.ID, data)
	})
	return out, err
}

func (u *unit) job(id string, version int64) (store.Job, error) {
	job, err := load(u, u.q.GetJob, "job", id)
	if err != nil {
		return job, err
	}
	return job, check("job:"+id, job.DeletedAt, false, job.Version, version)
}
