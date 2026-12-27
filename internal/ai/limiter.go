package ai

import (
	"context"
	"sync"
	"time"

	"aktenfuchs/internal/httpx"
)

const maxQueue = 30 * time.Second // longest time to wait for a free slot

// limiter spreads the requests with each key over the minute, as the providers
// do. It counts for this process only; with several, the provider's 429 does
// the rest.
type limiter struct {
	mu     sync.Mutex
	models map[string]*bucket
}

type bucket struct {
	tokens  float64
	at      time.Time // of the last refill
	blocked time.Time // the provider asked to wait until then
	errors  int       // outages in a row
}

func (l *limiter) bucket(model string) *bucket {
	if l.models == nil {
		l.models = map[string]*bucket{}
	}
	b := l.models[model]
	if b == nil {
		b = &bucket{tokens: 1 << 20} // full
		l.models[model] = b
	}
	return b
}

// wait returns when a request may be sent. Background work leaves some slots
// free, so that people do not wait behind an import.
func (l *limiter) wait(ctx context.Context, key, model string, perMinute int, background bool) error {
	if perMinute <= 0 {
		perMinute = 1 << 20 // no limit of our own
	}
	end := time.Now().Add(maxQueue)
	for {
		d := l.take(key, model, perMinute, background, time.Now())
		if d <= 0 {
			return ctx.Err()
		}
		if time.Now().Add(d).After(end) {
			return &failure{reason: "too many requests are waiting", kind: httpx.ErrRateLimited, wait: d}
		}
		if err := sleep(ctx, d); err != nil {
			return err
		}
	}
}

// take uses a slot of the key, unless the model is blocked, or returns how long to wait for one.
func (l *limiter) take(key, model string, perMinute int, background bool, now time.Time) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.bucket(key)
	burst := min(20, max(1, float64(perMinute)/10))
	perSecond := float64(perMinute) / 60
	b.tokens = min(burst, b.tokens+now.Sub(b.at).Seconds()*perSecond)
	b.at = now
	if d := l.bucket(model).blocked.Sub(now); d > 0 {
		return d
	}
	need := 1.0
	if background && burst >= 4 {
		need += burst / 4
	}
	if b.tokens < need {
		return time.Duration((need-b.tokens)/perSecond*float64(time.Second)) + time.Millisecond
	}
	b.tokens--
	return 0
}

// block keeps all requests to the model back for a while.
func (l *limiter) block(model string, d time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.bucket(model)
	if until := time.Now().Add(d); until.After(b.blocked) {
		b.blocked = until
	}
}

// outage notes a failure of the provider and returns how long a job should
// wait: longer each time, until something works again.
func (l *limiter) outage(model string) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.bucket(model)
	b.errors++
	return min(pauseMax, 15*time.Second<<min(b.errors, 10))
}

func (l *limiter) works(model string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.bucket(model).errors = 0
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
