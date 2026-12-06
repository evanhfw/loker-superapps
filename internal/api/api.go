// Package api serves the HTTP API and the UI.
package api

import (
	"database/sql"
	"io"
	"io/fs"
	"net/http"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"loker/internal/service"
)

// Config is what the handler needs.
type Config struct {
	DB       *sql.DB
	Service  *service.Service
	UI       fs.FS
	Port     string          // listening port, part of the allowed Host and Origin values
	StateDir string          // loker_state folder for sessions:ingest (read only)
	Done     <-chan struct{} // closed on shutdown; ends the event streams

	Chat bool // a worker runs Hermes tasks; without it commands that need one are refused

	Heartbeat time.Duration // of event streams; 0 means 15s
}

// New returns the handler for /healthz, /api/v1 and the static UI, behind the checks of docs 9.
func New(c Config) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, "ok\n")
	})
	cfg := huma.DefaultConfig("Loker", "1")
	cfg.OpenAPIPath = "/api/v1/openapi"
	cfg.DocsPath = "" // the docs page loads scripts from a CDN
	cfg.SchemasPath = "/api/v1/schemas"
	api := huma.NewAPI(cfg, colonAdapter{humago.NewAdapter(mux, "")})
	register(api, c.DB)
	registerWrite(api, c)
	registerChat(api, c)
	mux.Handle("GET /api/v1/events/stream", newStream(c))
	mux.HandleFunc("GET /api/v1/", func(w http.ResponseWriter, _ *http.Request) {
		problem(w, http.StatusNotFound, service.TypeNotFound, "no such endpoint")
	})
	mux.Handle("GET /", http.FileServerFS(c.UI))
	return authenticate(c.DB, c.Port, idempotent(c.DB, colonRoutes(mux)))
}

// ServeMux cannot match "{id}:triage", so "x:cmd" is routed as "x/~cmd"; the OpenAPI
// document keeps the contract's spelling.
func colonPath(p string) string {
	i := strings.LastIndexByte(p, '/') + 1
	return p[:i] + strings.Replace(p[i:], ":", "/~", 1)
}

type colonAdapter struct{ huma.Adapter }

func (a colonAdapter) Handle(op *huma.Operation, h func(huma.Context)) {
	routed := *op
	routed.Path = colonPath(op.Path)
	a.Adapter.Handle(&routed, h)
}

func colonRoutes(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/v1/") {
			r = r.Clone(r.Context())
			r.URL.Path, r.URL.RawPath = colonPath(r.URL.Path), ""
		}
		next.ServeHTTP(w, r)
	})
}

// huma's own errors (validation, reads of missing rows) get the same stable types.
func init() {
	base := huma.NewError
	huma.NewError = func(status int, msg string, errs ...error) huma.StatusError {
		err := base(status, msg, errs...)
		if m, ok := err.(*huma.ErrorModel); ok {
			switch status {
			case http.StatusNotFound:
				m.Type = service.TypeNotFound
			case http.StatusBadRequest, http.StatusUnprocessableEntity:
				m.Type = service.TypeInvalidInput
			}
		}
		return err
	}
}
