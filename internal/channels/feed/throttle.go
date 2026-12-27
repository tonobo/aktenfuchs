package feed

import (
	"sync"
	"time"
)

// Throttle counts events by key within a window. It is kept in memory, so
// every process counts for itself.
type Throttle struct {
	limit  int
	window time.Duration

	mu    sync.Mutex
	since time.Time // of the oldest entries that may still be there
	hits  map[string][]time.Time
}

// NewThrottle allows limit events within window.
func NewThrottle(limit int, window time.Duration) *Throttle {
	return &Throttle{limit: limit, window: window, since: time.Now(), hits: map[string][]time.Time{}}
}

// Blocked reports whether key has used up its events.
func (t *Throttle) Blocked(key string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.recent(key)) >= t.limit
}

// Allow counts an event and reports whether it was still within the limit.
func (t *Throttle) Allow(key string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if time.Since(t.since) > t.window { // drop those who never came back
		t.since = time.Now()
		for k := range t.hits {
			t.recent(k)
		}
	}
	h := t.recent(key)
	if len(h) >= t.limit {
		return false
	}
	t.hits[key] = append(h, time.Now())
	return true
}

func (t *Throttle) recent(key string) []time.Time {
	h := t.hits[key]
	for len(h) > 0 && time.Since(h[0]) > t.window {
		h = h[1:]
	}
	if len(h) == 0 {
		delete(t.hits, key)
	} else {
		t.hits[key] = h
	}
	return h
}
