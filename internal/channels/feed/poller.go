package feed

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/db"
	"aktenfuchs/internal/metrics"
	"aktenfuchs/internal/model"
)

const (
	defaultLease = time.Minute
	defaultTick  = time.Second
	finishTime   = 20 * time.Second
)

// Result is the outcome of a poll without error.
type Result struct {
	More bool   // poll again at once
	Note string // works, but somebody should look at this
}

// Poller polls all channels of some kinds. A channel is due at a time and
// leased to one process, so any number of processes may run pollers.
type Poller struct {
	App      *app.App
	Kinds    []string
	Interval time.Duration
	MaxPause time.Duration // after many failures
	Parallel int
	Poll     func(ctx context.Context, c Channel) (Result, error)

	Lease time.Duration // default 1 minute, renewed three times per lease
	Tick  time.Duration // default 1 s
}

// Run polls until ctx ends and waits for the polls that run then.
func (p Poller) Run(ctx context.Context) error {
	if p.Lease == 0 {
		p.Lease = defaultLease
	}
	if p.Tick == 0 {
		p.Tick = defaultTick
	}
	worker := string(model.NewID())
	slots := make(chan struct{}, p.Parallel)
	var wg sync.WaitGroup
	defer wg.Wait()
	tick := time.NewTicker(p.Tick)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case slots <- struct{}{}:
		}
		id, ok, err := p.claim(ctx, worker)
		if ok {
			wg.Go(func() {
				defer func() { <-slots }()
				p.work(ctx, worker, id)
			})
			continue
		}
		<-slots
		if err != nil && ctx.Err() == nil {
			p.App.Log.Error("claim channels", "err", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}

func (p Poller) claim(ctx context.Context, worker string) (id model.ID, ok bool, err error) {
	err = p.App.DB.System(ctx, db.Ingress, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `update channel_polls set worker = $2, claimed_at = clock_timestamp(), locked_until = now() + make_interval(secs => $3)
			where channel_id = (select p.channel_id from channel_polls p join channels c on c.id = p.channel_id
				where c.enabled and c.kind = any ($1::text[]) and p.next_at <= now() and (p.locked_until is null or p.locked_until < now())
				order by p.next_at limit 1 for update of p skip locked)
			returning channel_id`, p.Kinds, worker, p.Lease.Seconds()).Scan(&id)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return id, err == nil, err
}

func (p Poller) work(ctx context.Context, worker string, id model.ID) {
	log := p.App.Log.With("channel", id)
	run, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := p.heartbeat(run, cancel, worker, id)
	c, err := Load(run, p.App, id)
	var res Result
	if err == nil {
		start := time.Now()
		res, err = p.protect(run, c)
		if run.Err() == nil {
			result := metrics.OK
			if err != nil {
				result = metrics.Error
			}
			p.App.Metrics.ChannelPolls.WithLabelValues(string(c.Kind), result).Inc()
			metrics.Since(p.App.Metrics.ChannelDuration.WithLabelValues(string(c.Kind)), start)
		}
	}
	stop()
	if run.Err() != nil && ctx.Err() == nil {
		log.Warn("lost the lease of a channel")
		return // another process has it
	}

	// The result is stored also while the process stops.
	stopped := err != nil && ctx.Err() != nil
	store, done := context.WithTimeout(context.WithoutCancel(ctx), finishTime)
	defer done()
	if !stopped && !errors.Is(err, ErrNoChannel) {
		h := Health{OK: err == nil, Problem: res.Note}
		if err != nil {
			var known bool
			h.Code = CodeOf(err)
			if h.Problem, known = Explain(err); known {
				log.Warn("poll channel", "err", err)
			} else {
				log.Error("poll channel", "err", err)
			}
		}
		if err := Report(store, p.App, id, h); err != nil {
			log.Error("store channel health", "err", err)
		}
	}
	if err := p.release(store, worker, id, res.More || stopped, err != nil && !stopped); err != nil {
		log.Error("release channel", "err", err)
	}
}

func (p Poller) protect(ctx context.Context, c Channel) (res Result, err error) {
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("panic: %v\n%s", v, debug.Stack())
		}
	}()
	return p.Poll(ctx, c)
}

// release sets the next time. If the channel was changed during the poll, it
// is due already and stays so. Failures double the pause.
func (p Poller) release(ctx context.Context, worker string, id model.ID, again, failed bool) error {
	return p.App.DB.System(ctx, db.Ingress, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update channel_polls set worker = null, locked_until = null,
				failures = case when $4::boolean then failures + 1 else 0 end,
				next_at = case when $3::boolean or next_at > claimed_at then now()
					when $4::boolean then now() + make_interval(secs => least($5::float8 * power(2, least(failures, 20)), $6::float8))
					else now() + make_interval(secs => $5::float8) end
			where channel_id = $1 and worker = $2`, id, worker, again, failed, p.Interval.Seconds(), p.MaxPause.Seconds())
		return err
	})
}

func (p Poller) heartbeat(ctx context.Context, cancel func(), worker string, id model.ID) (stop func()) {
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		expires := time.Now().Add(p.Lease)
		tick := time.NewTicker(p.Lease / 3)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			now, held := time.Now(), false
			hctx, hcancel := context.WithDeadline(ctx, expires)
			err := p.App.DB.System(hctx, db.Ingress, func(ctx context.Context, tx pgx.Tx) error {
				tag, err := tx.Exec(ctx, `update channel_polls set locked_until = now() + make_interval(secs => $3)
					where channel_id = $1 and worker = $2`, id, worker, p.Lease.Seconds())
				held = tag.RowsAffected() == 1
				return err
			})
			hcancel()
			switch {
			case err == nil && held:
				expires = now.Add(p.Lease)
			case err == nil || !time.Now().Before(expires):
				cancel()
				return
			}
		}
	})
	return func() { close(done); wg.Wait() }
}
