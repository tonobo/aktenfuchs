// Package fakeai imitates the AI providers for tests and the demo: the chat
// completions and embeddings of Hetzner Inference and the OCR of Mistral. The
// answers are made by rules from the request itself, so they are always the
// same, make sense for German and English letters and need no network. It is a
// library, not a module.
//
//	fake, err := fakeai.Start("127.0.0.1:0", fakeai.Options{})
//	defer fake.Close()
//	fake.Configure(cfg) // before app.New or modules.New
//
// It is as strict as the real services where that finds mistakes: unknown
// models, a missing token, linked images and requests without a user message
// are refused.
package fakeai

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"aktenfuchs/internal/ai/tesseract"
	"aktenfuchs/internal/config"
)

const (
	apiKey   = "fake-key" //nolint:gosec // opens nothing
	maxBody  = 32 << 20   // Hetzner's limit
	maxOCR   = 70 << 20   // 50 MB as base64
	keepLog  = 500        // requests
	dims     = 1024
	control  = "/_fake/"
	pathChat = "/v1/chat/completions"
	pathEmb  = "/v1/embeddings"
	pathOCR  = "/v1/ocr"
)

// Options change how the fake answers. The zero value is right for tests.
type Options struct {
	// Pause is the time between two pieces of a streamed answer. The demo sets
	// about 25 ms, so that one can watch the answer grow.
	Pause time.Duration
	// Known are the true texts of pages that will be scanned. OCR runs
	// Tesseract and, if the result resembles one of them, returns that one.
	Known []string
	// Cite writes a reference to a source. Without it, the fake follows the
	// example in the system prompt, and else writes [1].
	Cite func(Source) string
	// TempDir is for OCR. Empty: the system's.
	TempDir string
	// Key is the one that is accepted. Empty: that of Configure.
	Key string
	// Strict makes it one of the providers that know nothing special to Hetzner:
	// it wants max_completion_tokens, refuses reasoning_effort and schemas, and
	// has no model for vectors.
	Strict bool
}

// Source is a place in a document that an answer refers to.
type Source struct {
	N     int    // number of the source, from the tool result or counted from 1
	ID    string // document
	Title string
	Page  int // 0 if unknown
}

// Request is an entry of the log.
type Request struct {
	At     time.Time `json:"at"`
	Path   string    `json:"path"`
	Model  string    `json:"model"`
	Status int       `json:"status"`
	// Text has all strings of the body, and for OCR the text of the scan: what
	// the provider has seen.
	Text string `json:"text"`
	// Key is what the client has shown.
	Key string `json:"-"`
	// Body is the request as sent, without the file of an OCR request.
	Body json.RawMessage `json:"body,omitempty"`
}

// Failure makes requests fail.
type Failure struct {
	Path       string        `json:"path"`       // part of the path: chat, embeddings, ocr; empty: all
	Times      int           `json:"times"`      // 0: once; negative: until Reset
	Status     int           `json:"status"`     // 0: do not answer with an error status
	RetryAfter int           `json:"retryAfter"` // seconds, 0: no such header
	Message    string        `json:"message"`    // of the error
	Delay      time.Duration `json:"delay"`      // wait before the answer, nanoseconds in JSON
	Garbage    bool          `json:"garbage"`    // the model's answer is not the JSON that was asked for
	Cut        bool          `json:"cut"`        // the answer breaks off
	Silent     bool          `json:"silent"`     // the model says nothing and calls no tool
	Endless    bool          `json:"endless"`    // the model loses itself and ends at the limit
}

// Server is the fake. It is an http.Handler and can also listen by itself.
type Server struct {
	// URL is the base without /v1, set by Start.
	URL string

	opts Options
	ocr  *tesseract.Reader
	http *http.Server

	mu       sync.Mutex
	log      []Request
	failures []Failure
	hook     func(Request)
	known    []string
}

// New makes a fake without a listener, for httptest or another mux.
func New(o Options) *Server {
	return &Server{opts: o, known: slices.Clone(o.Known), ocr: &tesseract.Reader{TempDir: o.TempDir}}
}

// Start makes a fake that listens on addr, e.g. 127.0.0.1:0.
func Start(addr string, o Options) (*Server, error) {
	l, err := new(net.ListenConfig).Listen(context.Background(), "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("fake AI: %w", err)
	}
	s := New(o)
	s.URL = "http://" + l.Addr().String()
	s.http = &http.Server{Handler: s, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = s.http.Serve(l) }() // ends with Close
	return s, nil
}

// Close stops the listener and open requests.
func (s *Server) Close() {
	if s.http != nil {
		_ = s.http.Close()
	}
}

// Configure points the application at the fake, OCR included.
func (s *Server) Configure(c *config.Config) {
	c.HetznerURL, c.HetznerAPIKey = s.URL+"/v1", apiKey
	c.MistralURL, c.MistralAPIKey = s.URL+"/v1", apiKey
	c.OCRProvider = config.OCRMistral
}

// Know adds true texts of pages, see Options.Known.
func (s *Server) Know(pages ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.known = append(s.known, pages...)
}

// Fail queues a failure. Failures are used up in order.
func (s *Server) Fail(f Failure) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failures = append(s.failures, f)
}

// OnRequest calls fn for each request after it was read and before it is
// answered. Status is not known yet. Nil removes it.
func (s *Server) OnRequest(fn func(Request)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hook = fn
}

// Requests returns the last requests, oldest first. path is part of the path;
// empty means all.
func (s *Server) Requests(path string) []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(s.log), func(r Request) bool { return !strings.Contains(r.Path, path) })
}

// Saw reports whether any logged request contained text, escaped, in a scan or
// plain.
func (s *Server) Saw(text string) bool {
	return slices.ContainsFunc(s.Requests(""), func(r Request) bool {
		return strings.Contains(r.Text, text) || bytes.Contains(r.Body, []byte(text))
	})
}

// Reset forgets the log, the failures and the hook.
func (s *Server) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.log, s.failures, s.hook = nil, nil, nil
}

// ServeHTTP answers the provider's paths, and below /_fake/ the control paths
// for tests in another process: POST failures, GET and DELETE requests.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, control) {
		s.control(w, r)
		return
	}
	key := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if key != cmp.Or(s.opts.Key, apiKey) {
		fail(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	switch r.Method + " " + r.URL.Path {
	case "GET /v1/models":
		s.models(w)
		return
	case "POST " + pathChat, "POST " + pathEmb, "POST " + pathOCR:
	default:
		fail(w, http.StatusNotFound, "route not found")
		return
	}
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		fail(w, http.StatusBadRequest, "Unsupported Media Type: Only 'application/json' is allowed")
		return
	}
	limit := int64(maxBody)
	if r.URL.Path == pathOCR {
		limit = maxOCR
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		var large *http.MaxBytesError
		if errors.As(err, &large) {
			fail(w, http.StatusRequestEntityTooLarge, "LLM request body exceeded the buffer limit")
		}
		return
	}
	var head struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(body, &head); err != nil {
		fail(w, http.StatusBadRequest, "inference error: BadRequest - failed to parse request body")
		return
	}

	entry := Request{At: time.Now(), Path: r.URL.Path, Model: head.Model, Key: key}
	var scan *scanned
	if r.URL.Path == pathOCR {
		scan = s.readScan(r.Context(), body)
		entry.Text = strings.Join(scan.pages, "\f")
	} else {
		entry.Body, entry.Text = body, allStrings(body)
	}
	n, failure := s.record(entry)
	rec := &recorder{ResponseWriter: w}
	defer func() { s.setStatus(n, rec.status) }()

	if failure.Delay > 0 {
		select {
		case <-r.Context().Done():
			return
		case <-time.After(failure.Delay):
		}
	}
	if failure.Status != 0 {
		if failure.RetryAfter > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(failure.RetryAfter))
		}
		fail(rec, failure.Status, failure.Message)
		return
	}
	switch r.URL.Path {
	case pathChat:
		s.chat(rec, r, body, failure)
	case pathEmb:
		s.embeddings(rec, body, failure)
	case pathOCR:
		s.answerScan(rec, head.Model, scan, failure)
	}
}

// record logs the request, takes a waiting failure and calls the hook.
func (s *Server) record(r Request) (at time.Time, f Failure) {
	s.mu.Lock()
	s.log = append(s.log, r)
	if len(s.log) > keepLog {
		s.log = slices.Delete(s.log, 0, len(s.log)-keepLog)
	}
	if i := slices.IndexFunc(s.failures, func(f Failure) bool { return strings.Contains(r.Path, f.Path) }); i >= 0 {
		f = s.failures[i]
		if s.failures[i].Times >= 0 {
			if s.failures[i].Times--; s.failures[i].Times <= 0 {
				s.failures = slices.Delete(s.failures, i, i+1)
			}
		}
	}
	hook := s.hook
	s.mu.Unlock()
	if hook != nil {
		hook(r)
	}
	return r.At, f
}

func (s *Server) setStatus(at time.Time, status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.log {
		if s.log[i].At.Equal(at) {
			s.log[i].Status = status
		}
	}
}

func (s *Server) control(w http.ResponseWriter, r *http.Request) {
	switch r.Method + " " + strings.TrimPrefix(r.URL.Path, control) {
	case "POST failures":
		var f Failure
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&f); err != nil {
			fail(w, http.StatusBadRequest, "not a failure")
			return
		}
		s.Fail(f)
		w.WriteHeader(http.StatusNoContent)
	case "GET requests":
		writeJSON(w, s.Requests(r.URL.Query().Get("path")))
	case "DELETE requests":
		s.Reset()
		w.WriteHeader(http.StatusNoContent)
	default:
		fail(w, http.StatusNotFound, "route not found")
	}
}

func (s *Server) models(w http.ResponseWriter) {
	type entry struct {
		ID     string `json:"id"`
		Object string `json:"object"`
		MaxLen int    `json:"max_model_len"`
	}
	list := make([]entry, 0, len(chatModels)+len(embedModels))
	for _, m := range chatModels {
		list = append(list, entry{m, "model", 200000})
	}
	for _, m := range s.embedModels() {
		list = append(list, entry{m, "model", 8192})
	}
	writeJSON(w, map[string]any{"object": "list", "data": list})
}

// The short names are those of the test configuration in internal/app/apptest.
var (
	chatModels  = []string{"zai-org/GLM-5.3", "zai-org/GLM-5.3-Flash", "Aleph-Alpha/Bienenelfe-1", "Qwen/Qwen4-35B-A3B", "chat", "extract"}
	embedModels = []string{"BAAI/bge-m3", "embed"}
	ocrModels   = []string{"mistral-ocr-latest", "mistral-ocr-4-1", "ocr"}
)

func (s *Server) embedModels() []string {
	if s.opts.Strict {
		return nil
	}
	return embedModels
}

type recorder struct {
	http.ResponseWriter
	status int
}

func (r *recorder) WriteHeader(status int) {
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}

func (r *recorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.ResponseWriter.Write(b)
}

func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

func fail(w http.ResponseWriter, status int, message string) {
	if message == "" {
		message = http.StatusText(status)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"message": message, "code": status}})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// breakOff sends the start of an answer and drops the connection.
func breakOff(w http.ResponseWriter, start []byte) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(start)
	_ = http.NewResponseController(w).Flush()
	panic(http.ErrAbortHandler)
}

// allStrings collects the strings of a JSON document. Tool arguments are JSON
// inside a string; they are readable as they are.
func allStrings(body []byte) string {
	var b strings.Builder
	d := json.NewDecoder(bytes.NewReader(body))
	for {
		t, err := d.Token()
		if err != nil {
			return b.String()
		}
		if s, ok := t.(string); ok {
			b.WriteString(s)
			b.WriteByte('\n')
		}
	}
}
