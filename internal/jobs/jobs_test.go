package jobs_test

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/jobs"
	"aktenfuchs/internal/metrics"
	"aktenfuchs/internal/tenancy"
)

func runner(e *dbtest.Env, o jobs.Options) *jobs.Runner {
	if o.Poll == 0 {
		o.Poll = 20 * time.Millisecond
	}
	if o.Backoff == nil {
		o.Backoff = func(int) time.Duration { return time.Millisecond }
	}
	return jobs.NewRunner(e.DB, slog.New(slog.DiscardHandler), metrics.New(nil, metrics.Options{}), o)
}

// start runs r until the returned function is called or the test ends.
func start(t *testing.T, r *jobs.Runner) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := r.Run(ctx); err != nil {
			t.Error(err)
		}
	}()
	stop = sync.OnceFunc(func() { cancel(); <-done })
	t.Cleanup(stop)
	return stop
}

func enqueue(t *testing.T, e *dbtest.Env, ctx context.Context, s jobs.Spec) error {
	t.Helper()
	return e.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error { return jobs.Enqueue(ctx, tx, s) })
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timeout: %s", what)
}

func state(e *dbtest.Env) string { return dbtest.Get[string](e, `select state from jobs`) }

func TestJobRunsAsItsTenant(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna := e.User("Anna")
	doc := e.Document(anna.Tenant, "Brief")
	type payload struct{ Pages []int }
	got := make(chan jobs.Job, 1)
	r := runner(e, jobs.Options{})
	r.Handle("process", jobs.HandlerOpts{}, func(ctx context.Context, j jobs.Job) error {
		if a, ok := tenancy.For(ctx); !ok || !a.CanEdit(anna.Tenant) || a.UserID != "" {
			t.Errorf("actor %+v", a)
		}
		got <- j
		return nil
	})
	if err := enqueue(t, e, e.As(anna.ID), jobs.Spec{Kind: "process", Tenant: anna.Tenant, Document: doc, Payload: payload{[]int{1, 2}}}); err != nil {
		t.Fatal(err)
	}
	start(t, r)
	j := <-got
	var p payload
	if err := j.Decode(&p); err != nil || len(p.Pages) != 2 || j.Document != doc || j.Attempt != 1 {
		t.Errorf("job %+v, payload %+v, err %v", j, p, err)
	}
	eventually(t, "done", func() bool { return state(e) == "done" })
	if n := dbtest.Get[int](e, `select count(*) from events where type = 'job' and data->>'state' = 'done'`); n != 1 {
		t.Errorf("%d events", n)
	}
}

func TestRollbackLeavesNoJob(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna := e.User("Anna")
	boom := errors.New("boom")
	err := e.DB.Tx(e.As(anna.ID), func(ctx context.Context, tx pgx.Tx) error {
		if err := jobs.Enqueue(ctx, tx, jobs.Spec{Kind: "x", Tenant: anna.Tenant}); err != nil {
			t.Error(err)
		}
		return boom
	})
	if !errors.Is(err, boom) || dbtest.Get[int](e, `select count(*) from jobs`) != 0 {
		t.Errorf("err %v, or a job survived", err)
	}
}

func TestNoJobsForForeignTenants(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	doc := e.Document(anna.Tenant, "Brief")
	spec := jobs.Spec{Kind: "x", Tenant: anna.Tenant, Document: doc}
	if err := enqueue(t, e, e.As(ben.ID), spec); err == nil {
		t.Error("a stranger queued a job")
	}
	e.ShareDocument(anna.Tenant, doc, ben.Tenant, "edit")
	if err := enqueue(t, e, e.As(ben.ID), spec); err != nil {
		t.Errorf("an edit grantee cannot queue a job for the document: %v", err)
	}
}

func TestDedupe(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	for _, p := range []dbtest.Person{anna, anna, ben} {
		if err := enqueue(t, e, e.As(p.ID), jobs.Spec{Kind: "x", Tenant: p.Tenant, DedupeKey: "k"}); err != nil {
			t.Fatal(err)
		}
	}
	if n := dbtest.Get[int](e, `select count(*) from jobs`); n != 2 {
		t.Errorf("%d jobs, want one per tenant", n)
	}
}

// A job fails while its successor with the same key is already waiting.
func TestRetryYieldsToNewerDuplicate(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna := e.User("Anna")
	spec := jobs.Spec{Kind: "x", Tenant: anna.Tenant, DedupeKey: "k"}
	var runs atomic.Int32
	r := runner(e, jobs.Options{Workers: 1})
	r.Handle("x", jobs.HandlerOpts{}, func(context.Context, jobs.Job) error {
		if runs.Add(1) == 1 {
			if err := enqueue(t, e, e.As(anna.ID), spec); err != nil {
				t.Error(err)
			}
			return errors.New("fails once")
		}
		return nil
	})
	if err := enqueue(t, e, e.As(anna.ID), spec); err != nil {
		t.Fatal(err)
	}
	start(t, r)
	eventually(t, "both done", func() bool { return dbtest.Get[int](e, `select count(*) from jobs where state = 'done'`) == 2 })
	if runs.Load() != 2 {
		t.Errorf("%d runs", runs.Load())
	}
}

func TestRetriesThenDead(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		fail     func(attempt int) error
		runs     int
		state    string
		attempts int
	}{
		"exhausted": {func(int) error { return errors.New("no") }, 8, "dead", 8},
		"permanent": {func(int) error { return jobs.Permanent(errors.New("no")) }, 1, "dead", 1},
		"panic then success": {func(n int) error {
			if n == 1 {
				panic("no")
			}
			return nil
		}, 2, "done", 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := dbtest.NewEnv(t)
			anna := e.User("Anna")
			var runs, dead atomic.Int32
			r := runner(e, jobs.Options{})
			r.Handle("x", jobs.HandlerOpts{OnDead: func(ctx context.Context, _ jobs.Job, cause error) error {
				if a, _ := tenancy.For(ctx); !a.CanEdit(anna.Tenant) || cause == nil {
					t.Errorf("OnDead: actor %+v, cause %v", a, cause)
				}
				dead.Add(1)
				return nil
			}}, func(_ context.Context, j jobs.Job) error { runs.Add(1); return tc.fail(j.Attempt) })
			if err := enqueue(t, e, e.As(anna.ID), jobs.Spec{Kind: "x", Tenant: anna.Tenant}); err != nil {
				t.Fatal(err)
			}
			stop := start(t, r)
			eventually(t, tc.state, func() bool { return state(e) == tc.state })
			stop()
			if int(runs.Load()) != tc.runs || dbtest.Get[int](e, `select attempts from jobs`) != tc.attempts {
				t.Errorf("%d runs", runs.Load())
			}
			if (dead.Load() == 1) != (tc.state == "dead") {
				t.Errorf("OnDead ran %d times", dead.Load())
			}
		})
	}
}

func TestRetryAfterDoesNotCount(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna := e.User("Anna")
	var runs atomic.Int32
	r := runner(e, jobs.Options{})
	r.Handle("x", jobs.HandlerOpts{MaxAttempts: 2}, func(context.Context, jobs.Job) error {
		if runs.Add(1) < 5 {
			return jobs.RetryAfter(errors.New("429"), time.Millisecond)
		}
		return nil
	})
	if err := enqueue(t, e, e.As(anna.ID), jobs.Spec{Kind: "x", Tenant: anna.Tenant}); err != nil {
		t.Fatal(err)
	}
	start(t, r)
	eventually(t, "done", func() bool { return state(e) == "done" })
	if n := dbtest.Get[int](e, `select attempts from jobs`); n != 1 {
		t.Errorf("%d attempts counted", n)
	}
}

func TestCrashedWorkersJobRunsAgain(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna := e.User("Anna")
	// What a worker leaves behind when its process is killed.
	e.Exec(`insert into jobs (kind, tenant_id, state, attempts, worker, locked_until)
		values ('x', $1, 'running', 1, 'gone', now() + interval '1 second')`, anna.Tenant)
	attempt := make(chan int, 10)
	r := runner(e, jobs.Options{})
	r.Handle("x", jobs.HandlerOpts{}, func(_ context.Context, j jobs.Job) error { attempt <- j.Attempt; return nil })
	start(t, r)
	select {
	case <-attempt:
		t.Fatal("the job was taken while its lease was valid")
	case <-time.After(400 * time.Millisecond):
	}
	if n := <-attempt; n != 2 {
		t.Errorf("attempt %d", n)
	}
	eventually(t, "done", func() bool { return state(e) == "done" })
}

func TestJobThatKeepsCrashingDies(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna := e.User("Anna")
	e.Exec(`insert into jobs (kind, tenant_id, state, attempts, worker, locked_until) values ('x', $1, 'running', 8, 'gone', now())`, anna.Tenant)
	r := runner(e, jobs.Options{})
	r.Handle("x", jobs.HandlerOpts{}, func(context.Context, jobs.Job) error { t.Error("ran a ninth time"); return nil })
	start(t, r)
	eventually(t, "dead", func() bool { return state(e) == "dead" })
}

func TestLongJobKeepsItsLeaseAndStopsWhenItIsLost(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna := e.User("Anna")
	var runs atomic.Int32
	started, stopped := make(chan struct{}), make(chan struct{})
	r := runner(e, jobs.Options{Lease: 600 * time.Millisecond})
	r.Handle("x", jobs.HandlerOpts{}, func(ctx context.Context, _ jobs.Job) error {
		if runs.Add(1) > 1 {
			return nil
		}
		close(started)
		<-ctx.Done()
		close(stopped)
		return ctx.Err()
	})
	if err := enqueue(t, e, e.As(anna.ID), jobs.Spec{Kind: "x", Tenant: anna.Tenant}); err != nil {
		t.Fatal(err)
	}
	start(t, r)
	<-started
	time.Sleep(1500 * time.Millisecond) // more than two leases
	if runs.Load() != 1 {
		t.Fatal("a second worker took a healthy job")
	}
	e.Exec(`update jobs set worker = 'other', locked_until = now() + interval '1 hour'`)
	<-stopped
	time.Sleep(200 * time.Millisecond)
	if w := dbtest.Get[string](e, `select worker || ' ' || state from jobs`); w != "other running" {
		t.Errorf("the old worker changed the job: %s", w)
	}
}

func TestShutdownReturnsJob(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna := e.User("Anna")
	started := make(chan struct{})
	r := runner(e, jobs.Options{Grace: 50 * time.Millisecond})
	r.Handle("x", jobs.HandlerOpts{}, func(ctx context.Context, _ jobs.Job) error { close(started); <-ctx.Done(); return ctx.Err() })
	if err := enqueue(t, e, e.As(anna.ID), jobs.Spec{Kind: "x", Tenant: anna.Tenant}); err != nil {
		t.Fatal(err)
	}
	stop := start(t, r)
	<-started
	stop()
	if s := dbtest.Get[string](e, `select state || attempts from jobs`); s != "queued0" {
		t.Errorf("after shutdown: %s", s)
	}
}

func TestConcurrencyPerKind(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna := e.User("Anna")
	var now, most, done atomic.Int32
	r := runner(e, jobs.Options{Workers: 3})
	r.Handle("x", jobs.HandlerOpts{Concurrency: 1}, func(context.Context, jobs.Job) error {
		if n := now.Add(1); n > most.Load() {
			most.Store(n)
		}
		time.Sleep(20 * time.Millisecond)
		now.Add(-1)
		done.Add(1)
		return nil
	})
	for range 5 {
		if err := enqueue(t, e, e.As(anna.ID), jobs.Spec{Kind: "x", Tenant: anna.Tenant}); err != nil {
			t.Fatal(err)
		}
	}
	start(t, r)
	eventually(t, "all done", func() bool { return done.Load() == 5 })
	if most.Load() != 1 {
		t.Errorf("%d at once", most.Load())
	}
}

func TestEveryRunsOnOneReplica(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	var mu sync.Mutex
	var runs []time.Time
	var now atomic.Int32
	for range 2 {
		r := runner(e, jobs.Options{})
		r.Every("sweep", 300*time.Millisecond, func(ctx context.Context) error {
			if now.Add(1) > 1 {
				t.Error("two at once")
			}
			defer now.Add(-1)
			if _, ok := tenancy.For(ctx); ok {
				t.Error("a periodic task has an actor")
			}
			mu.Lock()
			runs = append(runs, time.Now())
			mu.Unlock()
			time.Sleep(50 * time.Millisecond)
			return errors.New("an error does not stop the schedule")
		})
		start(t, r)
	}
	eventually(t, "three runs", func() bool { mu.Lock(); defer mu.Unlock(); return len(runs) >= 3 })
	mu.Lock()
	defer mu.Unlock()
	for w := range slices.Chunk(runs, 2) {
		if len(w) == 2 && w[1].Sub(w[0]) < 290*time.Millisecond {
			t.Errorf("runs only %v apart", w[1].Sub(w[0]))
		}
	}
}

func TestBackoffGrowsToAnHour(t *testing.T) {
	t.Parallel()
	if d := jobs.Backoff(1); d < 12*time.Second || d > 18*time.Second {
		t.Errorf("first delay %v", d)
	}
	for _, n := range []int{10, 40, 100} {
		if d := jobs.Backoff(n); d < 48*time.Minute || d > 72*time.Minute {
			t.Errorf("delay %d: %v", n, d)
		}
	}
}

// Two jobs with the same key never run at once: the second one waits.
func TestSameKeyRunsOneAfterTheOther(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna := e.User("Anna")
	ctx := tenancy.With(context.Background(), tenancy.TenantActor(anna.Tenant))
	var running, most, runs atomic.Int32
	first := make(chan struct{}, 1)
	handle := func(context.Context, jobs.Job) error {
		most.Store(max(most.Load(), running.Add(1)))
		select {
		case first <- struct{}{}:
		default:
		}
		time.Sleep(300 * time.Millisecond)
		running.Add(-1)
		runs.Add(1)
		return nil
	}
	for range 2 { // two processes
		r := runner(e, jobs.Options{})
		r.Handle("process", jobs.HandlerOpts{}, handle)
		start(t, r)
	}
	spec := jobs.Spec{Kind: "process", Tenant: anna.Tenant, DedupeKey: "k"}
	if err := enqueue(t, e, ctx, spec); err != nil {
		t.Fatal(err)
	}
	<-first
	if err := enqueue(t, e, ctx, spec); err != nil {
		t.Fatal(err)
	}
	eventually(t, "both jobs", func() bool { return runs.Load() == 2 })
	if most.Load() != 1 {
		t.Errorf("%d jobs with the same key ran at once", most.Load())
	}
}

// A crashed job is taken over before its follower starts.
func TestFollowerWaitsForCrashedJob(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna := e.User("Anna")
	e.Exec(`insert into jobs (kind, tenant_id, state, dedupe_key, locked_until, worker, attempts, run_at, payload) values
		('process', $1, 'running', 'k', now() - interval '1 second', 'gone', 1, now(), '1'),
		('process', $1, 'queued', 'k', null, null, 0, now() - interval '1 hour', '2')`, anna.Tenant)
	var mu sync.Mutex
	var order []string
	r := runner(e, jobs.Options{})
	r.Handle("process", jobs.HandlerOpts{}, func(_ context.Context, j jobs.Job) error {
		mu.Lock()
		defer mu.Unlock()
		order = append(order, string(j.Payload))
		return nil
	})
	start(t, r)
	eventually(t, "both jobs", func() bool { mu.Lock(); defer mu.Unlock(); return len(order) == 2 })
	if !slices.Equal(order, []string{"1", "2"}) {
		t.Errorf("order = %v", order)
	}
}

// The AI that people have brought can be silent. All archives that use one share
// a single place, so the others go on.
func TestOwnAIsShareOnePlace(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna, ben, carl := e.User("Anna"), e.User("Ben"), e.User("Carl")
	e.Exec(`insert into ai_tenants (tenant_id, own) values ($1, true), ($2, true)`, anna.Tenant, ben.Tenant)
	r := runner(e, jobs.Options{Workers: 4})
	type seen struct{ kind, who string }
	started, end := make(chan seen, 20), make(chan struct{})
	names := map[string]string{string(anna.Tenant): "own", string(ben.Tenant): "own", string(carl.Tenant): "other"}
	for kind, asks := range map[string]bool{"classify": true, "process": false} {
		r.Handle(kind, jobs.HandlerOpts{Concurrency: 2, AsksAI: asks}, func(_ context.Context, j jobs.Job) error {
			started <- seen{kind, names[string(j.Tenant)]}
			if names[string(j.Tenant)] == "own" {
				<-end
			}
			return nil
		})
	}
	for _, p := range []dbtest.Person{anna, ben, carl} {
		for _, kind := range []string{"classify", "process"} {
			for range 2 {
				if err := enqueue(t, e, e.As(p.ID), jobs.Spec{Kind: kind, Tenant: p.Tenant}); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	start(t, r)
	count := func(sql string) int { return dbtest.Get[int](e, `select count(*) from jobs where `+sql) }
	eventually(t, "Carl's are done", func() bool {
		return count(`state = 'done' and kind = 'classify' and tenant_id = '`+string(carl.Tenant)+`'`) == 2
	})
	if n := count(`state = 'running' and kind = 'classify'`); n != 1 {
		t.Errorf("%d jobs with an own AI at once", n)
	}
	eventually(t, "other kinds have their places", func() bool { return count(`state = 'running' and kind = 'process'`) == 2 })
	close(end)
	eventually(t, "all done", func() bool { return count(`state = 'done'`) == 12 })
}
