package mail

import (
	"context"
	"sync"
	"time"
)

// The provider allows some requests a minute for all of the server. Lists have
// thousands of mails and nobody waits for them, so they take four fifths of that
// and leave the rest for a chat or a search.
const paceBurst = 40

var lists = pace{burst: paceBurst}

// pace lets one through per interval, and some at once after a rest.
type pace struct {
	burst int
	mu    sync.Mutex
	next  time.Time // when the last of those waiting has gone
}

func listsEvery(perMinute int) time.Duration {
	return time.Minute * 5 / 4 / time.Duration(max(perMinute, 1))
}

func (p *pace) wait(ctx context.Context, every time.Duration) error {
	p.mu.Lock()
	now := time.Now()
	if rested := now.Add(-time.Duration(p.burst) * every); p.next.Before(rested) {
		p.next = rested
	}
	p.next = p.next.Add(every)
	left := p.next.Sub(now)
	p.mu.Unlock()
	if left <= 0 {
		return ctx.Err()
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(left):
		return nil
	}
}
