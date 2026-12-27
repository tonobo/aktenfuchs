package httpx

import (
	"strconv"
	"testing"
	"testing/synctest"
	"time"
)

func TestLimiter(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l := NewLimiter(2, 3)
		for i := range 3 {
			if !l.Allow("a") {
				t.Fatalf("request %d refused", i)
			}
		}
		if l.Allow("a") {
			t.Error("the fourth request at once got through")
		}
		if !l.Allow("b") {
			t.Error("another key is limited too")
		}
		time.Sleep(time.Second)
		more := 0
		for l.Allow("a") {
			more++
		}
		if more != 2 {
			t.Errorf("%d more after a second, want 2", more)
		}
	})
}

func TestLimiterForgetsFullBuckets(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l := NewLimiter(1, 1)
		for i := range maxBuckets {
			l.Allow(strconv.Itoa(i))
		}
		if l.Allow("new") {
			t.Error("the limiter grows without bound")
		}
		time.Sleep(2 * time.Second)
		if !l.Allow("new") || len(l.buckets) != 1 {
			t.Errorf("%d buckets are left", len(l.buckets))
		}
	})
}

func TestNetwork(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{"192.0.2.7": "192.0.2.7", "::ffff:192.0.2.7": "192.0.2.7", "2001:db8:1:2:3::4": "2001:db8:1:2::/64", "fe80::1%eth0": "fe80::/64", "x": "x"} {
		if got := Network(in, 64); got != want {
			t.Errorf("%s: %s", in, got)
		}
	}
}
