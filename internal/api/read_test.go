package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"loker/internal/service"
	"loker/internal/store"
)

const seed = `
INSERT INTO sessions (id, created_at, kind, stats, filtered) VALUES
 ('20260101-080000', '2026-01-01T01:00:00Z', 'auto', '{"checked":10}', '[]'),
 ('20260102-080000', '2026-01-02T01:00:00Z', 'auto', NULL, NULL);
INSERT INTO jobs (id, url, title, company, session_id, verdict, triage, deleted_at) VALUES
 ('j1', 'u1', 'Risk Analyst', 'Acme', '20260101-080000', 'skipped', NULL, NULL),
 ('j2', 'u2', 'Data Engineer', 'Beta', '20260101-080000', 'picked', 'saved', NULL),
 ('j3', 'u3', 'Risk Officer', NULL, '20260102-080000', NULL, NULL, NULL),
 ('j4', 'u4', 'Risk Gone', 'Acme', '20260102-080000', 'picked', NULL, '2026-01-03T00:00:00Z');
INSERT INTO job_sightings (job_id, session_id, verdict) VALUES
 ('j1', '20260101-080000', 'picked'), ('j1', '20260102-080000', 'skipped'),
 ('j2', '20260101-080000', 'picked'), ('j3', '20260102-080000', NULL);
INSERT INTO watch_items (id, company, role, gates, flow, extra) VALUES ('w1', 'Acme', 'MT', '["IPK 3"]', 'tes, wawancara', '{"positions":[1]}');
INSERT INTO applications (id, company, role, watch_id) VALUES ('a1', 'Acme', 'MT', 'w1'), ('a2', 'Beta', 'ODP', NULL);
INSERT INTO steps (id, application_id, ord, label, phase) VALUES ('s2', 'a1', 2, 'Interview', 'interview'), ('s1', 'a1', 1, 'Tes', 'test');
UPDATE applications SET current_step_id = 's2' WHERE id = 'a1';
INSERT INTO notes (id, application_id, author, body) VALUES ('n1', 'a1', 'evan', 'catatan');
INSERT INTO events (id, actor, type, ref) VALUES ('e1', 'cron', 'session.ingested', 'session:x'), ('e2', 'evan', 'job.triaged', 'job:j2');
`

func TestRead(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "loker.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(seed); err != nil {
		t.Fatal(err)
	}
	h := New(Config{DB: db, Service: service.New(db), UI: fstest.MapFS{}, Port: "9140"})
	// get checks the status and that the body contains every fragment.
	get := func(path string, status int, want ...string) string {
		t.Helper()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://localhost:9140/api/v1"+path, nil))
		got := rec.Body.String()
		if rec.Code != status {
			t.Errorf("GET %s = %d, want %d: %s", path, rec.Code, status, got)
		}
		if status >= 400 && rec.Header().Get("Content-Type") != "application/problem+json" {
			t.Errorf("GET %s: content type %s", path, rec.Header().Get("Content-Type"))
		}
		for _, w := range want {
			if !strings.Contains(got, w) {
				t.Errorf("GET %s: missing %s in %s", path, w, got)
			}
		}
		return got
	}
	ids := func(path, want string) {
		t.Helper()
		var out struct{ Items []struct{ ID string } }
		if err := json.Unmarshal([]byte(get(path, 200)), &out); err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, i := range out.Items {
			got = append(got, i.ID)
		}
		if s := strings.Join(got, " "); s != want {
			t.Errorf("GET %s = %q, want %q", path, s, want)
		}
	}

	ids("/sessions", "20260102-080000 20260101-080000")
	ids("/sessions?limit=1&cursor=20260102-080000", "20260101-080000")
	get("/sessions?limit=1", 200, `"next_cursor":"20260102-080000"`, `"stats":null`)
	get("/sessions/20260101-080000", 200, `"stats":{"checked":10}`, `"filtered":[]`, `"job_count":2`, `"picked_count":2`)
	get("/sessions/nope", 404)

	ids("/jobs", "j3 j2 j1")
	ids("/jobs?limit=2", "j3 j2")
	ids("/jobs?limit=2&cursor=j2", "j1")
	ids("/jobs?verdict=none", "j3")
	ids("/jobs?verdict=picked", "j2")
	ids("/jobs?triage=saved", "j2")
	ids("/jobs?triage=none", "j3 j1")
	ids("/jobs?q=risk", "j3 j1")
	ids("/jobs?q=risk+acm", "j1")
	ids("/jobs?q=zzz", "")
	ids("/jobs?session=20260101-080000", "j2 j1")
	ids("/jobs?session=20260101-080000&verdict=picked", "j2 j1")
	ids("/jobs?session=20260102-080000&verdict=none&q=risk", "j3")
	get("/jobs?session=20260102-080000&verdict=skipped", 200, `"sighting":{"verdict":"skipped"`, `"next_cursor":null`, `"version":1`)
	get("/jobs/j1", 200, `"sightings":[{"session_id":"20260102-080000"`)
	get("/jobs/j4", 404)
	get("/jobs?verdict=maybe", 422)
	get("/jobs?limit=0", 422)

	get("/watch-items", 200, `"application_id":"a1"`, `"gates":["IPK 3"]`, `"flow":"tes, wawancara"`, `"extra":{"positions":[1]}`)
	ids("/watch-items?status=skipped", "")
	if _, err := db.Exec(`INSERT INTO watch_items (id, company, role, status, snooze_until, deleted_at) VALUES
	 ('w2', 'c', 'r', 'pending', '2999-01-01', NULL), ('w3', 'c', 'r', 'pending', '2000-01-01', NULL),
	 ('w4', 'c', 'r', 'done', NULL, NULL), ('w5', 'c', 'r', 'pending', NULL, '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	ids("/watch-items?due=true", "w3 w1")
	ids("/watch-items", "w4 w3 w2 w1")
	get("/sessions/20260102-080000", 200, `"job_count":2`) // j4 is deleted
	if _, err := db.Exec(`DELETE FROM watch_items WHERE id IN ('w2', 'w3', 'w4', 'w5')`); err != nil {
		t.Fatal(err)
	}
	get("/watch-items/w1", 200, `"deadline":null`)
	get("/watch-items/nope", 404)

	ids("/applications", "a2 a1")
	get("/applications/a1", 200, `"phase":"interview"`, `"steps":[{"id":"s1"`, `"body":"catatan"`, `"documents":[]`)
	get("/applications/a2", 200, `"phase":"preparing"`, `"steps":[]`)
	get("/applications/nope", 404)

	ids("/events", "e2 e1")
	ids("/events?type=session.ingested", "e1")
	ids("/events?ref=job:j2", "e2")

	get("/stats", 200, `"jobs":{"total":3,"picked":1,"skipped":1,"no_verdict":1,"saved":1,"rejected":0,"picked_untriaged":0}`,
		`"watch_items":{"pending":1}`, `"active":{"interview":1,"preparing":1}`, `{"type":"job.triaged","actor":"evan","count":1}`)
	get("/openapi.json", 200, `"/api/v1/watch-items/{id}"`)
	get("/nope", 404)
}
