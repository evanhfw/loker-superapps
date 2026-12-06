package service

import (
	"fmt"
	"net/http"
)

// Problem types (RFC 9457 "type"). They are part of the API contract.
const (
	TypeNotFound          = "/problems/not-found"
	TypeInvalidInput      = "/problems/invalid-input"
	TypeInvalidTransition = "/problems/invalid-transition"
	TypeVersionConflict   = "/problems/version-conflict"
)

// Error is a refused command, ready to become problem+json. Anything else a
// command returns is an internal error.
type Error struct {
	Type   string
	Status int
	Detail string
}

func (e *Error) Error() string { return e.Detail }

// Is matches by Type, so errors.Is(err, ErrNotFound) works whatever the detail.
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	return ok && t.Type == e.Type
}

// Targets for errors.Is.
var (
	ErrNotFound          = &Error{TypeNotFound, http.StatusNotFound, "not found"}
	ErrInvalidInput      = &Error{TypeInvalidInput, http.StatusUnprocessableEntity, "invalid input"}
	ErrInvalidTransition = &Error{TypeInvalidTransition, http.StatusConflict, "invalid transition"}
	ErrVersionConflict   = &Error{TypeVersionConflict, http.StatusPreconditionFailed, "version conflict"}
)

// VersionConflictError reports a stale expected version. errors.As also finds it as *Error.
type VersionConflictError struct {
	Ref               string // e.g. app:<id>
	Expected, Current int64
}

func (e *VersionConflictError) Error() string {
	return fmt.Sprintf("%s is at version %d, not %d", e.Ref, e.Current, e.Expected)
}

// Unwrap gives the problem+json form.
func (e *VersionConflictError) Unwrap() error {
	return &Error{TypeVersionConflict, http.StatusPreconditionFailed, e.Error()}
}

func refused(kind *Error, format string, args ...any) error {
	return &Error{kind.Type, kind.Status, fmt.Sprintf(format, args...)}
}

func invalid(format string, args ...any) error { return refused(ErrInvalidInput, format, args...) }

func badMove(format string, args ...any) error {
	return refused(ErrInvalidTransition, format, args...)
}
