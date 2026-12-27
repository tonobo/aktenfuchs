package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/tenancy"
)

const (
	// APIPrefix is put in front of the paths given to Handle.
	APIPrefix = "/api/v1"

	defaultBodyLimit = 2 << 20

	// How long a request body may take: small ones in all, large ones between
	// two reads.
	bodyTimeout = time.Minute

	// Far above what the web app needs. Public routes count per address.
	userPerSecond, userBurst           = 100, 600
	anonymousPerSecond, anonymousBurst = 10, 200
	// Programs of a person count apart, so that they cannot shut the web app out.
	programPerSecond, programBurst = 10, 200
	// The part of an IPv6 address that is one sender.
	senderBits = 64

	contentSecurityPolicy = "default-src 'self'; script-src 'self' 'wasm-unsafe-eval'; style-src 'self' 'unsafe-inline'; " +
		"img-src 'self' data: blob:; font-src 'self' data:; media-src 'self' blob:; worker-src 'self' blob:; frame-src 'self' blob:; " +
		"connect-src 'self'; object-src 'none'; base-uri 'self'; form-action 'self'; frame-ancestors 'self'"
)

type access int

const (
	accessSession access = iota
	accessPublic
	accessToken
)

type routeOptions struct {
	access    access
	admin     bool
	absolute  bool
	streaming bool
	cross     bool
	bodyLimit int64
	actor     ActorFunc
}

// ActorFunc finds out who sends a request. It may set headers of the answer.
type ActorFunc func(w http.ResponseWriter, r *http.Request) (tenancy.Actor, error)

// Route is what the tests of the doors know about a route.
type Route struct {
	Pattern string // method and whole path
	Public  bool   // the handler itself checks who is there
	Token   bool   // wants an API token instead of a session
}

// RouteOpt changes a route.
type RouteOpt func(*routeOptions)

// Public lets everybody in. The context has no actor.
func Public() RouteOpt { return func(o *routeOptions) { o.access = accessPublic } }

// BearerToken wants a token instead of a session; find says whose it is.
func BearerToken(find ActorFunc) RouteOpt {
	return func(o *routeOptions) { o.access, o.actor = accessToken, find }
}

// CrossOrigin accepts requests from pages of other sites. It is only for routes
// that do not look at the session.
func CrossOrigin() RouteOpt { return func(o *routeOptions) { o.cross = true } }

// InstanceAdmin lets only instance admins in.
func InstanceAdmin() RouteOpt { return func(o *routeOptions) { o.admin = true } }

// Absolute takes the path as it is, without APIPrefix.
func Absolute() RouteOpt { return func(o *routeOptions) { o.absolute = true } }

// Streaming is for event streams: their duration says nothing about speed.
func Streaming() RouteOpt { return func(o *routeOptions) { o.streaming = true } }

// BodyLimit replaces the limit of 2 MiB for the request body. 0 means none;
// then the handler must check sizes itself.
func BodyLimit(n int64) RouteOpt { return func(o *routeOptions) { o.bodyLimit = n } }

// Handle adds a route. pattern is a ServeMux pattern with method, and the path
// lies below /api/v1: "GET /documents/{id}". The caller must be logged in unless
// an option says otherwise; the handler's context then has the tenancy.Actor. A
// returned error becomes the error body of docs/api.md. Mistakes in patterns
// are reported by Err.
func (a *App) Handle(pattern string, h httpx.HandlerFunc, opts ...RouteOpt) {
	o := routeOptions{bodyLimit: defaultBodyLimit}
	for _, opt := range opts {
		opt(&o)
	}
	method, path, ok := strings.Cut(pattern, " ")
	if !ok || !strings.HasPrefix(path, "/") {
		a.errs = append(a.errs, fmt.Errorf("route %q: want a method and a path", pattern))
		return
	}
	if !o.absolute {
		path = APIPrefix + path
	}
	route := method + " " + path
	if o.cross {
		if o.access == accessSession {
			a.errs = append(a.errs, fmt.Errorf("route %q: other sites must not use a session", route))
			return
		}
		a.crossOrigin = append(a.crossOrigin, route)
	}

	handler := httpx.Handler(a.Log, func(w http.ResponseWriter, r *http.Request) error {
		if r.Body != nil && r.Body != http.NoBody {
			r.Body = newTimedBody(w, r.Body, a.bodyTimeout, o.bodyLimit != defaultBodyLimit)
		}
		if o.bodyLimit > 0 {
			r.Body = http.MaxBytesReader(w, r.Body, o.bodyLimit)
		}
		if o.access == accessPublic {
			if !a.anonymous.Allow(httpx.Network(a.Auth.ClientIP(r), senderBits)) {
				a.Metrics.RateLimited.WithLabelValues("address").Inc()
				return httpx.ErrRateLimited
			}
			return h(w, r)
		}
		var actor tenancy.Actor
		var err error
		limit := a.users
		if o.access == accessToken {
			limit = a.programs
			actor, err = a.byToken(w, r, o.actor)
		} else {
			actor, err = a.Auth.Authenticate(w, r)
		}
		if err != nil {
			return err
		}
		if !limit.Allow(string(actor.UserID)) {
			a.Metrics.RateLimited.WithLabelValues("user").Inc()
			return httpx.ErrRateLimited
		}
		if o.admin && !actor.InstanceAdmin {
			return httpx.ErrForbidden
		}
		return h(w, r.WithContext(tenancy.With(r.Context(), actor)))
	})

	a.routes = append(a.routes, Route{Pattern: route, Public: o.access == accessPublic, Token: o.access == accessToken})
	defer func() { // ServeMux panics on conflicts
		if p := recover(); p != nil {
			a.errs = append(a.errs, fmt.Errorf("route %q: %v", route, p))
		}
	}()
	if o.access == accessSession && !o.streaming {
		a.handleInner(route, h, o.admin)
	}
	a.Mux.HandleFunc(route, func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w}
		if !o.streaming {
			a.Metrics.HTTPInFlight.Inc()
			defer a.Metrics.HTTPInFlight.Dec()
		}
		defer func() {
			a.Metrics.HTTPRequests.WithLabelValues(r.Method, path, strconv.Itoa(rec.code())).Inc()
			if !o.streaming {
				a.Metrics.HTTPDuration.WithLabelValues(r.Method, path).Observe(time.Since(start).Seconds())
			}
			a.Log.DebugContext(r.Context(), "request", "method", r.Method, "path", r.URL.Path, "status", rec.code(), "duration", time.Since(start))
		}()
		handler.ServeHTTP(rec, r)
	})
}

// byToken finds the actor of a bearer token, and ends the guessing.
func (a *App) byToken(w http.ResponseWriter, r *http.Request, find ActorFunc) (tenancy.Actor, error) {
	token, network := r.Header.Get("Authorization"), httpx.Network(a.Auth.ClientIP(r), senderBits)
	if token == "" { // no guess, only the question where to sign in
		return find(w, r)
	}
	if !a.tokens.open(network, token) {
		a.Metrics.RateLimited.WithLabelValues("address").Inc()
		return tenancy.Actor{}, httpx.ErrRateLimited
	}
	actor, err := find(w, r)
	switch {
	case err == nil:
		a.tokens.wasRight(token)
	case errors.Is(err, httpx.ErrUnauthorized):
		a.tokens.wrong.Allow(network)
	}
	return actor, err
}

// Charge counts n more requests of the program that acts in ctx, for a route
// with BearerToken that takes several at once.
func (a *App) Charge(ctx context.Context, n int) error {
	actor, _ := tenancy.For(ctx)
	if n > 0 && !a.programs.AllowN(string(actor.UserID), n) {
		a.Metrics.RateLimited.WithLabelValues("user").Inc()
		return httpx.ErrRateLimited
	}
	return nil
}

// Routes returns everything added with Handle.
func (a *App) Routes() []Route { return a.routes }

// timedBody limits how long reading a body may take. The deadline goes when the
// body ends, because it would also end the wait for a slow handler.
type timedBody struct {
	io.ReadCloser
	conn    *http.ResponseController
	timeout time.Duration
	rolling bool
}

func newTimedBody(w http.ResponseWriter, body io.ReadCloser, timeout time.Duration, rolling bool) *timedBody {
	b := &timedBody{ReadCloser: body, conn: http.NewResponseController(w), timeout: timeout, rolling: rolling}
	_ = b.conn.SetReadDeadline(time.Now().Add(b.timeout)) // recorders in tests cannot
	return b
}

func (b *timedBody) Read(p []byte) (int, error) {
	if b.rolling {
		_ = b.conn.SetReadDeadline(time.Now().Add(b.timeout))
	}
	n, err := b.ReadCloser.Read(p)
	if err == io.EOF { // after other errors the server still reads the rest
		_ = b.conn.SetReadDeadline(time.Time{})
	}
	return n, err
}

// Handler returns the whole web server: routes, user interface and the
// protections around them.
func (a *App) Handler() http.Handler {
	cross := http.NewCrossOriginProtection()
	if err := cross.AddTrustedOrigin(a.Config.BaseURL); err != nil {
		a.Log.Error("base URL is no origin", "err", err)
	}
	// Other apps post here through the browser; the answer is only a redirect.
	cross.AddInsecureBypassPattern("POST /share-target")
	for _, route := range a.crossOrigin {
		cross.AddInsecureBypassPattern(route)
	}
	cross.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpx.WriteError(w, r, a.Log, httpx.ErrForbidden.With("The request comes from another site."))
	}))
	return recoverPanics(a.Log, a.Metrics.HTTPPanics, a.securityHeaders(cross.Handler(a.Mux)))
}

func (a *App) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", contentSecurityPolicy)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("X-Frame-Options", "SAMEORIGIN")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Permissions-Policy", "camera=(self), microphone=(), geolocation=(), payment=(), usb=()")
		if a.Config.Secure() {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		next.ServeHTTP(w, r)
	})
}

func recoverPanics(log *slog.Logger, count prometheus.Counter, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := &statusRecorder{ResponseWriter: w}
		defer func() {
			p := recover()
			if p == nil {
				return
			}
			if p == http.ErrAbortHandler {
				panic(p)
			}
			count.Inc()
			log.ErrorContext(r.Context(), "panic in handler", "path", r.URL.Path, "panic", p, "stack", string(debug.Stack()))
			if rec.status != 0 {
				panic(http.ErrAbortHandler) // half an answer is out; cut the connection
			}
			httpx.WriteError(w, r, log, fmt.Errorf("panic: %v", p))
		}()
		next.ServeHTTP(rec, r)
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) code() int {
	if s.status == 0 {
		return http.StatusOK
	}
	return s.status
}

func (s *statusRecorder) WriteHeader(code int) {
	if s.status == 0 && code >= 200 {
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	return s.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController flush.
func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }
