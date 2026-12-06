package mirror

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"loker/internal/store"
)

type pending struct {
	ActionID   string `json:"action_id"`
	Action     string `json:"action"`
	SessionID  string `json:"session_id"`
	URL        string `json:"url"`
	Title      string `json:"title"`
	Company    string `json:"company"`
	Status     string `json:"status"`
	ProposedAt string `json:"proposed_at"`
}

var legacyKinds = map[string]string{"write_cv": "cv", "write_cover_letter": "cl"}

// ExportPending writes pending_action.json in dir for the latest proposed action. With
// none proposed, a file naming a known action gets that action's status; any other
// file is left alone.
func ExportPending(ctx context.Context, db *sql.DB, dir string) error {
	q := store.New(db)
	path := filepath.Join(dir, "pending_action.json")
	a, err := q.LatestProposedAction(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		b, err := os.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		} else if err != nil {
			return err
		}
		var old pending
		if err := json.Unmarshal(b, &old); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		a, err = q.GetAction(ctx, old.ActionID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		} else if err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	var p struct {
		URL        string `json:"url"`
		SessionID  string `json:"session_id"`
		ProposedAt string `json:"proposed_at"`
		Title      string `json:"title"`
		Company    string `json:"company"`
		Candidate  struct{ Title, Company string }
	}
	if a.Payload.Valid {
		if err := json.Unmarshal([]byte(a.Payload.String), &p); err != nil {
			return fmt.Errorf("action %s: %w", a.ID, err)
		}
	}
	out := pending{a.ID, a.Kind, p.SessionID, p.URL, p.Candidate.Title, p.Candidate.Company, a.Status, p.ProposedAt}
	if a.LegacyID.Valid {
		out.ActionID = a.LegacyID.String
	}
	if k := legacyKinds[a.Kind]; k != "" {
		out.Action = k
	}
	if out.ProposedAt == "" {
		out.ProposedAt = a.UpdatedAt
	}
	if t, err := time.Parse(time.RFC3339, out.ProposedAt); err == nil {
		out.ProposedAt = t.Local().Format(time.RFC3339)
	}
	b, err := json.MarshalIndent(out, "", " ")
	if err != nil {
		return err
	}
	mode := fs.FileMode(0o644)
	if info, err := os.Stat(path); err == nil {
		mode = info.Mode().Perm()
	}
	return replace(path, b, mode)
}
