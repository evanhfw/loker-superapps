package store

import (
	"context"
	"database/sql"
)

// ReserveIdempotencyKey claims (actor, key) for one request. When reserved is true
// the caller runs the request, then calls CompleteIdempotency, or
// ReleaseIdempotencyKey if the request failed and may be retried. Otherwise row is
// the earlier claim: a different RequestHash is a conflict, an invalid Status means
// it is still running, else Status and Response are replayed.
//
// db must not be a *sql.DB while the same goroutine holds a transaction (one connection).
//
// shortcut: a crash between reserve and complete leaves the key pending until
// PurgeIdempotencyKeys removes it; add a lease if clients ever get stuck on that.
func ReserveIdempotencyKey(ctx context.Context, db DBTX, actor, key, requestHash string) (row IdempotencyKey, reserved bool, err error) {
	q := New(db)
	n, err := q.InsertIdempotencyKey(ctx, InsertIdempotencyKeyParams{Actor: actor, Key: key, RequestHash: requestHash})
	if err != nil {
		return row, false, err
	}
	row, err = q.GetIdempotencyKey(ctx, GetIdempotencyKeyParams{Actor: actor, Key: key})
	return row, n == 1, err
}

// CompleteIdempotency stores the response of a reserved key; sql.ErrNoRows if it is not pending.
func CompleteIdempotency(ctx context.Context, db DBTX, actor, key string, status int, response []byte) error {
	n, err := New(db).CompleteIdempotencyKey(ctx, CompleteIdempotencyKeyParams{
		Status: sql.NullInt64{Int64: int64(status), Valid: true}, Response: response, Actor: actor, Key: key,
	})
	if err == nil && n == 0 {
		err = sql.ErrNoRows
	}
	return err
}
