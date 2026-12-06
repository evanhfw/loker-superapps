package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"loker/internal/service"
	"loker/internal/store"
)

// Page is the paging query of list endpoints; huma ignores unexported embedded structs.
type Page struct {
	Cursor string `query:"cursor" doc:"next_cursor of the previous page"`
	Limit  int    `query:"limit" default:"50" minimum:"1" maximum:"200"`
}

type list[T any] struct {
	Items      []T     `json:"items" nullable:"false"`
	NextCursor *string `json:"next_cursor" doc:"null on the last page"`
}

type body[T any] struct{ Body T }

type byID struct {
	ID string `path:"id"`
}

// Session is one cron or backfill run. Counts come from job_sightings.
type Session struct {
	ID             string          `json:"id"`
	CreatedAt      string          `json:"created_at"`
	Kind           string          `json:"kind"`
	Stats          json.RawMessage `json:"stats"`
	SourceCounts   json.RawMessage `json:"source_counts"`
	BackfillSource *string         `json:"backfill_source"`
	IngestedAt     string          `json:"ingested_at"`
	JobCount       int64           `json:"job_count"`
	PickedCount    int64           `json:"picked_count"`
	SkippedCount   int64           `json:"skipped_count"`
}

// SessionDetail adds the large fields.
type SessionDetail struct {
	Session
	DigestMd *string         `json:"digest_md"`
	Filtered json.RawMessage `json:"filtered"`
}

// Verdict is Hermes' judgement of a job.
type Verdict struct {
	Verdict *string `json:"verdict" doc:"picked, skipped or null"`
	Reason  *string `json:"reason"`
	Rank    *int64  `json:"rank"`
}

// Job is a unique listing (by URL).
type Job struct {
	ID               string   `json:"id"`
	Version          int64    `json:"version"`
	URL              string   `json:"url"`
	Source           *string  `json:"source"`
	ExternalID       *string  `json:"external_id"`
	Title            string   `json:"title"`
	Company          *string  `json:"company"`
	Location         *string  `json:"location"`
	SalaryText       *string  `json:"salary_text"`
	WorkType         *string  `json:"work_type"`
	Extra            *string  `json:"extra"`
	Score            *int64   `json:"score"`
	SessionID        *string  `json:"session_id" doc:"first session that saw the job"`
	Verdict          *string  `json:"verdict" doc:"picked, skipped or null; from the newest session with a verdict"`
	VerdictReason    *string  `json:"verdict_reason"`
	VerdictRank      *int64   `json:"verdict_rank"`
	VerdictSessionID *string  `json:"verdict_session_id"`
	Triage           *string  `json:"triage" doc:"saved, rejected or null"`
	TriageReason     *string  `json:"triage_reason"`
	CreatedAt        string   `json:"created_at"`
	UpdatedAt        string   `json:"updated_at"`
	Sighting         *Verdict `json:"sighting,omitempty" doc:"verdict in the requested session; only with ?session="`
}

// Sighting is the verdict a job got in one session.
type Sighting struct {
	SessionID string  `json:"session_id"`
	Verdict   *string `json:"verdict"`
	Reason    *string `json:"reason"`
	Rank      *int64  `json:"rank"`
}

// JobDetail adds the verdict history.
type JobDetail struct {
	Job
	Sightings []Sighting `json:"sightings" nullable:"false"`
}

// WatchItem is a shortlisted opening.
type WatchItem struct {
	ID            string          `json:"id"`
	Version       int64           `json:"version"`
	LegacyID      *string         `json:"legacy_id"`
	JobID         *string         `json:"job_id"`
	ApplicationID *string         `json:"application_id" doc:"set once converted"`
	Company       string          `json:"company"`
	Role          string          `json:"role"`
	URL           *string         `json:"url"`
	Type          *string         `json:"type"`
	Location      *string         `json:"location"`
	SalaryText    *string         `json:"salary_text"`
	Deadline      *string         `json:"deadline" doc:"free text as written, not necessarily a date"`
	DeadlineNote  *string         `json:"deadline_note"`
	Gates         json.RawMessage `json:"gates"`
	HowToApply    *string         `json:"how_to_apply"`
	Flow          json.RawMessage `json:"flow"`
	WhyFit        *string         `json:"why_fit"`
	Gap           *string         `json:"gap"`
	Status        string          `json:"status"`
	StatusNote    *string         `json:"status_note"`
	SnoozeUntil   *string         `json:"snooze_until"`
	Extra         json.RawMessage `json:"extra"`
	CreatedAt     string          `json:"created_at"`
	UpdatedAt     string          `json:"updated_at"`
}

// Step is one selection step of an application.
type Step struct {
	ID      string  `json:"id"`
	Version int64   `json:"version"`
	Ord     int64   `json:"ord"`
	Label   string  `json:"label"`
	Phase   string  `json:"phase" enum:"applied,test,interview,offer"`
	DoneAt  *string `json:"done_at"`
}

// Note is a note on an application.
type Note struct {
	ID        string  `json:"id"`
	Version   int64   `json:"version"`
	Author    *string `json:"author"`
	Body      string  `json:"body"`
	CreatedAt string  `json:"created_at"`
	UpdatedAt string  `json:"updated_at"`
}

// Document is a CV or cover letter linked to an application.
type Document struct {
	ID         string  `json:"id"`
	Version    int64   `json:"version"`
	Kind       string  `json:"kind"`
	SourcePath *string `json:"source_path"`
	ResumeID   *string `json:"resume_id"`
	Status     string  `json:"status" enum:"draf,terbit"`
	CreatedAt  string  `json:"created_at"`
	UpdatedAt  string  `json:"updated_at"`
}

// Application is a card on the board.
type Application struct {
	ID            string          `json:"id"`
	Version       int64           `json:"version"`
	Company       string          `json:"company"`
	Role          string          `json:"role"`
	URL           *string         `json:"url"`
	WatchID       *string         `json:"watch_id"`
	JobID         *string         `json:"job_id"`
	Phase         string          `json:"phase" enum:"preparing,applied,test,interview,offer" doc:"phase of the current step; preparing without one"`
	CurrentStepID *string         `json:"current_step_id"`
	ArchivedAt    *string         `json:"archived_at"`
	Lesson        *string         `json:"lesson"`
	Extra         json.RawMessage `json:"extra"`
	CreatedAt     string          `json:"created_at"`
	UpdatedAt     string          `json:"updated_at"`
	Steps         []Step          `json:"steps" nullable:"false"`
	Notes         []Note          `json:"notes" nullable:"false"`
	Documents     []Document      `json:"documents" nullable:"false"`
}

// Event is one entry of the append-only log.
type Event struct {
	ID      string          `json:"id"`
	At      string          `json:"at"`
	Actor   string          `json:"actor"`
	Type    string          `json:"type"`
	Ref     *string         `json:"ref"`
	Payload json.RawMessage `json:"payload"`
}

// EventCount counts events of one type by one actor.
type EventCount struct {
	Type  string `json:"type"`
	Actor string `json:"actor"`
	Count int64  `json:"count"`
}

// SessionStats counts sessions.
type SessionStats struct {
	Total  int64    `json:"total"`
	Latest *Session `json:"latest,omitempty" doc:"absent without sessions"`
}

// JobStats counts jobs.
type JobStats struct {
	Total           int64 `json:"total"`
	Picked          int64 `json:"picked"`
	Skipped         int64 `json:"skipped"`
	NoVerdict       int64 `json:"no_verdict"`
	Saved           int64 `json:"saved"`
	Rejected        int64 `json:"rejected"`
	PickedUntriaged int64 `json:"picked_untriaged"`
}

// ApplicationStats counts applications.
type ApplicationStats struct {
	Active   map[string]int64 `json:"active" doc:"count per phase, not archived"`
	Archived int64            `json:"archived"`
}

// WeekStats counts this week's events.
type WeekStats struct {
	Since  string       `json:"since" doc:"Monday 00:00 server local time, as UTC"`
	Events []EventCount `json:"events" nullable:"false"`
}

// TokenDay is the Hermes token usage of one server local date.
type TokenDay struct {
	Date             string `json:"date" doc:"YYYY-MM-DD, server local"`
	PromptTokens     int64  `json:"prompt_tokens"`
	CompletionTokens int64  `json:"completion_tokens"`
	TotalTokens      int64  `json:"total_tokens"`
}

// Stats holds only counts of stored rows.
type Stats struct {
	Sessions     SessionStats     `json:"sessions"`
	Jobs         JobStats         `json:"jobs"`
	WatchItems   map[string]int64 `json:"watch_items" doc:"count per status"`
	Applications ApplicationStats `json:"applications"`
	Week         WeekStats        `json:"week"`
	Tokens       []TokenDay       `json:"tokens" nullable:"false" doc:"last 30 days with usage, newest first"`
}

type reader struct{ db *sql.DB }

func register(api huma.API, db *sql.DB) {
	r := reader{db}
	get(api, "list-sessions", "/sessions", r.listSessions)
	get(api, "get-session", "/sessions/{id}", r.getSession)
	get(api, "list-jobs", "/jobs", r.listJobs)
	get(api, "get-job", "/jobs/{id}", r.getJob)
	get(api, "list-watch-items", "/watch-items", r.listWatchItems)
	get(api, "get-watch-item", "/watch-items/{id}", r.getWatchItem)
	get(api, "list-applications", "/applications", r.listApplications)
	get(api, "get-application", "/applications/{id}", r.getApplication)
	get(api, "list-events", "/events", r.listEvents)
	get(api, "get-stats", "/stats", r.stats)
	get(api, "list-notifications", "/notifications", r.listNotifications)
}

func get[I, O any](api huma.API, id, path string, h func(context.Context, *I) (*O, error)) {
	handle(api, huma.Operation{OperationID: id, Method: http.MethodGet, Path: "/api/v1" + path}, h)
}

// handle registers an operation, turning refused commands into their problem+json and
// hiding everything else.
func handle[I, O any](api huma.API, op huma.Operation, h func(context.Context, *I) (*O, error)) {
	huma.Register(api, op, func(ctx context.Context, in *I) (*O, error) {
		out, err := h(ctx, in)
		if err == nil {
			return out, nil
		}
		var refused *service.Error
		var known huma.StatusError
		switch {
		case errors.As(err, &refused):
			return nil, &huma.ErrorModel{Type: refused.Type, Title: http.StatusText(refused.Status), Status: refused.Status, Detail: refused.Detail}
		case errors.As(err, &known):
			return nil, err
		}
		slog.Error(op.OperationID, "err", err)
		return nil, huma.Error500InternalServerError("internal error") // no SQL details to clients
	})
}

// paginate converts rows fetched with limit+1, dropping the extra one; the cursor is the last id returned.
func paginate[R, T any](rows []R, limit int, convert func(R) T, id func(T) string) *body[list[T]] {
	out := list[T]{Items: []T{}}
	for _, r := range rows[:min(len(rows), limit)] {
		out.Items = append(out.Items, convert(r))
	}
	if len(rows) > limit {
		next := id(out.Items[len(out.Items)-1])
		out.NextCursor = &next
	}
	return &body[list[T]]{out}
}

// opt is a query parameter for a sqlc.narg: NULL when empty.
func opt(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func str(s sql.NullString) *string {
	if !s.Valid {
		return nil
	}
	return &s.String
}

func num(n sql.NullInt64) *int64 {
	if !n.Valid {
		return nil
	}
	return &n.Int64
}

// raw passes a JSON column through; text that is not JSON becomes a JSON string.
func raw(s sql.NullString) json.RawMessage {
	if !s.Valid {
		return nil
	}
	if json.Valid([]byte(s.String)) {
		return json.RawMessage(s.String)
	}
	quoted, _ := json.Marshal(s.String) // a string always marshals
	return quoted
}

func session(s store.ListSessionsRow) Session {
	return Session{
		ID: s.ID, CreatedAt: s.CreatedAt, Kind: s.Kind, Stats: raw(s.Stats), SourceCounts: raw(s.SourceCounts),
		BackfillSource: str(s.BackfillSource), IngestedAt: s.IngestedAt,
		JobCount: s.JobCount, PickedCount: s.PickedCount, SkippedCount: s.SkippedCount,
	}
}

func (r reader) listSessions(ctx context.Context, in *struct{ Page }) (*body[list[Session]], error) {
	rows, err := store.New(r.db).ListSessions(ctx, store.ListSessionsParams{Before: opt(in.Cursor), Lim: int64(in.Limit) + 1})
	if err != nil {
		return nil, err
	}
	return paginate(rows, in.Limit, session, func(s Session) string { return s.ID }), nil
}

func (r reader) getSession(ctx context.Context, in *byID) (*body[SessionDetail], error) {
	rows, err := store.New(r.db).ListSessions(ctx, store.ListSessionsParams{ID: in.ID, Lim: 1})
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, huma.Error404NotFound("session not found")
	}
	return &body[SessionDetail]{SessionDetail{session(rows[0]), str(rows[0].DigestMd), raw(rows[0].Filtered)}}, nil
}

func job(row store.ListJobsRow) Job {
	j := row.Job
	return Job{
		ID: j.ID, Version: j.Version, URL: j.Url, Source: str(j.Source), ExternalID: str(j.ExternalID), Title: j.Title,
		Company: str(j.Company), Location: str(j.Location), SalaryText: str(j.SalaryText), WorkType: str(j.WorkType),
		Extra: str(j.Extra), Score: num(j.Score), SessionID: str(j.SessionID),
		Verdict: str(j.Verdict), VerdictReason: str(j.VerdictReason), VerdictRank: num(j.VerdictRank),
		VerdictSessionID: str(j.VerdictSessionID), Triage: str(j.Triage), TriageReason: str(j.TriageReason),
		CreatedAt: j.CreatedAt, UpdatedAt: j.UpdatedAt,
	}
}

type jobsInput struct {
	Page
	Session string `query:"session" doc:"session id: jobs seen in that session"`
	Verdict string `query:"verdict" enum:"picked,skipped,none" doc:"with session, the verdict in that session"`
	Triage  string `query:"triage" enum:"saved,rejected,none"`
	Q       string `query:"q" maxLength:"200" doc:"full text search on title and company; every word prefix-matches"`
}

func (r reader) listJobs(ctx context.Context, in *jobsInput) (*body[list[Job]], error) {
	var matches any
	if strings.TrimSpace(in.Q) != "" {
		ids, err := store.SearchJobIDs(ctx, r.db, in.Q, -1) // -1: no limit, filters and paging apply below
		if err != nil {
			return nil, err
		}
		// shortcut: ids go to SQL as one string matched with instr; revisit past some 10k jobs.
		quoted, err := json.Marshal(append([]string{}, ids...))
		if err != nil {
			return nil, err
		}
		matches = string(quoted)
	}
	rows, err := store.New(r.db).ListJobs(ctx, store.ListJobsParams{
		Session: sql.NullString{String: in.Session, Valid: in.Session != ""},
		Before:  opt(in.Cursor), Verdict: opt(in.Verdict), Triage: opt(in.Triage), Ids: matches, Lim: int64(in.Limit) + 1,
	})
	if err != nil {
		return nil, err
	}
	convert := func(row store.ListJobsRow) Job {
		j := job(row)
		if in.Session != "" {
			j.Sighting = &Verdict{str(row.SightingVerdict), str(row.SightingReason), num(row.SightingRank)}
		}
		return j
	}
	return paginate(rows, in.Limit, convert, func(j Job) string { return j.ID }), nil
}

func (r reader) getJob(ctx context.Context, in *byID) (*body[JobDetail], error) {
	q := store.New(r.db)
	rows, err := q.ListJobs(ctx, store.ListJobsParams{ID: in.ID, Lim: 1})
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, huma.Error404NotFound("job not found")
	}
	seen, err := q.ListSightings(ctx, in.ID)
	if err != nil {
		return nil, err
	}
	out := JobDetail{Job: job(rows[0]), Sightings: []Sighting{}}
	for _, s := range seen {
		out.Sightings = append(out.Sightings, Sighting{s.SessionID, str(s.Verdict), str(s.VerdictReason), num(s.VerdictRank)})
	}
	return &body[JobDetail]{out}, nil
}

func watchItem(row store.ListWatchItemsRow) WatchItem {
	w := row.WatchItem
	return WatchItem{
		ID: w.ID, Version: w.Version, LegacyID: str(w.LegacyID), JobID: str(w.JobID),
		ApplicationID: str(sql.NullString{String: row.ApplicationID, Valid: row.ApplicationID != ""}),
		Company:       w.Company, Role: w.Role, URL: str(w.Url), Type: str(w.Type), Location: str(w.Location),
		SalaryText: str(w.SalaryText), Deadline: str(w.Deadline), DeadlineNote: str(w.DeadlineNote), Gates: raw(w.Gates),
		HowToApply: str(w.HowToApply), Flow: raw(w.Flow), WhyFit: str(w.WhyFit), Gap: str(w.Gap),
		Status: w.Status, StatusNote: str(w.StatusNote), SnoozeUntil: str(w.SnoozeUntil), Extra: raw(w.Extra),
		CreatedAt: w.CreatedAt, UpdatedAt: w.UpdatedAt,
	}
}

type watchInput struct {
	Page
	Status string `query:"status" doc:"exact status, e.g. pending or skipped"`
	Due    bool   `query:"due" doc:"only pending items whose snooze, if any, has ended (server local date)"`
}

func (r reader) listWatchItems(ctx context.Context, in *watchInput) (*body[list[WatchItem]], error) {
	var dueOn any
	if in.Due {
		dueOn = time.Now().Format(time.DateOnly)
	}
	rows, err := store.New(r.db).ListWatchItems(ctx, store.ListWatchItemsParams{Before: opt(in.Cursor), Status: opt(in.Status), DueOn: dueOn, Lim: int64(in.Limit) + 1})
	if err != nil {
		return nil, err
	}
	return paginate(rows, in.Limit, watchItem, func(w WatchItem) string { return w.ID }), nil
}

func (r reader) getWatchItem(ctx context.Context, in *byID) (*body[WatchItem], error) {
	rows, err := store.New(r.db).ListWatchItems(ctx, store.ListWatchItemsParams{ID: in.ID, Lim: 1})
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, huma.Error404NotFound("watch item not found")
	}
	return &body[WatchItem]{watchItem(rows[0])}, nil
}

// applications loads rows and their children; each query finishes before the next (one connection).
// shortcut: three queries per application; join when there are hundreds.
func (r reader) applications(ctx context.Context, params store.ListApplicationsParams) ([]Application, error) {
	q := store.New(r.db)
	rows, err := q.ListApplications(ctx, params)
	if err != nil {
		return nil, err
	}
	out := []Application{}
	for _, a := range rows {
		app := Application{
			ID: a.ID, Version: a.Version, Company: a.Company, Role: a.Role, URL: str(a.Url), WatchID: str(a.WatchID),
			JobID: str(a.JobID), Phase: "preparing", CurrentStepID: str(a.CurrentStepID), ArchivedAt: str(a.ArchivedAt),
			Lesson: str(a.Lesson), Extra: raw(a.Extra), CreatedAt: a.CreatedAt, UpdatedAt: a.UpdatedAt,
			Steps: []Step{}, Notes: []Note{}, Documents: []Document{},
		}
		steps, err := q.ListSteps(ctx, a.ID)
		if err != nil {
			return nil, err
		}
		for _, s := range steps {
			app.Steps = append(app.Steps, Step{s.ID, s.Version, s.Ord, s.Label, s.Phase, str(s.DoneAt)})
			if s.ID == a.CurrentStepID.String {
				app.Phase = s.Phase
			}
		}
		notes, err := q.ListNotes(ctx, a.ID)
		if err != nil {
			return nil, err
		}
		for _, n := range notes {
			app.Notes = append(app.Notes, Note{n.ID, n.Version, str(n.Author), n.Body, n.CreatedAt, n.UpdatedAt})
		}
		docs, err := q.ListDocuments(ctx, a.ID)
		if err != nil {
			return nil, err
		}
		for _, d := range docs {
			app.Documents = append(app.Documents, Document{d.ID, d.Version, d.Kind, str(d.SourcePath), str(d.ResumeID), d.Status, d.CreatedAt, d.UpdatedAt})
		}
		out = append(out, app)
	}
	return out, nil
}

func (r reader) listApplications(ctx context.Context, in *struct{ Page }) (*body[list[Application]], error) {
	apps, err := r.applications(ctx, store.ListApplicationsParams{Before: opt(in.Cursor), Lim: int64(in.Limit) + 1})
	if err != nil {
		return nil, err
	}
	same := func(a Application) Application { return a }
	return paginate(apps, in.Limit, same, func(a Application) string { return a.ID }), nil
}

func (r reader) getApplication(ctx context.Context, in *byID) (*body[Application], error) {
	apps, err := r.applications(ctx, store.ListApplicationsParams{ID: in.ID, Lim: 1})
	if err != nil {
		return nil, err
	}
	if len(apps) == 0 {
		return nil, huma.Error404NotFound("application not found")
	}
	return &body[Application]{apps[0]}, nil
}

type eventsInput struct {
	Page
	Type string `query:"type"`
	Ref  string `query:"ref"`
}

func (r reader) listEvents(ctx context.Context, in *eventsInput) (*body[list[Event]], error) {
	rows, err := store.New(r.db).ListEvents(ctx, store.ListEventsParams{Before: opt(in.Cursor), Type: opt(in.Type), Ref: opt(in.Ref), Lim: int64(in.Limit) + 1})
	if err != nil {
		return nil, err
	}
	convert := func(e store.Event) Event { return Event{e.ID, e.At, e.Actor, e.Type, str(e.Ref), raw(e.Payload)} }
	return paginate(rows, in.Limit, convert, func(e Event) string { return e.ID }), nil
}

func (r reader) stats(ctx context.Context, _ *struct{}) (*body[Stats], error) {
	q := store.New(r.db)
	out := Stats{WatchItems: map[string]int64{}, Applications: ApplicationStats{Active: map[string]int64{}}, Week: WeekStats{Events: []EventCount{}}, Tokens: []TokenDay{}}

	var err error
	if out.Sessions.Total, err = q.CountSessions(ctx); err != nil {
		return nil, err
	}
	latest, err := q.ListSessions(ctx, store.ListSessionsParams{Lim: 1})
	if err != nil {
		return nil, err
	}
	if len(latest) > 0 {
		s := session(latest[0])
		out.Sessions.Latest = &s
	}

	jobs, err := q.CountJobsByState(ctx)
	if err != nil {
		return nil, err
	}
	for _, c := range jobs {
		out.Jobs.Total += c.N
		switch c.Verdict {
		case "picked":
			out.Jobs.Picked += c.N
			if c.Triage == "none" {
				out.Jobs.PickedUntriaged += c.N
			}
		case "skipped":
			out.Jobs.Skipped += c.N
		default:
			out.Jobs.NoVerdict += c.N
		}
		switch c.Triage {
		case "saved":
			out.Jobs.Saved += c.N
		case "rejected":
			out.Jobs.Rejected += c.N
		}
	}

	watch, err := q.CountWatchByStatus(ctx)
	if err != nil {
		return nil, err
	}
	for _, c := range watch {
		out.WatchItems[c.Status] = c.N
	}

	apps, err := q.CountApplicationsByPhase(ctx)
	if err != nil {
		return nil, err
	}
	for _, c := range apps {
		if c.Archived {
			out.Applications.Archived += c.N
		} else {
			out.Applications.Active[c.Phase] += c.N
		}
	}

	now := time.Now()
	monday := time.Date(now.Year(), now.Month(), now.Day()-(int(now.Weekday())+6)%7, 0, 0, 0, 0, now.Location())
	out.Week.Since = monday.UTC().Format(time.RFC3339)
	events, err := q.CountEventsSince(ctx, out.Week.Since)
	if err != nil {
		return nil, err
	}
	for _, e := range events {
		out.Week.Events = append(out.Week.Events, EventCount{e.Type, e.Actor, e.N})
	}
	since := time.Date(now.Year(), now.Month(), now.Day()-29, 0, 0, 0, 0, now.Location())
	days, err := q.SumTokensByDay(ctx, since.UTC().Format(time.RFC3339))
	if err != nil {
		return nil, err
	}
	for _, d := range days {
		out.Tokens = append(out.Tokens, TokenDay{d.Day, d.PromptTokens, d.CompletionTokens, d.TotalTokens})
	}
	return &body[Stats]{out}, nil
}
