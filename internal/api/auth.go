package api

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"loker/internal/store"
)

type actorKey struct{}

// Actor returns the authenticated actor of the request, or "" for an anonymous read.
func Actor(ctx context.Context) string {
	name, _ := ctx.Value(actorKey{}).(string)
	return name
}

// HashToken is the form in which tokens are stored in actors.token_hash.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// publicHost is the name the reverse proxy serves the app under (docs 9).
var publicHost = cmp.Or(os.Getenv("LOKER_PUBLIC_HOST"), "loker.example.com")

// authenticate applies docs 9. Every request must name an allowed Host (against DNS
// rebinding). A request with Authorization needs a valid bearer token and acts as its
// actor. Without it, reads are anonymous and writes need an allowed Origin (against
// cross-site requests) and act as evan.
func authenticate(db *sql.DB, port string, next http.Handler) http.Handler {
	local := []string{"127.0.0.1:" + port, "localhost:" + port}
	hosts := append([]string{publicHost}, local...)
	origins := []string{"https://" + publicHost, "http://" + local[0], "http://" + local[1]}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !slices.Contains(hosts, strings.ToLower(r.Host)) {
			problem(w, http.StatusForbidden, "/problems/forbidden-host", "this host name is not served")
			return
		}
		as := func(name string) {
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), actorKey{}, name)))
		}
		header := r.Header.Values("Authorization")
		if len(header) == 0 {
			switch {
			case r.Method == http.MethodGet || r.Method == http.MethodHead:
				next.ServeHTTP(w, r)
			case slices.Contains(origins, r.Header.Get("Origin")):
				as("evan")
			default:
				problem(w, http.StatusForbidden, "/problems/forbidden-origin", "a write without a token needs an allowed Origin")
			}
			return
		}
		var scheme, token string
		if len(header) == 1 {
			scheme, token, _ = strings.Cut(header[0], " ")
		}
		if !strings.EqualFold(scheme, "Bearer") || token == "" {
			unauthorized(w)
			return
		}
		name, err := store.New(db).GetActorByTokenHash(r.Context(), sql.NullString{String: HashToken(token), Valid: true})
		switch {
		case errors.Is(err, sql.ErrNoRows):
			unauthorized(w)
		case err != nil:
			slog.Error("auth", "err", err)
			problem(w, http.StatusInternalServerError, "", "internal error")
		default:
			as(name)
		}
	})
}

func unauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", "Bearer")
	problem(w, http.StatusUnauthorized, "/problems/unauthorized", "a valid bearer token is required")
}

// problem writes an RFC 9457 error outside of huma handlers.
func problem(w http.ResponseWriter, status int, kind, detail string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(huma.ErrorModel{Type: kind, Title: http.StatusText(status), Status: status, Detail: detail})
}
