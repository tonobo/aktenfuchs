package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptrace"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/metrics"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/tenancy"
)

const (
	hetzner = "hetzner"
	mistral = "mistral"
	other   = "other" // that somebody has chosen for themselves

	maxTries    = 3
	maxPatience = 10 * time.Second // a longer Retry-After goes to the caller

	ownEmbedTime = 2 * time.Minute

	resultOK      = "ok"
	resultError   = "error"
	resultLimited = "rate_limited"
)

// answerLimits are the bytes of an answer that are read. An own provider can send
// anything, so there is some room for the largest useful one, but not more.
var answerLimits = map[string]int64{
	"chat":    16 << 20, // a stream wraps every word into some hundred bytes
	"extract": 4 << 20,
	"embed":   8 << 20, // 64 vectors with 1024 numbers
	"ocr":     32 << 20,
}

var (
	errTooSlow = errors.New("the provider is too slow")
	errTooLong = errors.New("the answer of the provider is too long")
)

// call is one request to a provider, possibly sent several times.
type call struct {
	to        route
	provider  string
	path      string
	model     string
	operation string // chat, extract, embed, ocr
	scope     model.AIScope
	body      any
	idle      bool     // the answer is a stream
	maxOut    int      // tokens the answer can have
	pages     int      // of a scan
	answer    model.ID // see model.ChatRequest
	// read takes the answer. A *failure lets send try again. The tokens may be
	// set even if it fails. sent is when the request left.
	read func(answer io.Reader, sent time.Time) (tokens, error)
}

// feature says what the request is for: the operation, but the vector of what
// somebody searches is no vector of a document.
func (c call) feature(actor tenancy.Actor) string {
	if c.operation == "embed" && actor.UserID != "" {
		return "search"
	}
	return c.operation
}

// send is the only way to a provider. Every try waits for its slot, asks who
// pays and whether there is room for it, then the guard, and only then sends.
func (s *service) send(ctx context.Context, c call) (model.AIUsage, error) {
	base, key := c.to.url, c.to.key
	if c.provider == mistral {
		base, key = s.cfg.MistralURL, c.to.scanKey
	}
	provider, name := c.labels()
	usage := model.AIUsage{Provider: c.provider, Model: c.model, Cost: "0", Currency: currencyOf(c.provider)}
	if err := checkScope(c.scope); err != nil {
		return usage, err
	}
	if key == "" {
		return usage, app.ErrUnavailable
	}
	body, err := json.Marshal(c.body)
	if err != nil {
		return usage, fmt.Errorf("%s: encode request: %w", c.provider, err)
	}
	actor, _ := tenancy.For(ctx)
	for try := 1; ; try++ {
		var used tokens
		start := time.Now()
		err := s.limits.wait(ctx, c.limit(), c.bucket(), s.cfg.AIRequestsMin, actor.UserID == "")
		metrics.Since(s.metrics.AIWait.WithLabelValues(name), start)
		if err == nil {
			reservation, refused := s.reserve(ctx, c, body)
			if refused != nil {
				return usage, refused
			}
			if err = s.guard(ctx, c.scope, c.to.account); err != nil {
				s.release(ctx, reservation)
				return usage, err
			}
			var left bool
			used, left, err = s.try(ctx, c, base+c.path, key, body)
			// Whoever gives up waiting has the provider work all the same.
			if used == (tokens{}) && left && !turnedDown(err) {
				used = c.guessed(body)
			}
			usage = s.record(ctx, c, reservation, usage, used)
		}
		if err == nil {
			s.limits.works(c.bucket())
			s.noteOwn(ctx, c, nil)
			return usage, nil
		}
		var f *failure
		if !errors.As(err, &f) {
			return usage, err // canceled, or refused by the receiver of the text
		}
		if f.why == "" { // our own limit
			s.metrics.AIQueueFull.WithLabelValues(name).Inc()
		}
		again := f.again && try < maxTries && f.wait <= maxPatience
		s.log.WarnContext(ctx, "AI request failed", "provider", provider, "model", name, "operation", c.operation,
			"reason", f.reason, "try", try, "again", again)
		if again {
			// A rate limit has already blocked the model, see try.
			pause := s.times.retry << (2 * (try - 1))
			if err := sleep(ctx, pause/2+rand.N(pause)); err != nil { //nolint:gosec // jitter
				return usage, err
			}
			continue
		}
		var wait time.Duration
		if f.outage {
			wait = s.limits.outage(c.bucket())
		}
		s.noteOwn(ctx, c, f)
		if c.to.account != "" && c.to.patience(f) > 0 {
			f.kind = app.ErrAIOwnFailed
		}
		return usage, f.result(provider, max(wait, c.to.patience(f)))
	}
}

// turnedDown reports whether the provider said that it did not do the work.
func turnedDown(err error) bool {
	f, ok := errors.AsType[*failure](err)
	return ok && f.free
}

// try sends the request once. left: it is on its way, whatever became of it.
func (s *service) try(ctx context.Context, c call, url, key string, body []byte) (used tokens, left bool, err error) {
	start := time.Now()
	result := resultError
	actor, _ := tenancy.For(ctx)
	provider, name := c.labels()
	running := s.metrics.AIInFlight.WithLabelValues(provider)
	running.Inc()
	defer func() {
		running.Dec()
		s.metrics.AIRequests.WithLabelValues(provider, name, c.feature(actor), result).Inc()
		metrics.Since(s.metrics.AIDuration.WithLabelValues(provider, name, c.feature(actor)), start)
		if err != nil {
			why := whyCanceled
			if f, ok := errors.AsType[*failure](err); ok {
				why = f.why
			}
			s.metrics.AIFailures.WithLabelValues(provider, name, why).Inc()
		}
	}()

	parent := ctx
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	limit := time.AfterFunc(c.patience(s.times.answer), func() { cancel(errTooSlow) })
	defer limit.Stop()

	var sent atomic.Bool
	defer func() { left = sent.Load() }()
	trace := &httptrace.ClientTrace{WroteHeaders: func() { sent.Store(true) }}
	req, err := http.NewRequestWithContext(httptrace.WithClientTrace(ctx, trace), http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return used, false, errors.New("ai: the address of the provider is not valid")
	}
	req.GetBody = nil // or net/http could send it a second time, past the guard
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.to.client.Do(req)
	if err != nil {
		if parent.Err() != nil {
			return used, false, parent.Err()
		}
		return used, false, networkFailure(ctx)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		// Hetzner uses the same status for "too fast" and "out of budget".
		text, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		budget := bytes.Contains(text, []byte("token limit exceeded"))
		f := statusFailure(resp.StatusCode, retryAfter(resp.Header), budget)
		if resp.StatusCode == http.StatusTooManyRequests {
			result = resultLimited
			if !budget {
				s.limits.block(c.bucket(), f.wait)
			}
		}
		return used, false, f
	}

	var r io.Reader = &bounded{resp.Body, answerLimits[c.operation]}
	if c.idle {
		idle := time.AfterFunc(s.times.idle, func() { cancel(errTooSlow) })
		defer idle.Stop()
		r = &watched{r, idle, s.times.idle}
	}
	used, err = c.read(r, start)
	if parent.Err() != nil {
		return used, false, parent.Err()
	}
	if err != nil && ctx.Err() != nil {
		return used, false, networkFailure(ctx)
	}
	if err == nil {
		result = resultOK
	}
	return used, false, err
}

// patience is how long a request may take. The one place for vectors is there
// for everybody, so a silent provider of one person does not get it for long.
func (c call) patience(usual time.Duration) time.Duration {
	if c.to.account != "" && c.operation == "embed" {
		return min(usual, ownEmbedTime)
	}
	return usual
}

// bounded fails when there is more to read, so that no cut answer is taken for a
// whole one.
type bounded struct {
	r    io.Reader
	left int64
}

func (b *bounded) Read(p []byte) (int, error) {
	if b.left <= 0 {
		return 0, errTooLong
	}
	n, err := b.r.Read(p[:min(int64(len(p)), b.left)])
	b.left -= int64(n)
	return n, err
}

// watched starts the idle timer again with every piece of the answer.
type watched struct {
	r     io.Reader
	timer *time.Timer
	limit time.Duration
}

func (w *watched) Read(b []byte) (int, error) {
	n, err := w.r.Read(b)
	if n > 0 {
		w.timer.Reset(w.limit)
	}
	return n, err
}

func retryAfter(h http.Header) time.Duration {
	v := strings.TrimSpace(h.Get("Retry-After"))
	if n, err := strconv.Atoi(v); err == nil && n >= 0 {
		return max(time.Second, time.Duration(min(n, 86400))*time.Second)
	}
	if t, err := http.ParseTime(v); err == nil {
		return max(time.Second, min(24*time.Hour, time.Until(t)))
	}
	return 0
}

// decode reads a JSON answer.
func decode(r io.Reader, v any) error {
	b, err := io.ReadAll(r)
	if errors.Is(err, errTooLong) {
		return tooLong()
	}
	if err != nil {
		return &failure{reason: "the answer broke off", why: whyAnswer, kind: errProvider, again: true, outage: true}
	}
	if json.Unmarshal(b, v) != nil {
		return badAnswer("the answer is not the expected JSON")
	}
	return nil
}
