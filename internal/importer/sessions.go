package importer

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"loker/internal/store"
)

const (
	supplement     = "_supp.json" // LinkedIn dump no code uses (docs.md 5.4)
	verdictsSuffix = ".verdicts.json"
	backfill       = "backfill"
	picked         = "picked"
	skipped        = "skipped"
)

var sessionID = regexp.MustCompile(`^\d{8}-\d{6}(-[a-z]+)?$`)

// sessionFiles are the files of one session; a zero mtime means the file is absent.
type sessionFiles struct {
	id, dir                     string
	sessionMtime, verdictsMtime int64
}

type badFile struct {
	name string
	err  error
}

type session struct {
	sessionFiles
	data     sessionData
	verdicts *verdictData // nil: absent or unreadable
}

type sessionData struct {
	CreatedAt      string          `json:"created_at"`
	Kind           string          `json:"kind"`
	Stats          json.RawMessage `json:"stats"`
	SourceCounts   json.RawMessage `json:"source_counts"`
	Filtered       json.RawMessage `json:"filtered"`
	DigestMD       string          `json:"digest_md"`
	BackfillSource string          `json:"backfill_source"`
	Candidates     []candidate     `json:"candidates"`
}

// candidate is an entry of candidates, picks or skips.
type candidate struct {
	Source   string          `json:"source"`
	ID       string          `json:"id"`
	URL      string          `json:"url"`
	Title    string          `json:"title"`
	Company  string          `json:"company"`
	Location string          `json:"location"`
	WorkType string          `json:"work_type"`
	Salary   string          `json:"salary"`
	Extra    json.RawMessage `json:"extra"`
	Score    *int64          `json:"score"`
	Reason   string          `json:"reason"` // backfill candidates, picks and skips
	Rank     *int64          `json:"rank"`
	Picked   *bool           `json:"picked"`
}

type verdictData struct {
	DigestMD string      `json:"digest_md"`
	Picks    []candidate `json:"picks"`
	Skips    []candidate `json:"skips"`
}

// listSessions returns the session files of dir sorted by id (chronological), and unrecognized JSON files.
func listSessions(dir string) ([]sessionFiles, []string, error) {
	sub := filepath.Join(dir, "sessions")
	entries, err := os.ReadDir(sub)
	if err != nil {
		return nil, nil, err
	}
	byID := map[string]sessionFiles{}
	var unknown []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || name == supplement || strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".json") {
			continue
		}
		id, isVerdicts := strings.CutSuffix(name, verdictsSuffix)
		if !isVerdicts {
			id = strings.TrimSuffix(name, ".json")
		}
		if !sessionID.MatchString(id) {
			unknown = append(unknown, name)
			continue
		}
		info, err := e.Info()
		if errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return nil, nil, err
		}
		f := byID[id]
		f.id, f.dir = id, sub
		if isVerdicts {
			f.verdictsMtime = info.ModTime().UnixNano()
		} else {
			f.sessionMtime = info.ModTime().UnixNano()
		}
		byID[id] = f
	}
	files := make([]sessionFiles, 0, len(byID))
	for _, id := range slices.Sorted(maps.Keys(byID)) {
		files = append(files, byID[id])
	}
	return files, unknown, nil
}

// load parses the files. The session is nil if its own file is unusable.
func (f sessionFiles) load() (*session, []badFile) {
	if f.sessionMtime == 0 {
		return nil, []badFile{{f.id + verdictsSuffix, errors.New("verdicts without a session file")}}
	}
	s := &session{sessionFiles: f}
	err := readJSON(filepath.Join(f.dir, f.id+".json"), &s.data)
	if err == nil && (s.data.Candidates == nil || s.data.Kind == "") {
		err = errors.New("not a session: kind or candidates missing")
	}
	if err == nil {
		s.data.CreatedAt, err = utc(s.data.CreatedAt)
	}
	if err != nil {
		return nil, []badFile{{f.id + ".json", err}}
	}
	if f.verdictsMtime == 0 {
		return s, nil
	}
	v := &verdictData{}
	err = readJSON(filepath.Join(f.dir, f.id+verdictsSuffix), v)
	if err == nil && v.Picks == nil && v.Skips == nil {
		err = errors.New("not a verdicts file: picks and skips missing")
	}
	if err != nil {
		return s, []badFile{{f.id + verdictsSuffix, err}}
	}
	s.verdicts = v
	return s, nil
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

// utc converts an RFC 3339 time to UTC.
func utc(s string) (string, error) {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return "", fmt.Errorf("bad time: %w", err)
	}
	return t.UTC().Format(time.RFC3339), nil
}

func text(s string) sql.NullString { return sql.NullString{String: s, Valid: s != ""} }

// rawText keeps a JSON value as JSON text; absent, null and "" become NULL.
func rawText(r json.RawMessage) sql.NullString {
	if s := string(r); s != "null" && s != `""` {
		return text(s)
	}
	return sql.NullString{}
}

// plainText keeps strings as is and anything else as JSON text.
func plainText(r json.RawMessage) sql.NullString {
	var s string
	if json.Unmarshal(r, &s) == nil {
		return text(s)
	}
	return rawText(r)
}

func number(n *int64) sql.NullInt64 {
	if n == nil {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: *n, Valid: true}
}

// ingest upserts sessions (sorted by id) and their jobs. All candidates and picks
// are stored before any skip, so that a skip finds jobs that only a later session lists.
//
// shortcut: the scanner only sees changed sessions, so a skip whose job first appears
// in a later scan is applied only by the next full import.
func ingest(ctx context.Context, q *store.Queries, batch []*session, rep *Report) error {
	touched := map[string]bool{}
	for _, s := range batch {
		d := s.data
		digest, verdictsMtime := d.DigestMD, sql.NullInt64{}
		if s.verdicts != nil {
			verdictsMtime = sql.NullInt64{Int64: s.verdictsMtime, Valid: true}
			if s.verdicts.DigestMD != "" {
				digest = s.verdicts.DigestMD
			}
		}
		if err := q.UpsertSession(ctx, store.UpsertSessionParams{
			ID: s.id, CreatedAt: d.CreatedAt, Kind: d.Kind,
			Stats: rawText(d.Stats), SourceCounts: rawText(d.SourceCounts), Filtered: rawText(d.Filtered),
			DigestMd: text(digest), BackfillSource: text(d.BackfillSource),
			SessionMtime: sql.NullInt64{Int64: s.sessionMtime, Valid: true}, VerdictsMtime: verdictsMtime,
		}); err != nil {
			return fmt.Errorf("session %s: %w", s.id, err)
		}
		// Replace this session's verdicts, unless its verdicts file is absent or unreadable.
		if s.verdicts != nil || d.Kind == backfill {
			ids, err := q.ListSessionJobIDs(ctx, s.id)
			if err != nil {
				return err
			}
			for _, id := range ids {
				touched[id] = true
			}
			if err := q.ClearSessionVerdicts(ctx, s.id); err != nil {
				return err
			}
		}
		for i, c := range d.Candidates {
			if c.URL == "" || c.Title == "" {
				rep.skip("sessions/%s.json candidate %d: no url or title", s.id, i)
				continue
			}
			id, err := upsertJob(ctx, q, s.id, c, true)
			if err != nil {
				return fmt.Errorf("session %s, job %s: %w", s.id, c.URL, err)
			}
			touched[id] = true
			if d.Kind == backfill && (c.Picked == nil || *c.Picked) {
				if err := setVerdict(ctx, q, s.id, id, picked, c.Reason, c.Rank); err != nil {
					return err
				}
			}
		}
	}
	for _, s := range batch {
		if s.verdicts == nil {
			continue
		}
		for i, p := range s.verdicts.Picks {
			if p.URL == "" || p.Title == "" {
				rep.skip("sessions/%s%s pick %d: no url or title", s.id, verdictsSuffix, i)
				continue
			}
			id, err := upsertJob(ctx, q, s.id, p, false)
			if err != nil {
				return fmt.Errorf("session %s, pick %s: %w", s.id, p.URL, err)
			}
			touched[id] = true
			rank := p.Rank
			if rank == nil {
				n := int64(i + 1) // picks are listed best first
				rank = &n
			}
			if err := setVerdict(ctx, q, s.id, id, picked, p.Reason, rank); err != nil {
				return err
			}
		}
	}
	for _, s := range batch {
		if s.verdicts == nil {
			continue
		}
		isPick := map[string]bool{}
		for _, p := range s.verdicts.Picks {
			isPick[p.URL] = true
		}
		for _, k := range s.verdicts.Skips {
			if isPick[k.URL] {
				rep.skip("sessions/%s%s skip %s: also in picks", s.id, verdictsSuffix, k.URL)
				continue
			}
			job, err := q.GetJobByURL(ctx, k.URL)
			if errors.Is(err, sql.ErrNoRows) {
				rep.skip("sessions/%s%s skip %s: no job with this url", s.id, verdictsSuffix, k.URL)
				continue
			} else if err != nil {
				return err
			}
			if err := q.AddSighting(ctx, store.AddSightingParams{JobID: job.ID, SessionID: s.id}); err != nil {
				return err
			}
			touched[job.ID] = true
			if err := setVerdict(ctx, q, s.id, job.ID, skipped, k.Reason, nil); err != nil {
				return err
			}
		}
	}
	for _, id := range slices.Sorted(maps.Keys(touched)) {
		if err := deriveJob(ctx, q, id); err != nil {
			return fmt.Errorf("job %s: %w", id, err)
		}
	}
	return nil
}

// upsertJob stores one sighting of a job. Fields of a candidate from the newest
// session win; picks and older sessions only fill what is empty.
func upsertJob(ctx context.Context, q *store.Queries, sid string, c candidate, isCandidate bool) (string, error) {
	job, err := q.GetJobByURL(ctx, c.URL)
	if errors.Is(err, sql.ErrNoRows) {
		if err := q.InsertJob(ctx, store.InsertJobParams{ID: store.NewID(), Url: c.URL, Title: c.Title}); err != nil {
			return "", err
		}
		job, err = q.GetJobByURL(ctx, c.URL)
	}
	if err != nil {
		return "", err
	}
	if err := q.AddSighting(ctx, store.AddSightingParams{JobID: job.ID, SessionID: sid}); err != nil {
		return "", err
	}
	seen, err := q.ListJobSightings(ctx, job.ID)
	if err != nil {
		return "", err
	}
	wins := isCandidate && seen[len(seen)-1].SessionID == sid
	next := job
	if wins {
		next.Title = c.Title
	}
	merge := func(dst *sql.NullString, v sql.NullString) {
		if v.Valid && (wins || !dst.Valid) {
			*dst = v
		}
	}
	merge(&next.Source, text(c.Source))
	merge(&next.ExternalID, text(c.ID))
	merge(&next.Company, text(c.Company))
	merge(&next.Location, text(c.Location))
	merge(&next.SalaryText, text(c.Salary))
	merge(&next.WorkType, text(c.WorkType))
	merge(&next.Extra, plainText(c.Extra))
	if c.Score != nil && (wins || !next.Score.Valid) {
		next.Score = number(c.Score)
	}
	return job.ID, saveJob(ctx, q, job, next)
}

func setVerdict(ctx context.Context, q *store.Queries, sid, jobID, verdict, reason string, rank *int64) error {
	return q.SetSightingVerdict(ctx, store.SetSightingVerdictParams{
		Verdict: text(verdict), VerdictReason: text(reason), VerdictRank: number(rank), JobID: jobID, SessionID: sid,
	})
}

// deriveJob sets the first session, and the verdict of the newest session that has one.
func deriveJob(ctx context.Context, q *store.Queries, id string) error {
	job, err := q.GetJob(ctx, id)
	if err != nil {
		return err
	}
	seen, err := q.ListJobSightings(ctx, id)
	if err != nil {
		return err
	}
	next := job
	next.SessionID, next.VerdictSessionID = sql.NullString{}, sql.NullString{}
	next.Verdict, next.VerdictReason, next.VerdictRank = sql.NullString{}, sql.NullString{}, sql.NullInt64{}
	for _, s := range seen {
		if !next.SessionID.Valid {
			next.SessionID = text(s.SessionID)
		}
		if s.Verdict.Valid {
			next.VerdictSessionID = text(s.SessionID)
			next.Verdict, next.VerdictReason, next.VerdictRank = s.Verdict, s.VerdictReason, s.VerdictRank
		}
	}
	return saveJob(ctx, q, job, next)
}

// saveJob writes j only if it differs, so that re-imports leave version and updated_at alone.
func saveJob(ctx context.Context, q *store.Queries, old, j store.Job) error {
	if old == j {
		return nil
	}
	return q.UpdateJob(ctx, store.UpdateJobParams{
		ID: j.ID, Source: j.Source, ExternalID: j.ExternalID, Title: j.Title, Company: j.Company,
		Location: j.Location, SalaryText: j.SalaryText, WorkType: j.WorkType, Extra: j.Extra, Score: j.Score,
		SessionID: j.SessionID, Verdict: j.Verdict, VerdictReason: j.VerdictReason, VerdictRank: j.VerdictRank,
		VerdictSessionID: j.VerdictSessionID,
	})
}
