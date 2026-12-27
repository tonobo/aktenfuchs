package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"os"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/db"
	"aktenfuchs/internal/events"
	"aktenfuchs/internal/metrics"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/tenancy"
)

const (
	defaultPoll        = time.Second
	defaultLease       = time.Minute
	defaultGrace       = 20 * time.Second
	defaultMaxAttempts = 8
	defaultTimeout     = 15 * time.Minute
	firstBackoff       = 15 * time.Second
	maxBackoff         = time.Hour
	keepDone           = 7 * 24 * time.Hour
	keepDead           = 90 * 24 * time.Hour // without a document, on which it could be seen
	keepUnknown        = 7 * 24 * time.Hour  // periodic tasks that no version runs any more
	// A task that takes longer hangs. The first backup can take most of a day,
	// and goes on where it was.
	periodicTimeout = 24 * time.Hour
	// So often a job may meet an outage. With growing pauses that is some hours.
	maxOutages  = 10
	maxErrorLen = 2000
)

// claimSQL looks at a few jobs of each tenant and kind through jobs_next, never
// at the whole queue. Several, because others may be taking the first ones. Only
// the last step locks, one row after the other until it has one: there also the
// policy counts that stops some kinds after a restore.
const claimSQL = `
	with own as materialized (select unnest(app_ai_own_tenants()) as id),
	slow as materialized (select distinct r.kind from jobs r where r.state = 'running' and r.locked_until > now() and r.kind = any ($4::text[]) and r.tenant_id in (select id from own)),
	ready as materialized (
		select c.id, false as lost, c.fetched, c.run_at, (select s.started_at from jobs s where s.tenant_id = t.id and s.kind = k.kind and s.started_at is not null
				order by s.started_at desc limit 1) as turn
			from tenants t cross join unnest($1::text[]) k(kind) cross join (values (false), (true)) f(fetched)
			cross join lateral (select q.id, q.fetched, q.run_at from jobs q where q.state = 'queued' and q.tenant_id = t.id and q.kind = k.kind and q.fetched = f.fetched and q.run_at <= now()
				and not exists (select 1 from jobs r where r.state = 'running' and r.dedupe_key = q.dedupe_key and r.kind = q.kind and r.tenant_id = q.tenant_id)
				order by q.run_at limit 4) c
			where not (k.kind in (select kind from slow) and t.id in (select id from own))
		union all select q.id, q.state = 'running', q.fetched, q.run_at, null from jobs q where q.kind = any ($1::text[])
			and not (q.kind in (select kind from slow) and q.tenant_id in (select id from own) and q.tenant_id is not null)
			and (q.state = 'running' and q.locked_until < now() or q.state = 'queued' and q.tenant_id is null and q.run_at <= now()
				and not exists (select 1 from jobs r where r.state = 'running' and r.dedupe_key = q.dedupe_key and r.kind = q.kind and r.tenant_id is null)))
	update jobs set state = 'running', attempts = attempts + 1, worker = $2, started_at = now(),
		locked_until = now() + make_interval(secs => $3), updated_at = now()
	where id = (select l.id from (select id from ready order by lost desc, turn nulls first, fetched, run_at) n
		cross join lateral (select j.id from jobs j where j.id = n.id and (j.state = 'queued' or j.locked_until < now()) for update skip locked) l limit 1)
	returning id, kind, tenant_id, document_id, attempts, payload, outages,
		case when old.state = 'queued' then extract(epoch from now() - run_at)::float8 end`

var errShutdown = errors.New("jobs: shutting down")

// HandlerOpts tunes a kind of job. The zero value is fine.
type HandlerOpts struct {
	Concurrency int           // at once per process, default: all workers
	Timeout     time.Duration // for one run, default 15 minutes
	MaxAttempts int           // default 8
	// AsksAI is for jobs that wait for an AI. One that people have brought can be
	// slow or silent, so the jobs of all archives with an own AI together get one
	// place, and the others stay free.
	AsksAI bool
	// OnDead runs in its own context as the job's tenant after the last
	// attempt, e.g. to note the problem on the document.
	OnDead func(ctx context.Context, j Job, cause error) error
}

// Options tunes the runner. The zero value is right outside tests.
type Options struct {
	Workers int           // jobs at once, default 4
	Poll    time.Duration // default 1 s
	Lease   time.Duration // default 1 minute, renewed three times per lease
	Grace   time.Duration // time for running jobs at shutdown, default 20 s
	// PeriodicTimeout ends a periodic task that hangs, default 24 hours.
	PeriodicTimeout time.Duration
	Backoff         func(attempt int) time.Duration
}

// Runner claims and runs jobs.
type Runner struct {
	db       *db.DB
	log      *slog.Logger
	metrics  *metrics.Metrics
	opts     Options
	worker   string
	handlers map[string]handler
	periodic map[string]periodic

	mu      sync.Mutex
	running map[string]int
	wg      sync.WaitGroup
}

type handler struct {
	opts HandlerOpts
	fn   func(ctx context.Context, j Job) error
}

type periodic struct {
	interval time.Duration
	fn       func(ctx context.Context) error
}

// NewRunner returns a runner; register handlers, then call Run.
func NewRunner(d *db.DB, log *slog.Logger, m *metrics.Metrics, o Options) *Runner {
	if o.Workers <= 0 {
		o.Workers = 4
	}
	if o.Poll <= 0 {
		o.Poll = defaultPoll
	}
	if o.Lease <= 0 {
		o.Lease = defaultLease
	}
	if o.Grace <= 0 {
		o.Grace = defaultGrace
	}
	if o.PeriodicTimeout <= 0 {
		o.PeriodicTimeout = periodicTimeout
	}
	if o.Backoff == nil {
		o.Backoff = Backoff
	}
	host, _ := os.Hostname()
	return &Runner{db: d, log: log, metrics: m, opts: o, worker: host + "/" + string(model.NewID()),
		handlers: map[string]handler{}, periodic: map[string]periodic{}, running: map[string]int{}}
}

// Backoff doubles from 15 seconds up to an hour, give or take a fifth.
func Backoff(attempt int) time.Duration {
	d := maxBackoff
	if attempt < 12 {
		d = min(firstBackoff<<(attempt-1), maxBackoff)
	}
	return time.Duration(float64(d) * (0.8 + 0.4*rand.Float64()))
}

// Handle registers fn for a kind of job. ctx acts for the job's tenant and ends
// when the timeout is over or the lease is lost. Call it before Run.
func (r *Runner) Handle(kind string, opts HandlerOpts, fn func(ctx context.Context, j Job) error) {
	if _, dup := r.handlers[kind]; dup {
		panic("jobs: two handlers for " + kind)
	}
	if opts.Timeout <= 0 {
		opts.Timeout = defaultTimeout
	}
	if opts.MaxAttempts <= 0 {
		opts.MaxAttempts = defaultMaxAttempts
	}
	r.handlers[kind] = handler{opts, fn}
}

// Every runs fn once per interval, on one worker at a time across all
// processes. ctx has no actor; go through db.TenantIDs for work on tenants.
// Call it before Run.
func (r *Runner) Every(name string, interval time.Duration, fn func(ctx context.Context) error) {
	if _, dup := r.periodic[name]; dup {
		panic("jobs: two periodic tasks named " + name)
	}
	r.periodic[name] = periodic{interval, fn}
}

// Run works until ctx ends, then gives running jobs some time to finish.
func (r *Runner) Run(ctx context.Context) error {
	if err := r.registerPeriodic(ctx); err != nil {
		return fmt.Errorf("jobs: %w", err)
	}
	r.metrics.JobSlots.WithLabelValues("total").Set(float64(r.opts.Workers))
	for kind := range r.handlers { // an alert looks at the increase, also of the first one
		r.metrics.JobResults.WithLabelValues(kind, "dead")
	}
	r.count("", 0) // so that there is a value before the first job
	work, cancel := context.WithCancelCause(context.WithoutCancel(ctx))
	defer cancel(nil)
	tick := time.NewTicker(r.opts.Poll)
	defer tick.Stop()
	free := make(chan struct{}, 1) // a finished job makes room for the next
	for ctx.Err() == nil {
		more, err := r.claimAndStart(ctx, work, free)
		if err != nil && ctx.Err() == nil {
			r.log.Error("claim jobs", "err", err)
		}
		if more && err == nil {
			continue
		}
		select {
		case <-ctx.Done():
		case <-tick.C:
		case <-free:
		}
	}

	done := make(chan struct{})
	go func() { r.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(r.opts.Grace):
		cancel(errShutdown)
		<-done
	}
	return nil
}

func (r *Runner) claimAndStart(ctx, work context.Context, free chan<- struct{}) (started bool, err error) {
	if name, ok, err := r.claimPeriodic(ctx); err != nil {
		return false, err
	} else if ok {
		r.wg.Go(func() { r.runPeriodic(work, name) })
		started = true
	}
	kinds := r.freeKinds()
	if len(kinds) == 0 {
		return started, nil
	}
	j, ok, err := r.claim(ctx, kinds)
	if err != nil || !ok {
		return started, err
	}
	r.count(j.Kind, 1)
	r.wg.Go(func() {
		defer func() {
			r.count(j.Kind, -1)
			select {
			case free <- struct{}{}:
			default:
			}
		}()
		r.run(work, j)
	})
	return true, nil
}

func (r *Runner) count(kind string, n int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.running[kind] += n
	r.metrics.JobSlots.WithLabelValues("busy").Add(float64(n))
}

// freeKinds lists the kinds that may start another job now.
func (r *Runner) freeKinds() (kinds []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	total := 0
	for _, n := range r.running {
		total += n
	}
	if total >= r.opts.Workers {
		return nil
	}
	for kind, h := range r.handlers {
		if h.opts.Concurrency <= 0 || r.running[kind] < h.opts.Concurrency {
			kinds = append(kinds, kind)
		}
	}
	return kinds
}

// claim takes the next job. The kinds of all tenants take turns, so whoever has
// thousands of jobs holds up nobody else. Within a turn comes first what a person
// has brought, then what was fetched, each in the order it was queued. A job waits
// while another with the same dedupe key runs, even if that one has lost its
// lease: then it is taken over first.
func (r *Runner) claim(ctx context.Context, kinds []string) (j Job, ok bool, err error) {
	var delay *float64 // nil if it was taken over from another worker
	asking := []string{}
	for _, kind := range kinds {
		if r.handlers[kind].opts.AsksAI {
			asking = append(asking, kind)
		}
	}
	err = r.db.System(ctx, db.Jobs, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, claimSQL, kinds, r.worker, r.opts.Lease.Seconds(), asking).
			Scan(&j.ID, &j.Kind, &j.Tenant, &j.Document, &j.Attempt, &j.Payload, &j.outages, &delay)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return j, false, nil
	}
	if err == nil && delay != nil {
		r.metrics.JobDelay.WithLabelValues(j.Kind).Observe(*delay)
	}
	return j, err == nil, err
}

func (r *Runner) run(work context.Context, j Job) {
	h := r.handlers[j.Kind]
	log := r.log.With("job", j.ID, "kind", j.Kind, "attempt", j.Attempt)
	base := work
	if j.Tenant != "" {
		base = tenancy.With(base, tenancy.TenantActor(j.Tenant))
	}
	start := time.Now()
	var err error
	if j.Attempt > h.opts.MaxAttempts {
		// Every run before ended without a result, so it probably takes the
		// whole process down.
		err = Permanent(errors.New("the worker stopped in the middle of every attempt"))
	} else {
		ctx, cancel := context.WithTimeout(base, h.opts.Timeout)
		stop := r.heartbeat(ctx, cancel, func(ctx context.Context, tx pgx.Tx) (bool, error) {
			tag, err := tx.Exec(ctx, `update jobs set locked_until = now() + make_interval(secs => $4)
				where id = $1 and worker = $2 and attempts = $3 and state = 'running'`, j.ID, r.worker, j.Attempt, r.opts.Lease.Seconds())
			return tag.RowsAffected() == 1, err
		})
		err = protect(func() error { return h.fn(ctx, j) })
		stop()
		cancel()
	}
	r.metrics.JobDuration.WithLabelValues(j.Kind).Observe(time.Since(start).Seconds())

	// The result must be stored even while the process shuts down.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(base), 30*time.Second)
	defer cancel()
	result, ferr := r.finish(ctx, j, h.opts, err, errors.Is(context.Cause(work), errShutdown))
	if ferr != nil {
		log.Error("store job result; the job will run again", "err", ferr)
		return
	}
	switch result {
	case "ok":
		log.Debug("job done", "duration", time.Since(start))
	case "dead":
		log.Error("job is dead", "err", err)
	default:
		log.Warn("job will be retried", "err", err)
	}
	r.metrics.JobResults.WithLabelValues(j.Kind, result).Inc()
	if result == "dead" && h.opts.OnDead != nil {
		if err := protect(func() error { return h.opts.OnDead(ctx, j, err) }); err != nil {
			log.Error("handle dead job", "err", err)
		}
	}
}

// finish stores the outcome. If another worker has taken the job over, nothing
// happens: the row carries the attempt number.
func (r *Runner) finish(ctx context.Context, j Job, o HandlerOpts, err error, shutdown bool) (result string, _ error) {
	state, attempts, outages, delay := model.JobQueued, j.Attempt, j.outages, time.Duration(0)
	var later *retryAfterError
	switch {
	case err == nil:
		state, result = model.JobDone, "ok"
	case shutdown && !isPermanent(err):
		attempts, result = j.Attempt-1, "retry"
	case isPermanent(err):
		state, result = model.JobDead, "dead"
	case errors.As(err, &later) && later.outage:
		// The pause grows for this job alone: others may work meanwhile.
		outages++
		attempts, delay, result = j.Attempt-1, max(later.after, r.opts.Backoff(outages)), "retry"
		if outages >= maxOutages {
			state, result = model.JobDead, "dead"
		}
	case later != nil:
		attempts, delay, result = j.Attempt-1, later.after, "retry"
		if later.after <= 0 { // it has got on
			outages = 0
		}
	case j.Attempt >= o.MaxAttempts:
		state, result = model.JobDead, "dead"
	default:
		delay, result = r.opts.Backoff(j.Attempt), "retry"
	}
	msg := ""
	if err != nil {
		msg = truncate(err.Error())
	}
	store := func(state model.JobState) error {
		return r.db.System(ctx, db.Jobs, func(ctx context.Context, tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, `update jobs set state = $4, attempts = $5, run_at = now() + make_interval(secs => $6),
					last_error = nullif($7, ''), outages = $8, locked_until = null, worker = null, updated_at = now()
				where id = $1 and worker = $2 and attempts = $3 and state = 'running'`,
				j.ID, r.worker, j.Attempt, string(state), attempts, delay.Seconds(), msg, outages)
			if err != nil || tag.RowsAffected() == 0 || j.Tenant == "" {
				return err
			}
			return events.Publish(ctx, tx, events.Event{Type: events.TypeJob, Tenant: j.Tenant, Document: j.Document,
				Data: model.JobEvent{ID: j.ID, State: state}})
		})
	}
	serr := store(state)
	if state == model.JobQueued && db.IsCode(serr, "23505") {
		// The same job was queued again meanwhile; that one takes over.
		serr = store(model.JobDone)
	}
	return result, serr
}

func (r *Runner) registerPeriodic(ctx context.Context) error {
	return r.db.System(ctx, db.Jobs, func(ctx context.Context, tx pgx.Tx) error {
		for name := range r.periodic {
			if _, err := tx.Exec(ctx, `insert into periodic (name) values ($1) on conflict do nothing`, name); err != nil {
				return err
			}
		}
		// The old version may still run during an update, so not at once.
		_, err := tx.Exec(ctx, `delete from periodic where not name = any ($1::text[]) and coalesce(last_run_at, next_run_at) < now() - make_interval(secs => $2)`,
			slices.Collect(maps.Keys(r.periodic)), keepUnknown.Seconds())
		return err
	})
}

func (r *Runner) claimPeriodic(ctx context.Context) (name string, ok bool, err error) {
	if len(r.periodic) == 0 {
		return "", false, nil
	}
	names := slices.Collect(maps.Keys(r.periodic))
	err = r.db.System(ctx, db.Jobs, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `update periodic set worker = $2, locked_until = now() + make_interval(secs => $3)
			where name = (select name from periodic where name = any ($1::text[]) and next_run_at <= now()
				and (locked_until is null or locked_until < now()) order by next_run_at limit 1 for update skip locked)
			returning name`, names, r.worker, r.opts.Lease.Seconds()).Scan(&name)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return name, err == nil, err
}

func (r *Runner) runPeriodic(work context.Context, name string) {
	p := r.periodic[name]
	ctx, cancel := context.WithTimeout(work, r.opts.PeriodicTimeout)
	stop := r.heartbeat(ctx, cancel, func(ctx context.Context, tx pgx.Tx) (bool, error) {
		tag, err := tx.Exec(ctx, `update periodic set locked_until = now() + make_interval(secs => $3) where name = $1 and worker = $2`,
			name, r.worker, r.opts.Lease.Seconds())
		return tag.RowsAffected() == 1, err
	})
	start := time.Now()
	err := protect(func() error { return p.fn(ctx) })
	if ctx.Err() == context.DeadlineExceeded { //nolint:errorlint // never wrapped
		err = errors.Join(fmt.Errorf("stopped after %v", r.opts.PeriodicTimeout), err)
	}
	metrics.Since(r.metrics.PeriodicDuration.WithLabelValues(name), start)
	stop()
	cancel()
	msg := ""
	if err != nil {
		msg = truncate(err.Error())
		r.log.Error("periodic task failed", "task", name, "err", err)
	}
	ctx, cancel = context.WithTimeout(context.WithoutCancel(work), 30*time.Second)
	defer cancel()
	if err := r.db.System(ctx, db.Jobs, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update periodic set last_run_at = now(), next_run_at = now() + make_interval(secs => $3),
			locked_until = null, worker = null, last_error = nullif($4, '') where name = $1 and worker = $2`,
			name, r.worker, p.interval.Seconds(), msg)
		return err
	}); err != nil {
		r.log.Error("store result of periodic task", "task", name, "err", err)
	}
}

// Cleanup deletes finished jobs after a week, and after three months dead ones
// that belong to no document. The others stay until somebody retries them or
// their document goes.
func (r *Runner) Cleanup(ctx context.Context) error {
	return r.db.System(ctx, db.Jobs, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `delete from jobs where state = 'done' and updated_at < now() - make_interval(secs => $1)
			or state = 'dead' and document_id is null and updated_at < now() - make_interval(secs => $2)`, keepDone.Seconds(), keepDead.Seconds())
		return err
	})
}

// heartbeat renews a lease in the background and cancels the work when it is
// lost. Call the result to end it.
func (r *Runner) heartbeat(ctx context.Context, cancel func(), renew func(ctx context.Context, tx pgx.Tx) (bool, error)) (stop func()) {
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		expires := time.Now().Add(r.opts.Lease)
		tick := time.NewTicker(r.opts.Lease / 3)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			now := time.Now()
			ok := false
			hctx, hcancel := context.WithDeadline(ctx, expires)
			err := r.db.System(hctx, db.Jobs, func(ctx context.Context, tx pgx.Tx) (err error) {
				ok, err = renew(ctx, tx)
				return err
			})
			hcancel()
			switch {
			case err == nil && ok:
				expires = now.Add(r.opts.Lease)
			case err == nil || !time.Now().Before(expires):
				r.metrics.JobLeasesLost.Inc()
				r.log.Warn("lease lost, stopping the work", "err", err)
				cancel()
				return
			}
		}
	})
	return func() { close(done); wg.Wait() }
}

// protect turns a panic into an error, so one bad document cannot stop the
// worker.
func protect(fn func() error) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v\n%s", p, debug.Stack())
		}
	}()
	return fn()
}

// truncate makes an error text that Postgres accepts.
func truncate(s string) string {
	if len(s) > maxErrorLen {
		s = s[:maxErrorLen]
	}
	return strings.ReplaceAll(strings.ToValidUTF8(s, "\uFFFD"), "\x00", "")
}
