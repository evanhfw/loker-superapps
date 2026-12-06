// Package mirror writes applications.json and watchlist.json from the database (plan stage 2, task 6).
package mirror

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"loker/internal/store"
)

type object = map[string]json.RawMessage

type document struct {
	name, list string
	indent     string // used when the file does not exist yet
	newline    bool   // idem
	keys       []string
	id         []string // fields that identify an item in Diff
	items      []object
}

// snapshot reads both documents in one transaction.
func snapshot(ctx context.Context, db *sql.DB) ([]*document, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	q := store.New(tx)
	apps, err := applications(ctx, q)
	if err != nil {
		return nil, err
	}
	watch, err := watchlist(ctx, q)
	if err != nil {
		return nil, err
	}
	return []*document{
		{name: "applications.json", list: "applications", indent: " ", id: []string{"company", "role"}, items: apps,
			keys: []string{"company", "role", "stage", "status", "notes"}},
		{name: "watchlist.json", list: "items", indent: "  ", newline: true, id: []string{"id"}, items: watch,
			keys: []string{"id", "company", "role", "type", "location", "salary", "eligibility", "positions", "best_fit",
				"selection_flow", "how_to_apply", "deadline", "source", "source_note", "status", "status_note", "why_fit", "gap"}},
	}, nil
}

// item starts from the unmapped source fields.
func item(extra sql.NullString) (object, error) {
	o := object{}
	if extra.Valid {
		if err := json.Unmarshal([]byte(extra.String), &o); err != nil {
			return nil, fmt.Errorf("extra: %w", err)
		}
	}
	return o, nil
}

// set overrides o[key] with a non-empty column.
func set(o object, key, value string) {
	if value != "" {
		o[key], _ = encode(value) // a string always encodes
	}
}

// encode is json.Marshal without HTML escaping.
func encode(v any) (json.RawMessage, error) {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	err := e.Encode(v)
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), err
}

// decode keeps numbers as written.
func decode(b []byte) (v any, err error) {
	if !json.Valid(b) {
		return nil, errors.New("invalid JSON")
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	err = d.Decode(&v)
	return v, err
}

func watchlist(ctx context.Context, q *store.Queries) ([]object, error) {
	rows, err := q.MirrorWatchItems(ctx)
	if err != nil {
		return nil, err
	}
	out := []object{}
	for _, w := range rows {
		o, err := item(w.Extra)
		if err != nil {
			return nil, fmt.Errorf("watch item %s: %w", w.ID, err)
		}
		id := w.LegacyID.String
		if id == "" {
			id = w.ID // created in the app
		}
		set(o, "id", id)
		set(o, "company", w.Company)
		set(o, "role", w.Role)
		set(o, "source", w.Url.String)
		set(o, "type", w.Type.String)
		set(o, "location", w.Location.String)
		set(o, "salary", w.SalaryText.String)
		set(o, "deadline", w.Deadline.String)
		set(o, "deadline_note", w.DeadlineNote.String)
		set(o, "how_to_apply", w.HowToApply.String)
		set(o, "why_fit", w.WhyFit.String)
		set(o, "gap", w.Gap.String)
		set(o, "status", w.Status)
		set(o, "status_note", w.StatusNote.String)
		set(o, "snooze_until", w.SnoozeUntil.String)
		for key, v := range map[string]sql.NullString{"eligibility": w.Gates, "selection_flow": w.Flow} {
			switch {
			case !v.Valid:
			case json.Valid([]byte(v.String)):
				o[key] = json.RawMessage(v.String)
			default:
				set(o, key, v.String) // plain text written by the app
			}
		}
		out = append(out, o)
	}
	return out, nil
}

func applications(ctx context.Context, q *store.Queries) ([]object, error) {
	notes, err := q.MirrorNotes(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := q.MirrorApplications(ctx)
	if err != nil {
		return nil, err
	}
	out := []object{}
	for _, r := range rows {
		a := r.Application
		o, err := item(a.Extra)
		if err != nil {
			return nil, fmt.Errorf("application %s: %w", a.ID, err)
		}
		var status string
		var bodies []string
		first := true
		for _, n := range notes {
			if n.ApplicationID != a.ID {
				continue
			}
			body := n.Body
			// The imported note (no author) carries the legacy status on its first line (docs.md 5.4).
			if first && !n.Author.Valid {
				if s, ok := strings.CutPrefix(body, "status: "); ok {
					status, body, _ = strings.Cut(s, "\n")
				}
			}
			first = false
			if body != "" {
				bodies = append(bodies, body)
			}
		}
		// The steps may have moved since the import, so they win over the imported status.
		created := !a.LegacyKey.Valid
		switch {
		case a.ArchivedAt.Valid:
			status = "archived"
		case r.Stage.Valid && (status == "preparing" || created):
			status = "in_progress"
		case !a.CurrentStepID.Valid && (r.HasSteps || created):
			status = "preparing"
		}
		set(o, "company", a.Company)
		set(o, "role", a.Role)
		set(o, "stage", r.Stage.String)
		set(o, "status", status)
		set(o, "notes", strings.Join(bodies, "\n"))
		out = append(out, o)
	}
	return out, nil
}

// render formats the file like old, the current content (nil if there is none).
func (d *document) render(old []byte, today string) ([]byte, error) {
	indent, newline := d.indent, d.newline
	if old != nil {
		newline = bytes.HasSuffix(old, []byte("\n"))
		if _, after, ok := bytes.Cut(old, []byte("\n")); ok {
			if n := len(after) - len(bytes.TrimLeft(after, " \t")); n > 0 {
				indent = string(after[:n])
			}
		}
	}
	var b bytes.Buffer
	fmt.Fprintf(&b, `{"updated":%q,%q:[`, today, d.list)
	for i, o := range d.items {
		if i > 0 {
			b.WriteByte(',')
		}
		keys := slices.DeleteFunc(slices.Clone(d.keys), func(k string) bool { _, ok := o[k]; return !ok })
		for _, k := range slices.Sorted(maps.Keys(o)) {
			if !slices.Contains(d.keys, k) {
				keys = append(keys, k)
			}
		}
		b.WriteByte('{')
		for j, k := range keys {
			// Re-encode: extra is stored with <, > and & escaped.
			v, err := decode(o[k])
			if err != nil {
				return nil, fmt.Errorf("%s: field %q: %w", d.name, k, err)
			}
			value, err := encode(v)
			if err != nil {
				return nil, err
			}
			key, err := encode(k)
			if err != nil {
				return nil, err
			}
			if j > 0 {
				b.WriteByte(',')
			}
			fmt.Fprintf(&b, "%s:%s", key, value)
		}
		b.WriteByte('}')
	}
	b.WriteString("]}")
	var out bytes.Buffer
	if err := json.Indent(&out, b.Bytes(), "", indent); err != nil {
		return nil, fmt.Errorf("%s: %w", d.name, err)
	}
	if newline {
		out.WriteByte('\n')
	}
	return out.Bytes(), nil
}

// Export rewrites applications.json and watchlist.json in dir. Each file is replaced atomically.
func Export(ctx context.Context, db *sql.DB, dir string) error {
	docs, err := snapshot(ctx, db)
	if err != nil {
		return err
	}
	today := time.Now().Format(time.DateOnly)
	for _, d := range docs {
		path := filepath.Join(dir, d.name)
		mode := fs.FileMode(0o644)
		var old []byte
		info, err := os.Stat(path)
		switch {
		case err == nil:
			mode = info.Mode().Perm()
			if old, err = os.ReadFile(path); err != nil {
				return err
			}
		case !errors.Is(err, fs.ErrNotExist):
			return err
		}
		b, err := d.render(old, today)
		if err != nil {
			return err
		}
		if err := replace(path, b, mode); err != nil {
			return err
		}
	}
	return nil
}

func replace(path string, b []byte, mode fs.FileMode) error {
	// shortcut: a process killed mid-write leaves its temp file behind; sweep them if they ever pile up.
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name()) // fails harmlessly after the rename
	defer f.Close()
	if _, err := f.Write(b); err != nil {
		return err
	}
	if err := f.Chmod(mode); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync() // makes the rename durable
}

// debounce is how long Run collects triggers before exporting.
const debounce = 500 * time.Millisecond

// Run exports after triggers, once per burst, until ctx is done or trigger is closed;
// a pending export is flushed first. A failed export is logged and retried on the next trigger.
// Nothing is exported without a trigger.
func Run(ctx context.Context, db *sql.DB, dir string, trigger <-chan struct{}) error {
	var due <-chan time.Time // nil: nothing pending
	export := func() {
		due = nil
		if err := Export(context.WithoutCancel(ctx), db, dir); err != nil {
			slog.Error("mirror export", "dir", dir, "err", err)
		}
	}
	for {
		select {
		case <-ctx.Done():
			select {
			case _, ok := <-trigger: // sent but not yet received
				if ok || due != nil {
					export()
				}
			default:
				if due != nil {
					export()
				}
			}
			return ctx.Err()
		case _, ok := <-trigger:
			if !ok {
				if due != nil {
					export()
				}
				return nil
			}
			// Not reset by later triggers, so a steady stream cannot starve the export.
			if due == nil {
				due = time.After(debounce)
			}
		case <-due:
			export()
		}
	}
}

// Diff lists the semantic differences between the files in dir and what Export would write,
// ignoring "updated" and the order of items and keys. It writes no file.
func Diff(ctx context.Context, db *sql.DB, dir string) ([]string, error) {
	docs, err := snapshot(ctx, db)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, d := range docs {
		old, err := os.ReadFile(filepath.Join(dir, d.name))
		if errors.Is(err, fs.ErrNotExist) {
			out = append(out, d.name+": file missing")
			continue
		} else if err != nil {
			return nil, err
		}
		next, err := d.render(old, "")
		if err != nil {
			return nil, err
		}
		was, err := d.fields(old)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", d.name, err)
		}
		now, err := d.fields(next)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", d.name, err)
		}
		all := maps.Clone(was)
		maps.Copy(all, now)
		for _, k := range slices.Sorted(maps.Keys(all)) {
			a, inFile := was[k]
			b, inExport := now[k]
			switch {
			case !inExport:
				out = append(out, fmt.Sprintf("%s: %s: only in file: %s", d.name, k, a))
			case !inFile:
				out = append(out, fmt.Sprintf("%s: %s: only in export: %s", d.name, k, b))
			case a != b:
				out = append(out, fmt.Sprintf("%s: %s: file %s, export %s", d.name, k, a, b))
			}
		}
	}
	return out, nil
}

// fields flattens a file to "path" -> canonical JSON: top-level keys, and each key of each item.
func (d *document) fields(b []byte) (map[string]string, error) {
	v, err := decode(b)
	if err != nil {
		return nil, err
	}
	top, ok := v.(map[string]any)
	if !ok {
		return nil, errors.New("not an object")
	}
	delete(top, "updated")
	out := map[string]string{}
	put := func(path string, v any) error {
		j, err := encode(v)
		out[path] = string(j)
		return err
	}
	for key, v := range top {
		list, isList := v.([]any)
		if key != d.list || !isList {
			if err := put(key, v); err != nil {
				return nil, err
			}
			continue
		}
		if err := put(key, "list"); err != nil {
			return nil, err
		}
		seen := map[string]int{}
		for _, e := range list {
			o, ok := e.(map[string]any)
			if !ok {
				o = map[string]any{"value": e}
			}
			var id []string
			for _, k := range d.id {
				id = append(id, fmt.Sprint(o[k]))
			}
			name := fmt.Sprintf("%s[%s]", key, strings.Join(id, "|"))
			if seen[name]++; seen[name] > 1 {
				name = fmt.Sprintf("%s#%d", name, seen[name])
			}
			if err := put(name, "item"); err != nil {
				return nil, err
			}
			for k, v := range o {
				if err := put(name+"."+k, v); err != nil {
					return nil, err
				}
			}
		}
	}
	return out, nil
}
