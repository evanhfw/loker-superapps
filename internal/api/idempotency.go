package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"io"
	"log/slog"
	"net/http"

	"loker/internal/service"
	"loker/internal/store"
)

// Problem types of Idempotency-Key.
const (
	typeKeyReused     = "/problems/idempotency-conflict"
	typeKeyInProgress = "/problems/idempotency-in-progress"
)

// buffered holds a response back until it is stored.
type buffered struct {
	http.ResponseWriter
	status int
	body   bytes.Buffer
}

func (b *buffered) WriteHeader(status int)      { b.status = status }
func (b *buffered) Write(p []byte) (int, error) { return b.body.Write(p) }

// idempotent replays the stored response of a POST repeated with the same
// Idempotency-Key (scoped per actor). Only successes are stored: a refused or failed
// command wrote nothing and may be retried under the same key.
func idempotent(db *sql.DB, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get("Idempotency-Key")
		if r.Method != http.MethodPost || key == "" {
			next.ServeHTTP(w, r)
			return
		}
		if len(key) > 255 {
			problem(w, http.StatusUnprocessableEntity, service.TypeInvalidInput, "Idempotency-Key is longer than 255 bytes")
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
		if err != nil {
			problem(w, http.StatusRequestEntityTooLarge, service.TypeInvalidInput, "cannot read the request body")
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		sum := sha256.Sum256([]byte(r.Method + "\n" + r.URL.RequestURI() + "\n" + r.Header.Get("If-Match") + "\n" + string(body)))
		hash, actor := hex.EncodeToString(sum[:]), Actor(r.Context())
		// A client that hangs up must not leave the key pending.
		ctx := context.WithoutCancel(r.Context())
		row, reserved, err := store.ReserveIdempotencyKey(ctx, db, actor, key, hash)
		switch {
		case err != nil:
			slog.Error("idempotency", "err", err)
			problem(w, http.StatusInternalServerError, "", "internal error")
		case reserved:
			done := false
			defer func() {
				if !done { // refused, failed or panicked
					if err := store.New(db).ReleaseIdempotencyKey(ctx, store.ReleaseIdempotencyKeyParams{Actor: actor, Key: key}); err != nil {
						slog.Error("idempotency release", "err", err)
					}
				}
			}()
			out := &buffered{ResponseWriter: w, status: http.StatusOK}
			next.ServeHTTP(out, r)
			if out.status < 300 {
				done = true // the command is committed: keep the key even if storing fails
				if err := store.CompleteIdempotency(ctx, db, actor, key, out.status, out.body.Bytes()); err != nil {
					slog.Error("idempotency complete", "err", err)
				}
			}
			w.WriteHeader(out.status)
			_, _ = w.Write(out.body.Bytes())
		case row.RequestHash != hash:
			problem(w, http.StatusConflict, typeKeyReused, "this Idempotency-Key was used for a different request")
		case !row.Status.Valid:
			problem(w, http.StatusConflict, typeKeyInProgress, "the first request with this Idempotency-Key has not finished")
		default:
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Idempotent-Replayed", "true")
			w.WriteHeader(int(row.Status.Int64))
			_, _ = w.Write(row.Response)
		}
	})
}
