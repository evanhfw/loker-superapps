package mirror

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"loker/internal/importer"
	"loker/internal/store"
)

// Synthetic data in the legacy format.
const (
	apps = `{
 "updated": "2026-01-01",
 "applications": [
  {
   "company": "Acme",
   "role": "R",
   "stage": "Final interview",
   "status": "in_progress",
   "notes": "a <b> & c\nsecond line"
  },
  {
   "company": "Beta",
   "role": "R",
   "stage": "materials ready",
   "status": "preparing",
   "notes": "",
   "contact": null
  }
 ]
}`
	watch = `{
  "updated": "2026-01-01",
  "items": [
    {
      "id": "w1",
      "company": "Acme",
      "role": "MT",
      "eligibility": "S1 & S2",
      "positions": [
        "x <y>"
      ],
      "selection_flow": "tes",
      "source": "u/w",
      "status": "pending",
      "gap": ""
    },
    {
      "id": "w2",
      "company": "Beta",
      "role": "MT",
      "eligibility": null,
      "status": "skipped",
      "status_note": "no",
      "big": 12345678901234567890
    }
  ]
}
`
)

func read(t *testing.T, dir, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// fixture is a synthetic loker_state folder imported into a new database.
func fixture(t *testing.T) (db *sql.DB, dir, file string) {
	t.Helper()
	file = filepath.Join(t.TempDir(), "t.db")
	db, err := store.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	dir = t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"applications.json": apps, "watchlist.json": watch} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, 0o664); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := importer.Import(context.Background(), db, dir, importer.Options{}); err != nil {
		t.Fatal(err)
	}
	return db, dir, file
}

func diff(t *testing.T, db *sql.DB, dir string) string {
	t.Helper()
	d, err := Diff(context.Background(), db, dir)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(d, "\n")
}

func run(t *testing.T, db *sql.DB, query string) {
	t.Helper()
	if _, err := db.Exec(query); err != nil {
		t.Fatal(err)
	}
}

func TestRoundTrip(t *testing.T) {
	db, dir, _ := fixture(t)
	if d := diff(t, db, dir); d != "" {
		t.Fatalf("diff after import:\n%s", d)
	}
	if err := Export(context.Background(), db, dir); err != nil {
		t.Fatal(err)
	}
	today := time.Now().Format(time.DateOnly)
	for name, want := range map[string]string{"applications.json": apps, "watchlist.json": watch} {
		want = strings.Replace(want, "2026-01-01", today, 1)
		if got := read(t, dir, name); got != want {
			t.Errorf("%s:\n%s\nwant:\n%s", name, got, want)
		}
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o664 {
			t.Errorf("%s mode %v", name, info.Mode())
		}
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".*tmp*")); len(left) != 0 {
		t.Errorf("temp files left: %v", left)
	}
}

func TestEdits(t *testing.T) {
	db, dir, _ := fixture(t)
	run(t, db, `UPDATE watch_items SET snooze_until = '2026-02-01' WHERE legacy_id = 'w1'`)
	run(t, db, `UPDATE watch_items SET deleted_at = '2026-01-02T00:00:00Z' WHERE legacy_id = 'w2'`)
	// Acme goes back to preparing; Beta gets its first step.
	run(t, db, `UPDATE applications SET current_step_id = NULL WHERE company = 'Acme'`)
	run(t, db, `INSERT INTO steps (id, application_id, ord, label, phase) SELECT 's2', id, 1, 'Tes', 'test' FROM applications WHERE company = 'Beta'`)
	run(t, db, `UPDATE applications SET current_step_id = 's2' WHERE company = 'Beta'`)
	run(t, db, `INSERT INTO notes (id, application_id, author, body) SELECT 'z', id, 'evan', 'new' FROM applications WHERE company = 'Beta'`)
	if err := Export(context.Background(), db, dir); err != nil {
		t.Fatal(err)
	}
	var w struct{ Items []map[string]any }
	var a struct{ Applications []map[string]any }
	if err := json.Unmarshal([]byte(read(t, dir, "watchlist.json")), &w); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(read(t, dir, "applications.json")), &a); err != nil {
		t.Fatal(err)
	}
	if len(w.Items) != 1 || w.Items[0]["status"] != "pending" || w.Items[0]["snooze_until"] != "2026-02-01" {
		t.Errorf("watch: %v", w.Items)
	}
	acme, beta := a.Applications[0], a.Applications[1]
	if acme["status"] != "preparing" || acme["stage"] != nil {
		t.Errorf("acme: %v", acme)
	}
	if beta["status"] != "in_progress" || beta["stage"] != "Tes" || beta["notes"] != "new" {
		t.Errorf("beta: %v", beta)
	}
}

func TestDiffWritesNothing(t *testing.T) {
	db, dir, _ := fixture(t)
	run(t, db, `UPDATE watch_items SET status = 'done' WHERE legacy_id = 'w1'`)
	want := `watchlist.json: items[w1].status: file "pending", export "done"`
	if d := diff(t, db, dir); d != want {
		t.Errorf("diff %q", d)
	}
	if read(t, dir, "watchlist.json") != watch {
		t.Error("Diff changed the file")
	}
}

func TestRun(t *testing.T) {
	db, dir, _ := fixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	trigger := make(chan struct{})
	done := make(chan error)
	go func() { done <- Run(ctx, db, dir, trigger) }()
	time.Sleep(2 * debounce)
	if read(t, dir, "watchlist.json") != watch {
		t.Fatal("exported without a trigger")
	}
	for range 3 {
		trigger <- struct{}{}
	}
	if read(t, dir, "watchlist.json") != watch {
		t.Fatal("exported before the debounce")
	}
	deadline := time.Now().Add(10 * time.Second)
	for read(t, dir, "watchlist.json") == watch {
		if time.Now().After(deadline) {
			t.Fatal("no export")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// A pending export is flushed on shutdown.
	run(t, db, `UPDATE watch_items SET status = 'done' WHERE legacy_id = 'w1'`)
	trigger <- struct{}{}
	cancel()
	<-done
	if d := diff(t, db, dir); d != "" {
		t.Errorf("not flushed:\n%s", d)
	}
}

// TestHelperExport is the process TestKill kills.
func TestHelperExport(t *testing.T) {
	file, dir := os.Getenv("MIRROR_DB"), os.Getenv("MIRROR_DIR")
	if file == "" {
		t.Skip("helper process")
	}
	db, err := store.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; ; i++ {
		if err := Export(context.Background(), db, dir); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			fmt.Println("ready")
		}
	}
}

func TestKill(t *testing.T) {
	db, dir, file := fixture(t)
	// Large files widen the window for a torn write.
	run(t, db, `UPDATE watch_items SET why_fit = hex(zeroblob(500000))`)
	run(t, db, `UPDATE notes SET body = body || hex(zeroblob(500000))`)
	if err := Export(context.Background(), db, dir); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for i := range 40 {
		cmd := exec.Command(os.Args[0], "-test.run=^TestHelperExport$")
		cmd.Env = append(os.Environ(), "MIRROR_DB="+file, "MIRROR_DIR="+dir)
		out, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		line, err := bufio.NewReader(out).ReadString('\n')
		if line != "ready\n" {
			cmd.Process.Kill()
			t.Fatalf("helper: %q %v", line, err)
		}
		time.Sleep(time.Duration(rand.IntN(40)) * time.Millisecond)
		if err := cmd.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		cmd.Wait()
		for _, name := range []string{"applications.json", "watchlist.json"} {
			if b := read(t, dir, name); !json.Valid([]byte(b)) || len(b) < 1_000_000 {
				t.Fatalf("kill %d: %s broken (%d bytes)", i, name, len(b))
			}
		}
	}
}
