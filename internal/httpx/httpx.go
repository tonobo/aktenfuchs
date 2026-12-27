// Package httpx has the small helpers every HTTP handler uses: JSON in and
// out, the error body of docs/api.md, paging and server-sent events.
package httpx

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"aktenfuchs/internal/db"
	"aktenfuchs/internal/model"
)

const (
	maxJSONBody  = 1 << 20
	defaultLimit = 50
	maxLimit     = 200
)

// Ready-made errors. Use With to say more.
var (
	ErrBadRequest   = &Error{Status: http.StatusBadRequest, Code: "bad_request", Message: "The request is not valid."}
	ErrUnauthorized = &Error{Status: http.StatusUnauthorized, Code: "unauthorized", Message: "Please log in."}
	ErrForbidden    = &Error{Status: http.StatusForbidden, Code: "forbidden", Message: "You may not do this."}
	// ErrApprovalPending: the login is right, but nobody has let the person in yet.
	ErrApprovalPending = &Error{Status: http.StatusForbidden, Code: "approval_pending", Message: "An administrator still has to let you in."}
	// ErrSignInAgain: the token is right, but the person has not logged in for too long.
	ErrSignInAgain   = &Error{Status: http.StatusUnauthorized, Code: "sign_in_again", Message: "Sign in to aktenfuchs again in the browser, then this works again."}
	ErrNotFound      = &Error{Status: http.StatusNotFound, Code: "not_found", Message: "Not found."}
	ErrPartWithoutAI = &Error{Status: http.StatusConflict, Code: "part_without_ai", Message: "A part of the document is without AI."}
	ErrPartOfStack   = &Error{Status: http.StatusConflict, Code: "part_of_stack", Message: "The document is a part of another one. Take that apart first."}
	ErrConflict      = &Error{Status: http.StatusConflict, Code: "conflict", Message: "This conflicts with existing data."}
	ErrTooLarge      = &Error{Status: http.StatusRequestEntityTooLarge, Code: "too_large", Message: "This is too large."}
	ErrUnprocessable = &Error{Status: http.StatusUnprocessableEntity, Code: "unprocessable", Message: "The values are not valid."}
	ErrRateLimited   = &Error{Status: http.StatusTooManyRequests, Code: "rate_limited", Message: "Too many requests, please wait."}
	ErrUnavailable   = &Error{Status: http.StatusServiceUnavailable, Code: "unavailable", Message: "This is not available right now."}
	// ErrTryLater: nothing is wrong with the request, but the database is away.
	ErrTryLater = &Error{Status: http.StatusServiceUnavailable, Code: "try_later", Message: "The server has a problem right now. Please try again later."}
	errInternal = &Error{Status: http.StatusInternalServerError, Code: "internal", Message: "Something went wrong."}
)

// Error is an error with a defined answer. Its text goes to the client.
type Error struct {
	Status  int
	Code    string
	Message string
	Fields  map[string]string
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

// Is makes errors made by With and Invalid equal to the ready-made ones.
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	return ok && t.Code == e.Code
}

// With returns a copy of e with its own message.
func (e *Error) With(format string, args ...any) *Error {
	c := *e
	c.Message = fmt.Sprintf(format, args...)
	return &c
}

// Invalid reports wrong fields: name, reason, name, reason, ... Reasons are
// short codes such as "required" or "invalid".
func Invalid(pairs ...string) *Error {
	e := *ErrUnprocessable
	e.Fields = make(map[string]string, len(pairs)/2)
	for i := 0; i+1 < len(pairs); i += 2 {
		e.Fields[pairs[i]] = pairs[i+1]
	}
	return &e
}

// HandlerFunc is a handler that may fail. It must not return an error after it
// has started to write the answer.
type HandlerFunc func(w http.ResponseWriter, r *http.Request) error

// Handler turns h into an http.Handler that answers errors as JSON.
func Handler(log *slog.Logger, h HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := h(w, r); err != nil {
			WriteError(w, r, log, err)
		}
	})
}

// JSON writes v with the given status. Nil slices become [], nil maps {}.
func JSON(w http.ResponseWriter, status int, v any) error {
	b, err := model.MarshalJSON(v)
	if err != nil {
		return fmt.Errorf("encode answer: %w", err)
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if w.Header().Get("Cache-Control") == "" {
		w.Header().Set("Cache-Control", "no-store")
	}
	w.WriteHeader(status)
	_, _ = w.Write(append(b, '\n')) // the client is gone, nobody to tell
	return nil
}

// NoContent answers 204.
func NoContent(w http.ResponseWriter) error {
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// Decode reads a JSON body of at most 1 MiB. Unknown fields are an error, so
// that a typo in a client does not go unnoticed.
func Decode[T any](r *http.Request) (T, error) {
	var v T
	d := json.NewDecoder(http.MaxBytesReader(nil, r.Body, maxJSONBody))
	d.DisallowUnknownFields()
	if err := d.Decode(&v); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return v, ErrTooLarge
		}
		return v, ErrBadRequest.With("The body is not valid: %v", err)
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return v, ErrBadRequest.With("The body has more than one value.")
	}
	return v, nil
}

// WriteError answers err. Errors without a defined answer are logged and
// reported as "internal".
func WriteError(w http.ResponseWriter, r *http.Request, log *slog.Logger, err error) {
	e := FromError(err)
	if e.Status >= http.StatusInternalServerError && r.Context().Err() == nil {
		log.ErrorContext(r.Context(), "request failed", "method", r.Method, "path", r.URL.Path, "status", e.Status, "err", err)
	}
	type body struct {
		Code    string            `json:"code"`
		Message string            `json:"message"`
		Fields  map[string]string `json:"fields,omitempty"`
	}
	_ = JSON(w, e.Status, map[string]body{"error": {e.Code, e.Message, e.Fields}})
}

// FromError finds the answer for err. Database errors map to what they mean for
// the client: no row is not_found, a policy violation is forbidden, a duplicate
// is conflict. A database that is away or full is try_later, never internal:
// clients then keep what they have.
func FromError(err error) *Error {
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return ErrTooLarge
	}
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		switch pe.Code {
		case "22021", "22P05": // text with NUL or broken characters
			return ErrBadRequest.With("There are characters that cannot be stored.")
		case "42501": // insufficient_privilege, row-level security
			return ErrForbidden
		case "P0002": // no_data_found, raised by app_* functions
			return ErrNotFound
		case "23505", "23503", "23001": // unique, foreign key, restrict
			return ErrConflict
		case "23514", "23502", "22P02", "22007", "22008", "22003": // check, not null, bad text, date, range
			return ErrUnprocessable
		case "40P01", "40001": // deadlock_detected, serialization_failure
			return ErrConflict.With("Somebody changed this at the same moment. Please try again.")
		case "25006", "57P01", "57P02", "57P03", "57P05": // read only, shutting down, crashed, starting, closed while idle
			return ErrTryLater
		}
		switch pe.Code[:min(2, len(pe.Code))] {
		case "08", "53": // connection, no room or memory left
			return ErrTryLater
		}
	}
	if errors.Is(err, db.ErrUnreachable) {
		return ErrTryLater
	}
	return errInternal
}

// PathID reads an id from the path. A malformed id is not_found.
func PathID(r *http.Request, name string) (model.ID, error) {
	id, err := model.ParseID(r.PathValue(name))
	if err != nil {
		return "", ErrNotFound
	}
	return id, nil
}

// QueryID reads an optional id from the query.
func QueryID(r *http.Request, name string) (model.ID, error) {
	var id model.ID
	if err := id.UnmarshalText([]byte(r.URL.Query().Get(name))); err != nil {
		return "", ErrBadRequest.With("%s is not an id.", name)
	}
	return id, nil
}

// Limit reads the page size: 50 if absent, at most 200.
func Limit(r *http.Request) (int, error) {
	s := r.URL.Query().Get("limit")
	if s == "" {
		return defaultLimit, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 {
		return 0, ErrBadRequest.With("limit is not a positive number.")
	}
	return min(n, maxLimit), nil
}

// EncodeCursor packs the sort key of the last item into an opaque cursor.
func EncodeCursor(v any) *string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err) // sort keys are plain values
	}
	s := base64.RawURLEncoding.EncodeToString(b)
	return &s
}

// DecodeCursor reads the cursor of the request into v. ok is false on the
// first page.
func DecodeCursor(r *http.Request, v any) (ok bool, err error) {
	s := r.URL.Query().Get("cursor")
	if s == "" {
		return false, nil
	}
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err == nil {
		err = json.Unmarshal(b, v)
	}
	if err != nil {
		return false, ErrBadRequest.With("The cursor is not valid.")
	}
	return true, nil
}
