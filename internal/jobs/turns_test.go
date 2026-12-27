package jobs_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/jobs"
	"aktenfuchs/internal/metrics"
)

// mailbox queues n jobs for fetched mails, as an import does over hours.
func mailbox(e *dbtest.Env, p dbtest.Person, kind string, n int) {
	doc := e.Document(p.Tenant, "Mail")
	e.Exec(`update documents set source_kind = 'mail' where id = $1`, doc)
	e.Exec(`insert into jobs (kind, tenant_id, document_id, fetched, run_at)
		select $1, $2, $3, true, now() - interval '1 hour' + make_interval(secs => i * 0.01) from generate_series(1, $4::int) i`, kind, p.Tenant, doc, n)
}

// order runs one job after the other and tells whose they were: the payload, or
// the start of the name of the owner.
func order(t *testing.T, e *dbtest.Env, r *jobs.Runner, kinds []string, enough func(seen []string) bool) []string {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	for _, kind := range kinds {
		r.Handle(kind, jobs.HandlerOpts{Concurrency: 1}, func(_ context.Context, j jobs.Job) error {
			mu.Lock()
			defer mu.Unlock()
			seen = append(seen, fmt.Sprintf("%s %s %s", j.Kind, j.Tenant, j.Payload))
			return nil
		})
	}
	stop := start(t, r)
	eventually(t, "enough jobs", func() bool { mu.Lock(); defer mu.Unlock(); return enough(seen) })
	stop()
	return seen
}

func TestALargeMailboxHoldsUpNobody(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna, ben, carl := e.User("Anna"), e.User("Ben"), e.User("Carl")
	mailbox(e, anna, "process", 500)
	mailbox(e, carl, "process", 300)
	mailbox(e, anna, "classify", 500)
	// The same person scans something, and somebody else.
	for _, p := range []dbtest.Person{anna, ben} {
		doc := e.Document(p.Tenant, "Scan")
		if err := enqueue(t, e, e.AsTenant(p.Tenant), jobs.Spec{Kind: "process", Tenant: p.Tenant, Document: doc, Payload: "by hand"}); err != nil {
			t.Fatal(err)
		}
	}
	hand := func(seen []string) (n int) {
		for _, s := range seen {
			if strings.Contains(s, "by hand") {
				n++
			}
		}
		return n
	}
	seen := order(t, e, runner(e, jobs.Options{Workers: 1}), []string{"process", "classify"}, func(seen []string) bool { return hand(seen) == 2 && len(seen) >= 40 })
	if first := seen[:4]; hand(first) != 2 { // four queues, so one round has four jobs
		t.Errorf("the scans wait: %q", first)
	}
	count := map[string]int{}
	for _, s := range seen[4:40] {
		count[strings.TrimSuffix(s, " {}")]++
	}
	for who, n := range count {
		if n < 10 || n > 14 {
			t.Errorf("%s had %d of 36 turns", who, n)
		}
	}
	if len(count) != 3 {
		t.Errorf("turns: %v", count)
	}
}

// Whether a job was fetched is decided where it is queued.
func TestWhatPeopleBringComesFirst(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna := e.User("Anna")
	for _, source := range []string{"upload", "share_target", "camera", "mail", "smtp", "watch", "escl", "import"} {
		doc := e.Document(anna.Tenant, source)
		e.Exec(`update documents set source_kind = $2 where id = $1`, doc, source)
		spec := jobs.Spec{Kind: "process", Tenant: anna.Tenant, Document: doc, DedupeKey: string(doc)}
		fetched := func() bool { return dbtest.Get[bool](e, `select fetched from jobs where document_id = $1`, doc) }
		if err := enqueue(t, e, e.AsTenant(anna.Tenant), spec); err != nil {
			t.Fatal(err)
		}
		if want := source == "mail" || source == "import"; fetched() != want {
			t.Errorf("%s: fetched = %v", source, !want)
		}
		if err := enqueue(t, e, e.As(anna.ID), spec); err != nil {
			t.Fatal(err)
		}
		if fetched() {
			t.Errorf("%s: a person has asked for it, and it waits behind the mails", source)
		}
	}
	if err := enqueue(t, e, e.AsTenant(anna.Tenant), jobs.Spec{Kind: "scan", Tenant: anna.Tenant}); err != nil {
		t.Fatal(err)
	}
	if dbtest.Get[bool](e, `select fetched from jobs where kind = 'scan'`) {
		t.Error("a scan waits behind the mails")
	}
}

// The next job is found through an index, however many wait.
func TestClaimFromALongQueue(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	mailbox(e, anna, "process", 40000)
	mailbox(e, ben, "classify", 10)
	e.Exec(`analyze jobs`)
	begin := time.Now()
	const n = 200
	seen := order(t, e, runner(e, jobs.Options{Workers: 1}), []string{"process", "classify"}, func(seen []string) bool { return len(seen) >= n })
	each := time.Since(begin) / time.Duration(len(seen))
	t.Logf("%v for each job", each)
	if each > 60*time.Millisecond { // to look at the whole queue takes longer
		t.Errorf("%v for each job", each)
	}
}

// A document that a provider chokes on must not ask for ever, while a limit of
// the provider uses up nothing.
func TestOutagesEnd(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna := e.User("Anna")
	var bad, slow, long, dead atomic.Int32
	r := runner(e, jobs.Options{})
	r.Handle("bad", jobs.HandlerOpts{OnDead: func(context.Context, jobs.Job, error) error { dead.Add(1); return nil }},
		func(context.Context, jobs.Job) error {
			bad.Add(1)
			return jobs.Outage(errors.New("503"), time.Millisecond)
		})
	r.Handle("slow", jobs.HandlerOpts{}, func(context.Context, jobs.Job) error {
		if slow.Add(1) < 100 {
			return jobs.RetryAfter(errors.New("429"), time.Millisecond)
		}
		return nil
	})
	r.Handle("long", jobs.HandlerOpts{}, func(context.Context, jobs.Job) error { // many parts, and an outage now and then
		switch n := long.Add(1); {
		case n == 60:
			return nil
		case n%5 == 0:
			return jobs.RetryAfter(errors.New("more pages"), 0)
		default:
			return jobs.Outage(errors.New("503"), time.Millisecond)
		}
	})
	for _, kind := range []string{"bad", "slow", "long"} {
		if err := enqueue(t, e, e.As(anna.ID), jobs.Spec{Kind: kind, Tenant: anna.Tenant}); err != nil {
			t.Fatal(err)
		}
	}
	start(t, r)
	is := func(kind string) string { return dbtest.Get[string](e, `select state from jobs where kind = $1`, kind) }
	eventually(t, "the end of all", func() bool {
		return is("bad") == "dead" && dead.Load() == 1 && is("slow") == "done" && is("long") == "done"
	})
	if n := bad.Load(); n != 10 {
		t.Errorf("%d rounds", n)
	}
	// Started again by the sweep it has one round, by a person all of them.
	e.Exec(`update jobs set state = 'queued', attempts = 0, run_at = now() where kind = 'bad'`)
	eventually(t, "dead again", func() bool { return dead.Load() == 2 })
	if n := bad.Load(); n != 11 {
		t.Errorf("%d rounds after the sweep", n)
	}
}

func TestDeadJobsWithoutDocumentGo(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna := e.User("Anna")
	doc := e.Document(anna.Tenant, "Brief")
	for kind, d := range map[string]any{"old": nil, "seen": doc} {
		e.Exec(`insert into jobs (kind, tenant_id, document_id, state, updated_at) values ($1, $2, $3, 'dead', now() - interval '91 days')`, kind, anna.Tenant, d)
	}
	e.Exec(`insert into jobs (kind, tenant_id, state) values ('new', $1, 'dead')`, anna.Tenant)
	if err := runner(e, jobs.Options{}).Cleanup(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := dbtest.Get[[]string](e, `select array_agg(kind order by kind) from jobs`); !slices.Equal(got, []string{"new", "seen"}) {
		t.Errorf("left: %v", got)
	}
}

func TestPeriodicTasksThatHangOrAreGone(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	e.Exec(`insert into periodic (name, last_error, last_run_at) values ('gone', 'boom', now() - interval '8 days'), ('of the old version', 'boom', now())`)
	r := runner(e, jobs.Options{PeriodicTimeout: 200 * time.Millisecond})
	r.Every("hangs", time.Hour, func(ctx context.Context) error { <-ctx.Done(); return nil })
	start(t, r)
	eventually(t, "the task that hangs fails", func() bool {
		return dbtest.Get[bool](e, `select coalesce((select failing from metrics_periodic where name = 'hangs'), false)`)
	})
	if got := dbtest.Get[[]string](e, `select array_agg(name order by name) from periodic`); !slices.Equal(got, []string{"hangs", "of the old version"}) {
		t.Errorf("tasks: %v", got)
	}
}

// An alert looks at the time of the last run, so one that never ended has one, too.
func TestTasksThatNeverRanHaveATime(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	e.Exec(`insert into periodic (name) values ('new')`)
	if n := dbtest.Get[int](e, `select count(*) from metrics_periodic_runs where last_run is not null`); n != 1 {
		t.Error("no time")
	}
}

// After a restore some kinds rest. However many wait, the others go on.
func TestRestingKindsHoldUpNobody(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna := e.User("Anna")
	e.Exec(`insert into restore_state (snapshot) values ('x')`)
	e.Exec(`insert into jobs (kind, tenant_id, run_at) select 'webhook', $1, now() - interval '1 day' from generate_series(1, 200)`, anna.Tenant)
	if err := enqueue(t, e, e.As(anna.ID), jobs.Spec{Kind: "process", Tenant: anna.Tenant}); err != nil {
		t.Fatal(err)
	}
	seen := order(t, e, runner(e, jobs.Options{Workers: 1}), []string{"webhook", "process"}, func(seen []string) bool { return len(seen) > 0 })
	if len(seen) != 1 || !strings.HasPrefix(seen[0], "process") {
		t.Errorf("%q", seen)
	}
}

// The alert looks at the increase of the counter, which the first dead job after
// a start only has if there was a 0 before.
func TestDeadJobsAreCountedFromZero(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	m := metrics.New(nil, metrics.Options{})
	r := jobs.NewRunner(e.DB, slog.New(slog.DiscardHandler), m, jobs.Options{Poll: 20 * time.Millisecond})
	r.Handle("webhook", jobs.HandlerOpts{}, func(context.Context, jobs.Job) error { return nil })
	start(t, r)
	eventually(t, "a series for dead jobs", func() bool {
		w := httptest.NewRecorder()
		m.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
		return strings.Contains(w.Body.String(), `aktenfuchs_job_results_total{kind="webhook",result="dead"} 0`)
	})
}
