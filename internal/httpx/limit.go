package httpx

import (
	"net/netip"
	"sync"
	"time"
)

// maxBuckets bounds the memory of a Limiter.
const maxBuckets = 10_000

// Limiter is a token bucket per key, kept in this process.
type Limiter struct {
	perSecond, burst float64
	mu               sync.Mutex
	buckets          map[string]bucket
}

type bucket struct {
	tokens float64
	at     time.Time
}

// NewLimiter allows burst requests at once and perSecond in the long run.
func NewLimiter(perSecond, burst int) *Limiter {
	return &Limiter{perSecond: float64(perSecond), burst: float64(burst), buckets: map[string]bucket{}}
}

// Allow takes one token and reports whether there was one.
func (l *Limiter) Allow(key string) bool { return l.AllowN(key, 1) }

// Empty reports whether Allow would say no, and takes nothing.
func (l *Limiter) Empty(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.now(key, time.Now()).tokens < 1
}

// AllowN takes n tokens, or none if there are not enough.
func (l *Limiter) AllowN(key string, n int) bool {
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.now(key, now)
	if b.tokens < float64(n) {
		return false
	}
	if _, known := l.buckets[key]; !known && len(l.buckets) >= maxBuckets {
		for k := range l.buckets { // full buckets carry no information
			if l.now(k, now).tokens >= l.burst {
				delete(l.buckets, k)
			}
		}
		if len(l.buckets) >= maxBuckets {
			return false
		}
	}
	b.tokens -= float64(n)
	l.buckets[key] = b
	return true
}

// Network returns what counts as one sender: an IPv4 address, or the first
// bits of an IPv6 address, because everybody has at least a /64 of those.
func Network(address string, bits int) string {
	ip, err := netip.ParseAddr(address)
	if err != nil {
		return address
	}
	ip = ip.Unmap().WithZone("")
	if ip.Is4() {
		return ip.String()
	}
	p, _ := ip.Prefix(bits)
	return p.String()
}

func (l *Limiter) now(key string, now time.Time) bucket {
	b, ok := l.buckets[key]
	if !ok {
		return bucket{tokens: l.burst, at: now}
	}
	return bucket{tokens: min(l.burst, b.tokens+now.Sub(b.at).Seconds()*l.perSecond), at: now}
}
