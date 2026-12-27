package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/tenancy"
)

// Request is a call of one of our own routes, below APIPrefix.
type Request struct {
	Method string          `json:"method"`
	Path   string          `json:"path"`
	Body   json.RawMessage `json:"body,omitempty"`
}

// NewRequest makes one. body may be nil.
func NewRequest(method, path string, body any) (Request, error) {
	r := Request{Method: method, Path: path}
	if body == nil {
		return r, nil
	}
	b, err := model.MarshalJSON(body)
	r.Body = b
	return r, err
}

// Call does what a person can do in the user interface, through the same door:
// the handler of the route runs with the actor of ctx and checks everything as
// for a request from outside. It is for code that acts for a person who is
// there. Only routes that want a session and do not stream can be called. The
// answer is the body; an error is that of the handler.
func (a *App) Call(ctx context.Context, c Request) ([]byte, error) {
	actor, ok := tenancy.For(ctx)
	if !ok || actor.UserID == "" || actor.OnlyReads {
		return nil, httpx.ErrForbidden
	}
	r, err := http.NewRequestWithContext(ctx, c.Method, APIPrefix+c.Path, bytes.NewReader(c.Body))
	if err != nil {
		return nil, fmt.Errorf("inner request: %w", err)
	}
	if len(c.Body) > 0 {
		r.Header.Set("Content-Type", "application/json")
	}
	w := &innerAnswer{header: http.Header{}}
	_, pattern := a.inner.Handler(r)
	if pattern == "" { // also for an address that would only be sent elsewhere
		return nil, fmt.Errorf("inner request: no route for %s", c.Method)
	}
	a.inner.ServeHTTP(w, r) // sets the values of the path, which the handler alone does not get
	return w.body.Bytes(), w.err
}

// handleInner makes a route available to Call.
func (a *App) handleInner(route string, h httpx.HandlerFunc, admin bool) {
	a.inner.HandleFunc(route, func(w http.ResponseWriter, r *http.Request) {
		answer, ok := w.(*innerAnswer)
		if !ok { // ServeMux answers strange paths itself
			return
		}
		if actor, _ := tenancy.For(r.Context()); admin && !actor.InstanceAdmin {
			answer.err = httpx.ErrForbidden
			return
		}
		answer.err = h(w, r)
	})
}

type innerAnswer struct {
	header http.Header
	body   bytes.Buffer
	err    error
}

func (w *innerAnswer) Header() http.Header         { return w.header }
func (w *innerAnswer) Write(b []byte) (int, error) { return w.body.Write(b) }
func (w *innerAnswer) WriteHeader(status int) {
	if status >= http.StatusMultipleChoices && w.err == nil {
		w.err = errors.New("inner request: unexpected status " + http.StatusText(status))
	}
}
