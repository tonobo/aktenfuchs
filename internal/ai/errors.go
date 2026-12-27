package ai

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/jobs"
)

const (
	pauseDefault = 30 * time.Second // after a rate limit without Retry-After
	pauseCap     = time.Hour        // the monthly budget is used up; somebody has to raise it
	pauseMax     = 15 * time.Minute // longest wait during an outage
)

// Reasons for the metrics.
const (
	whyRateLimited = "rate_limited"
	whyBudget      = "budget"
	whyKey         = "key"
	whyTimeout     = "timeout"
	whyOutage      = "outage"
	whyConnection  = "connection"
	whyRefused     = "refused"
	whyMissing     = "missing" // no such model or address
	whyAnswer      = "answer"
	whyCanceled    = "canceled"
)

// errProvider is what clients see of a problem at the provider. It is not
// app.ErrUnavailable, which means that AI is not configured.
var errProvider = &httpx.Error{Status: http.StatusBadGateway, Code: "ai_unavailable", Message: "The AI service does not answer right now."}

// errSilent is the same for clients, but the chat can ask once more.
var errSilent = fmt.Errorf("%w: %w", app.ErrAISilent, errProvider)

// failure is a failed request to a provider. Its text says what happened, but
// never what the provider wrote, because that may quote the document.
type failure struct {
	reason string
	why    string        // the same for the metrics, one of the words below
	kind   error         // what it means to clients
	wait   time.Duration // before the next try; with outage it grows
	again  bool          // the same request may work soon
	outage bool          // the provider has a problem, not the request
	final  bool          // the same request can never work
	free   bool          // the provider has refused it, so it costs nothing; one that broke down may have done the work
}

func (f *failure) Error() string { return f.reason }
func (f *failure) Unwrap() error { return f.kind }

// result turns a failure into the error for the caller. Passing problems tell
// the job queue when to come back, without using up an attempt. Outages do so
// too, but not for ever: some providers break down over a single document.
// Timeouts and useless answers count as attempts: the same document may cause
// them every time, and then somebody should see it.
func (f *failure) result(provider string, wait time.Duration) error {
	err := fmt.Errorf("%s: %w", provider, f)
	switch {
	case wait >= ownPause && !f.outage: // of an own account, see route.patience
		return jobs.RetryAfter(err, wait)
	case f.final:
		return jobs.Permanent(err)
	case f.outage:
		return jobs.Outage(err, max(wait, f.wait))
	case f.wait > 0:
		return jobs.RetryAfter(err, max(wait, f.wait))
	}
	return err
}

// tooLong ends a request whose answer has no end. The next one would be the same.
func tooLong() *failure {
	return &failure{reason: "the answer is too long", why: whyAnswer, kind: errProvider, final: true}
}

func badAnswer(reason string) *failure {
	return &failure{reason: reason, why: whyAnswer, kind: errProvider, again: true}
}

// statusFailure explains an error status of a provider.
func statusFailure(status int, retryAfter time.Duration, budget bool) *failure {
	f := &failure{reason: fmt.Sprintf("status %d", status), why: whyOutage, kind: errProvider, free: status < 500 && status != http.StatusRequestTimeout}
	switch {
	case status == http.StatusTooManyRequests && budget:
		f.reason, f.why, f.kind, f.wait = "the monthly budget is used up (429)", whyBudget, httpx.ErrRateLimited, pauseCap
	case status == http.StatusTooManyRequests:
		f.reason, f.why, f.kind, f.wait, f.again = "rate limited (429)", whyRateLimited, httpx.ErrRateLimited, retryAfter, true
		if f.wait <= 0 {
			f.wait = pauseDefault
		}
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		f.reason, f.why = fmt.Sprintf("the API key or the model name is not accepted (%d)", status), whyKey
	case status == http.StatusNotFound:
		f.reason, f.why, f.final = "there is no such model or address (404)", whyMissing, true
	case status == http.StatusGatewayTimeout || status == http.StatusRequestTimeout:
		f.reason, f.why = fmt.Sprintf("the request took too long (%d)", status), whyTimeout
	case status >= http.StatusInternalServerError:
		f.again, f.outage, f.wait = true, true, retryAfter
	default:
		f.reason, f.why, f.final = fmt.Sprintf("the request was refused (%d)", status), whyRefused, true
	}
	return f
}

// networkFailure explains an error of the connection.
func networkFailure(ctx context.Context) *failure {
	if errors.Is(context.Cause(ctx), errTooSlow) {
		return &failure{reason: "no answer in time", why: whyTimeout, kind: errProvider}
	}
	return &failure{reason: "the connection failed", why: whyConnection, kind: errProvider, again: true, outage: true}
}
