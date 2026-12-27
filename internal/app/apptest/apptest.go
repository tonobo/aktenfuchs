// Package apptest runs the application against a test database, so that modules
// can be tested through their routes, as different users, with working jobs.
package apptest

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/auth"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/jobs"
	"aktenfuchs/internal/model"
)

const waitLimit = 20 * time.Second

// Options describe the application under test.
type Options struct {
	// Modules are the Register functions to use. Leave out what you do not
	// need: a missing service returns app.ErrUnavailable. For stand-ins pass a
	// function that calls a.Services.Set...
	Modules []func(*app.App) error
	// Config may change the settings before anything is built.
	Config func(*config.Config)
	// Jobs also runs the job queue, with short pauses.
	Jobs bool
	// Events also polls for events, needed only for GET /events.
	Events bool
	// Requests is how many a person may make at once, 0 for the usual number.
	Requests int
}

// Server is a running application with fixtures: s.User, s.Document, s.Exec
// and so on come from dbtest.Env.
type Server struct {
	*dbtest.Env
	App *app.App
	URL string
	t   testing.TB
}

// Client makes requests as one user, or as nobody.
type Client struct {
	*http.Client
	URL    string // base, without /api/v1
	cookie *http.Cookie
	t      testing.TB
}

// New starts the application. Everything ends with the test.
func New(t testing.TB, o Options) *Server {
	t.Helper()
	env := dbtest.NewEnv(t)
	cfg := &config.Config{
		DatabaseURL: env.DSN, MigrateDatabaseURL: env.MigrateDSN, DatabaseMaxConns: 4,
		Listen: "127.0.0.1:0", MetricsListen: "off", BaseURL: "http://localhost",
		SecretKey: bytes.Repeat([]byte{7}, 32), SessionTTL: time.Hour, OIDCGroupsTTL: 30 * 24 * time.Hour, LocalLogin: true, MCPOAuth: true,
		OCRProvider: config.OCRTesseract, TempDir: t.TempDir(), ExportDir: t.TempDir(),
		MaxUpload: 100 << 20, JobWorkers: 2, AIRequestsMin: 6000, EURPerUSD: 0.9,
		ModelChat: "chat", ModelExtract: "extract", ModelSort: "extract", ModelEmbed: "embed", ModelOCR: "ocr", EffortChat: "low", EffortExtract: "low", EffortSort: "low",
	}
	if o.Config != nil {
		o.Config(cfg)
	}
	out := &testWriter{t: t}
	t.Cleanup(out.close) // runs last
	log := slog.New(slog.NewTextHandler(out, nil))
	a, err := app.New(t.Context(), cfg, log, app.Options{
		Jobs: jobs.Options{Poll: 20 * time.Millisecond, Grace: time.Second, Backoff: func(int) time.Duration { return 20 * time.Millisecond }},
		Auth: []auth.Option{auth.WithIterations(10)}, Requests: o.Requests,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	for _, register := range o.Modules {
		if err := register(a); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.Err(); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(a.Handler())
	t.Cleanup(srv.Close)

	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	t.Cleanup(func() { cancel(); wg.Wait() }) // before the server: ends open streams
	run := func(fn func(context.Context) error) {
		wg.Go(func() {
			if err := fn(ctx); err != nil {
				t.Error(err)
			}
		})
	}
	if o.Jobs {
		run(a.Jobs.Run)
	}
	if o.Events {
		run(a.Events.Run)
	}
	return &Server{Env: env, App: a, URL: srv.URL, t: t}
}

// Anonymous returns a client without a session.
func (s *Server) Anonymous() *Client {
	return &Client{Client: &http.Client{Timeout: time.Minute,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, URL: s.URL, t: s.t}
}

// As returns a client with a session of the user.
func (s *Server) As(p dbtest.Person) *Client {
	s.t.Helper()
	w := httptest.NewRecorder()
	if err := s.App.Auth.StartSession(context.Background(), w, p.ID); err != nil {
		s.t.Fatal(err)
	}
	c := s.Anonymous()
	c.cookie = w.Result().Cookies()[0]
	return c
}

// WithCookie returns a client with a session cookie from somewhere else.
func (s *Server) WithCookie(cookie *http.Cookie) *Client {
	c := s.Anonymous()
	c.cookie = cookie
	return c
}

// Context returns a context acting as the user, for calling services.
func (s *Server) Context(p dbtest.Person) context.Context { return s.Env.As(p.ID) }

// WaitForJobs waits until no job is queued or running. Jobs in the distant
// future do not count.
func (s *Server) WaitForJobs() {
	s.t.Helper()
	s.Eventually("jobs to finish", func() bool {
		return dbtest.Get[int](s.Env, `select count(*) from jobs where state = 'running' or (state = 'queued' and run_at < now() + interval '10 seconds')`) == 0
	})
}

// HasMetrics fails the test if one of the lines, or beginnings of lines, is
// missing in the metrics.
func (s *Server) HasMetrics(want ...string) {
	s.t.Helper()
	w := httptest.NewRecorder()
	s.App.Metrics.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	for _, line := range want {
		if !strings.Contains(w.Body.String(), "\naktenfuchs_"+line) {
			s.t.Errorf("no metric %s", line)
		}
	}
}

// Eventually fails the test if ok stays false.
func (s *Server) Eventually(what string, ok func() bool) {
	s.t.Helper()
	for end := time.Now().Add(waitLimit); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if ok() {
			return
		}
	}
	s.t.Fatalf("timeout waiting for %s", what)
}

// Request sends a request to a path below /api/v1. The caller closes the body.
func (c *Client) Request(method, path string, body io.Reader, header http.Header) *http.Response {
	c.t.Helper()
	return c.Raw(method, app.APIPrefix+path, body, header)
}

// Raw sends a request to an absolute path. The caller closes the body.
func (c *Client) Raw(method, path string, body io.Reader, header http.Header) *http.Response {
	c.t.Helper()
	r, err := http.NewRequest(method, c.URL+path, body)
	if err != nil {
		c.t.Fatal(err)
	}
	for k, v := range header {
		r.Header[k] = v
	}
	if c.cookie != nil {
		r.AddCookie(c.cookie)
	}
	resp, err := c.Do(r)
	if err != nil {
		c.t.Fatal(err)
	}
	return resp
}

// JSON sends in as JSON, unless it is nil, and reads the answer into out,
// unless that is nil. It returns the status and, for an error, its code.
func (c *Client) JSON(method, path string, in, out any) (status int, code string) {
	c.t.Helper()
	var body io.Reader
	header := http.Header{}
	if in != nil {
		b, err := model.MarshalJSON(in)
		if err != nil {
			c.t.Fatal(err)
		}
		body = bytes.NewReader(b)
		header.Set("Content-Type", "application/json")
	}
	resp := c.Request(method, path, body, header)
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		c.t.Fatal(err)
	}
	if resp.StatusCode >= 400 {
		var e struct{ Error struct{ Code string } }
		if err := json.Unmarshal(b, &e); err != nil || e.Error.Code == "" {
			c.t.Errorf("%s %s: %d without error body: %.200s", method, path, resp.StatusCode, b)
		}
		return resp.StatusCode, e.Error.Code
	}
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			c.t.Fatalf("%s %s: %v: %.200s", method, path, err, b)
		}
	}
	return resp.StatusCode, ""
}

// Get reads a JSON answer and fails the test unless the status is 200.
func Get[T any](c *Client, path string) (v T) {
	c.t.Helper()
	if status, code := c.JSON("GET", path, nil, &v); status != http.StatusOK {
		c.t.Fatalf("GET %s: %d %s", path, status, code)
	}
	return v
}

// testWriter shows the application's log only with the test's output.
type testWriter struct {
	mu sync.Mutex
	t  testing.TB
}

func (w *testWriter) Write(b []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.t != nil {
		w.t.Logf("%s", bytes.TrimRight(b, "\n"))
	}
	return len(b), nil
}

// close drops what comes later; logging after the end of a test panics.
func (w *testWriter) close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.t = nil
}
