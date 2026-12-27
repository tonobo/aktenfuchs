package ai

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestLimiterSpreadsRequestsAndPrefersPeople(t *testing.T) {
	t.Parallel()
	var l limiter
	now := time.Now()
	count := func(background bool, now time.Time) (n int) {
		for l.take("m", "m", 60, background, now) <= 0 {
			n++
		}
		return n
	}
	if n := count(true, now); n != 4 {
		t.Errorf("background got %d of 6 slots, want 4", n)
	}
	if n := count(false, now); n != 2 {
		t.Errorf("a person got %d slots, want the last two", n)
	}
	if d := l.take("m", "m", 60, false, now); d < 900*time.Millisecond || d > 1100*time.Millisecond {
		t.Errorf("next slot in %v, want 1s", d)
	}
	if n := count(false, now.Add(3*time.Second)); n != 3 {
		t.Errorf("%d slots after 3 s, want 3", n)
	}
	if d := l.take("m", "another model", 60, false, now); d < 900*time.Millisecond {
		t.Errorf("the models of a key do not share its slots: %s", d)
	}
	if d := l.take("other", "other", 60, false, now); d > 0 {
		t.Error("models share their slots")
	}
}

func TestLimiterBlocks(t *testing.T) {
	t.Parallel()
	var l limiter
	l.block("m", 50*time.Millisecond)
	start := time.Now()
	if err := l.wait(t.Context(), "m", "m", 0, false); err != nil || time.Since(start) < 45*time.Millisecond {
		t.Errorf("waited %v, %v", time.Since(start), err)
	}
	l.block("m", time.Hour)
	var f *failure
	if err := l.wait(t.Context(), "m", "m", 0, false); !errors.As(err, &f) || f.wait < 59*time.Minute {
		t.Errorf("a long block: %v", err)
	}
	l.block("n", 10*time.Second)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if err := l.wait(ctx, "n", "n", 0, false); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("canceled: %v", err)
	}
	if a, b := l.outage("m"), l.outage("m"); b <= a {
		t.Errorf("pauses during an outage do not grow: %v, %v", a, b)
	}
}

func TestCost(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		model string
		t     tokens
		want  string
	}{
		{"zai-org/GLM-5.3", tokens{in: 1_000_000, out: 1_000_000}, "3.15"},
		{"z-ai/glm-5.3-flash", tokens{in: 1000, cached: 400, out: 10}, "0.000074"},
		{"BAAI/bge-m3", tokens{in: 1}, "0.00000001"},
		{"mistral-ocr-latest", tokens{pages: 1000}, "4"},
		{"unknown", tokens{in: 1000}, "0"}, // see TestUnknownPricesAndDollars
	} {
		got := decimal(costOf(c.model, c.t))
		if got != c.want || nano(got) != costOf(c.model, c.t) {
			t.Errorf("%s: %s, want %s", c.model, got, c.want)
		}
	}
}

func costOf(name string, t tokens) int64 {
	p, _ := priceOf(name)
	return p.of(t)
}
