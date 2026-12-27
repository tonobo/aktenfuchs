package metrics

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"aktenfuchs/internal/dbtest"
)

// collect returns the values of the metrics without labels, and of up by group.
func collect(t *testing.T, c *collector) map[string]float64 {
	t.Helper()
	reg := prometheus.NewRegistry()
	reg.MustRegister(c)
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]float64{}
	for _, f := range families {
		for _, m := range f.GetMetric() {
			name := f.GetName()
			for _, l := range m.GetLabel() {
				name += " " + l.GetValue()
			}
			found[name] = m.GetGauge().GetValue()
		}
	}
	return found
}

// A group that hangs or fails must not take the others along.
func TestGroupsAreIndependent(t *testing.T) {
	t.Parallel()
	d := dbtest.New(t)
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	broken := false
	value := desc("test", "x", "name")
	fine := func(name string) func(r *reading) error {
		return func(r *reading) error {
			if broken {
				return errors.New("broken")
			}
			r.gauge(value, 1, name)
			return nil
		}
	}
	c := newCollector(ctx, d, 0)
	c.groups = []*group{
		{name: "queue", read: fine("queue")},
		{name: "hangs", ttl: time.Hour, read: func(r *reading) error {
			_, err := r.tx.Exec(r.ctx, `select pg_sleep(20)`)
			return err
		}},
		{name: "panics", ttl: time.Hour, read: func(*reading) error { panic("x") }},
		{name: "fine", read: fine("fine")},
	}
	start := time.Now()
	got := collect(t, c)
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("the scrape took %v", took)
	}
	for name, want := range map[string]float64{"aktenfuchs_database_up": 1, "aktenfuchs_test queue": 1, "aktenfuchs_test fine": 1,
		"aktenfuchs_metrics_group_up queue": 1, "aktenfuchs_metrics_group_up hangs": 0, "aktenfuchs_metrics_group_up panics": 0} {
		if v, ok := got[name]; !ok || v != want {
			t.Errorf("%s = %v, %v", name, v, ok)
		}
	}

	// What fails later keeps its numbers for a while, but not the queue.
	broken = true
	got = collect(t, c)
	if got["aktenfuchs_database_up"] != 0 || got["aktenfuchs_test queue"] != 0 || got["aktenfuchs_test fine"] != 1 || got["aktenfuchs_metrics_group_up fine"] != 0 {
		t.Errorf("after a failure: %v", got)
	}
	c.mu.Lock()
	c.groups[3].at = time.Now().Add(-keepOld)
	c.mu.Unlock()
	if got = collect(t, c); got["aktenfuchs_test fine"] != 0 {
		t.Error("old numbers stay for ever")
	}
}

func TestRankingIsLimited(t *testing.T) {
	t.Parallel()
	k, r := newRanking(3), &reading{}
	for i := range 100 {
		id := string(rune('A'+i%50)) + "x"
		k.add(&id, "w", float64(i%50), "chat")
	}
	k.add(nil, "w", 1000, "chat")
	k.emit(r, desc("test", "x", "user", "feature"))
	if len(r.found) != 5 { // three, other and none
		t.Errorf("%d series", len(r.found))
	}
}
