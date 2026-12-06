package importer

// applications.json, watchlist.json and actions/*.json.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"time"

	"loker/internal/service"
	"loker/internal/store"
)

type object = map[string]json.RawMessage

// take removes a non-empty string field from o and returns it. Anything else stays in o, so it ends up in extra.
func take(o object, key string) string {
	var s string
	if json.Unmarshal(o[key], &s) != nil || s == "" {
		return ""
	}
	delete(o, key)
	return s
}

// takeRaw removes a field of any type from o and returns it as JSON text; null and "" stay in o.
func takeRaw(o object, key string) sql.NullString {
	v := rawText(o[key])
	if v.Valid {
		delete(o, key)
	}
	return v
}

// rest marshals the unmapped fields (keys sorted, so re-imports compare equal).
func rest(o object) (sql.NullString, error) {
	if len(o) == 0 {
		return sql.NullString{}, nil
	}
	b, err := json.Marshal(o)
	return text(string(b)), err
}

// readList returns the objects under key in dir/name; an unusable file is reported, not fatal.
func readList(dir, name, key string, rep *Report) []object {
	var file object
	var list []object
	err := readJSON(filepath.Join(dir, name), &file)
	if err == nil {
		err = json.Unmarshal(file[key], &list)
	}
	if err != nil {
		rep.skip("%s: %v", name, err)
		return nil
	}
	return list
}

func importWatchlist(ctx context.Context, q *store.Queries, dir string, rep *Report) error {
	for i, o := range readList(dir, "watchlist.json", "items", rep) {
		legacy, company, role := take(o, "id"), take(o, "company"), take(o, "role")
		if legacy == "" || company == "" || role == "" {
			rep.skip("watchlist.json item %d: no id, company or role", i)
			continue
		}
		old, err := q.GetWatchItemByLegacyID(ctx, text(legacy))
		if errors.Is(err, sql.ErrNoRows) {
			if err := q.InsertWatchItem(ctx, store.InsertWatchItemParams{ID: store.NewID(), LegacyID: text(legacy), Company: company, Role: role}); err != nil {
				return err
			}
			old, err = q.GetWatchItemByLegacyID(ctx, text(legacy))
		}
		if err != nil {
			return err
		}
		if old.Version != 1 {
			rep.skip("watchlist.json %s: edited in the app, left alone", legacy)
			continue
		}
		next := old
		next.Company, next.Role = company, role
		next.Url = text(take(o, "source"))
		next.Type = text(take(o, "type"))
		next.Location = text(take(o, "location"))
		next.SalaryText = text(take(o, "salary"))
		next.Deadline = text(take(o, "deadline"))
		next.Gates = takeRaw(o, "eligibility")
		next.HowToApply = text(take(o, "how_to_apply"))
		next.Flow = takeRaw(o, "selection_flow")
		next.WhyFit = text(take(o, "why_fit"))
		next.Gap = text(take(o, "gap"))
		if s := take(o, "status"); s != "" {
			next.Status = s
		}
		next.StatusNote = text(take(o, "status_note"))
		if next.Extra, err = rest(o); err != nil {
			return err
		}
		if next == old {
			continue
		}
		if err := q.UpdateWatchItem(ctx, store.UpdateWatchItemParams{
			ID: next.ID, Company: next.Company, Role: next.Role, Url: next.Url, Type: next.Type, Location: next.Location,
			SalaryText: next.SalaryText, Deadline: next.Deadline, Gates: next.Gates, HowToApply: next.HowToApply,
			Flow: next.Flow, WhyFit: next.WhyFit, Gap: next.Gap, Status: next.Status, StatusNote: next.StatusNote, Extra: next.Extra,
		}); err != nil {
			return err
		}
	}
	return nil
}

func importApplications(ctx context.Context, q *store.Queries, dir string, rep *Report) error {
	for i, o := range readList(dir, "applications.json", "applications", rep) {
		company, role := take(o, "company"), take(o, "role")
		if company == "" || role == "" {
			rep.skip("applications.json item %d: no company or role", i)
			continue
		}
		stage, status, notes := take(o, "stage"), take(o, "status"), take(o, "notes")
		// "preparing" gets no step, so its stage text only survives in extra.
		if status == "preparing" && stage != "" {
			raw, err := json.Marshal(stage)
			if err != nil {
				return err
			}
			o["stage"] = raw
		}
		extra, err := rest(o)
		if err != nil {
			return err
		}
		key := text(company + "|" + role)
		app, err := q.GetApplicationByLegacyKey(ctx, key)
		if errors.Is(err, sql.ErrNoRows) {
			if err := q.InsertApplication(ctx, store.InsertApplicationParams{ID: store.NewID(), LegacyKey: key, Company: company, Role: role, Extra: extra}); err != nil {
				return err
			}
			app, err = q.GetApplicationByLegacyKey(ctx, key)
		}
		if err != nil {
			return err
		}
		steps, err := q.ListApplicationSteps(ctx, app.ID)
		if err != nil {
			return err
		}
		if app.Version != 1 || len(steps) > 1 || (len(steps) == 1 && steps[0].Version != 1) {
			rep.skip("applications.json %s: edited in the app, left alone", key.String)
			continue
		}

		// The free-text stage is the only known step; "preparing" has none.
		var current sql.NullString
		switch {
		case stage != "" && status != "preparing" && len(steps) == 0:
			current = text(store.NewID())
			err = q.InsertStep(ctx, store.InsertStepParams{ID: current.String, ApplicationID: app.ID, Label: stage, Phase: service.GuessPhase(stage)})
		case stage != "" && status != "preparing":
			s, phase := steps[0], service.GuessPhase(stage)
			current = text(s.ID)
			if s.Label != stage || s.Phase != phase || s.DeletedAt.Valid {
				err = q.UpdateStep(ctx, store.UpdateStepParams{ID: s.ID, Label: stage, Phase: phase})
			}
		case len(steps) == 1 && !steps[0].DeletedAt.Valid:
			s := steps[0]
			err = q.UpdateStep(ctx, store.UpdateStepParams{ID: s.ID, Label: s.Label, Phase: s.Phase, DeletedAt: text(time.Now().UTC().Format(time.RFC3339))})
		}
		if err != nil {
			return err
		}
		if app.Extra != extra || app.CurrentStepID != current {
			if err := q.UpdateApplication(ctx, store.UpdateApplicationParams{ID: app.ID, Extra: extra, CurrentStepID: current}); err != nil {
				return err
			}
		}

		var lines []string
		if status != "" {
			lines = append(lines, "status: "+status)
		}
		if notes != "" {
			lines = append(lines, notes)
		}
		if len(lines) == 0 {
			continue
		}
		body := strings.Join(lines, "\n")
		existing, err := q.ListApplicationNotes(ctx, app.ID)
		if err != nil {
			return err
		}
		switch {
		case len(existing) == 0:
			err = q.InsertNote(ctx, store.InsertNoteParams{ID: store.NewID(), ApplicationID: app.ID, Body: body})
		case !existing[0].Author.Valid && existing[0].Version == 1 && existing[0].Body != body:
			err = q.UpdateNote(ctx, store.UpdateNoteParams{ID: existing[0].ID, Body: body})
		}
		if err != nil {
			return err
		}
	}
	return nil
}

var actionKinds = map[string]string{"cv": "write_cv", "cl": "write_cover_letter"}

// importActions keeps status as is. pending_action.json duplicates a proposed action and is not read.
func importActions(ctx context.Context, q *store.Queries, dir string, rep *Report) error {
	paths, err := filepath.Glob(filepath.Join(dir, "actions", "*.json"))
	if err != nil {
		return err
	}
	for _, path := range paths {
		if strings.HasSuffix(path, ".usage.json") {
			continue // recorded in the payload of its action
		}
		name := "actions/" + filepath.Base(path)
		var o object
		if err := readJSON(path, &o); err != nil {
			rep.skip("%s: %v", name, err)
			continue
		}
		legacy, action, status := take(o, "id"), take(o, "action"), take(o, "status")
		kind := actionKinds[action]
		if legacy == "" || kind == "" || status == "" {
			rep.skip("%s: no id or status, or unknown action %q", name, action)
			continue
		}
		created, err := utc(take(o, "created_at"))
		if err != nil {
			rep.skip("%s: created_at: %v", name, err)
			continue
		}
		updated, err := utc(take(o, "updated_at"))
		if err != nil {
			updated = created
		}
		var ref sql.NullString
		var url string
		if json.Unmarshal(o["url"], &url) == nil && url != "" {
			job, err := q.GetJobByURL(ctx, url)
			if err == nil {
				ref = text("job:" + job.ID)
			} else if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		// Logs and messages are not imported, only their paths.
		stem := strings.TrimSuffix(path, ".json")
		var files []string
		for _, pattern := range []string{".log", ".msg*.txt", ".usage.json"} {
			m, err := filepath.Glob(stem + pattern)
			if err != nil {
				return err
			}
			files = append(files, m...)
		}
		if len(files) > 0 {
			if o["files"], err = json.Marshal(files); err != nil {
				return err
			}
		}
		payload, err := rest(o)
		if err != nil {
			return err
		}
		old, err := q.GetActionByLegacyID(ctx, text(legacy))
		switch {
		case errors.Is(err, sql.ErrNoRows):
			err = q.InsertAction(ctx, store.InsertActionParams{
				ID: store.NewID(), LegacyID: text(legacy), Kind: kind, Ref: ref, Payload: payload,
				Status: status, CreatedAt: created, UpdatedAt: updated,
			})
		case err != nil:
		case old.Version != 1:
			rep.skip("%s: edited in the app, left alone", name)
		case old.Kind != kind || old.Ref != ref || old.Payload != payload || old.Status != status || old.UpdatedAt != updated:
			err = q.UpdateAction(ctx, store.UpdateActionParams{ID: old.ID, Kind: kind, Ref: ref, Payload: payload, Status: status, UpdatedAt: updated})
		}
		if err != nil {
			return err
		}
	}
	return nil
}
