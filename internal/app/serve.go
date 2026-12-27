package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"aktenfuchs/migrations"
)

const (
	shutdownGrace     = 25 * time.Second
	readHeaderTimeout = 10 * time.Second
	idleTimeout       = 2 * time.Minute
	restartMin        = time.Second
	restartMax        = time.Minute
	schemaPause       = 2 * time.Second
)

// ParseRoles reads a list such as "web,worker".
func ParseRoles(s string) ([]Role, error) {
	var roles []Role
	for part := range strings.SplitSeq(s, ",") {
		r := Role(strings.TrimSpace(part))
		if !slices.Contains([]Role{RoleWeb, RoleWorker, RoleIngest}, r) {
			return nil, fmt.Errorf("unknown role %q, want web, worker or ingest", r)
		}
		if !slices.Contains(roles, r) {
			roles = append(roles, r)
		}
	}
	return roles, nil
}

// Serve does the work of the roles until ctx ends, then finishes what is
// running. ready, if not nil, gets the address of the web server.
func (a *App) Serve(ctx context.Context, roles []Role, ready func(addr net.Addr)) error {
	if err := a.Err(); err != nil {
		return err
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var wg sync.WaitGroup
	start := func(name string, fn func(ctx context.Context) error) {
		wg.Go(func() { a.supervise(ctx, name, fn) })
	}

	// Listen first: a port in use should fail at once.
	var servers []func()
	listen := func(addr string, h http.Handler) (net.Addr, error) {
		l, err := net.Listen("tcp", addr)
		if err != nil {
			return nil, err
		}
		srv := &http.Server{Handler: h, ReadHeaderTimeout: readHeaderTimeout, IdleTimeout: idleTimeout,
			ErrorLog: slog.NewLogLogger(a.Log.Handler(), slog.LevelWarn)}
		servers = append(servers, func() {
			wg.Go(func() {
				if err := srv.Serve(l); !errors.Is(err, http.ErrServerClosed) {
					cancel(fmt.Errorf("server on %s: %w", l.Addr(), err))
				}
			})
			wg.Go(func() {
				<-ctx.Done()
				stop, done := context.WithTimeout(context.WithoutCancel(ctx), shutdownGrace)
				defer done()
				if err := srv.Shutdown(stop); err != nil {
					_ = srv.Close()
				}
			})
		})
		return l.Addr(), nil
	}

	if a.Config.MetricsListen != "" && a.Config.MetricsListen != "off" {
		mux := http.NewServeMux()
		mux.Handle("GET /metrics", a.Metrics.Handler())
		a.alive(mux)
		a.ready(mux)
		if _, err := listen(a.Config.MetricsListen, mux); err != nil {
			return fmt.Errorf("metrics: %w", err)
		}
	}
	if slices.Contains(roles, RoleWeb) {
		addr, err := listen(a.Config.Listen, a.Handler())
		if err != nil {
			return fmt.Errorf("web: %w", err)
		}
		a.Log.Info("listening", "addr", addr.String(), "url", a.Config.BaseURL)
		if ready != nil {
			ready(addr) // connections queue up until Serve below
		}
	}
	for _, s := range servers {
		s()
	}
	// During an update this can start before the migration has ended. Work on the
	// old schema would only fail and use up its attempts.
	a.waitForSchema(ctx)
	if ctx.Err() == nil {
		if err := a.Auth.EnsureAdmin(ctx); err != nil {
			cancel(fmt.Errorf("first admin: %w", err))
		}
	}
	if ctx.Err() == nil {
		if slices.Contains(roles, RoleWeb) {
			// The hub closes its subscriptions when ctx ends, which ends the open
			// event streams and lets the server shut down.
			start("events", a.Events.Run)
		}
		if slices.Contains(roles, RoleWorker) {
			start("jobs", a.Jobs.Run)
		}
		for _, b := range a.background {
			if slices.Contains(roles, b.role) {
				start(b.name, b.fn)
			}
		}
	}
	<-ctx.Done()
	a.Log.Info("stopping")
	wg.Wait()
	if err := context.Cause(ctx); !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}

// waitForSchema returns when the database has all migrations of this version, or
// ctx has ended. Meanwhile /readyz says that it is not ready.
func (a *App) waitForSchema(ctx context.Context) {
	for n := 0; ; n++ {
		err := a.DB.Current(ctx, migrations.Files)
		if err == nil || ctx.Err() != nil {
			return
		}
		if n%15 == 0 {
			a.Log.Warn("waiting for the database and its migration", "err", err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(schemaPause):
		}
	}
}

// supervise starts fn again when it fails.
func (a *App) supervise(ctx context.Context, name string, fn func(ctx context.Context) error) {
	wait := restartMin
	for ctx.Err() == nil {
		begin := time.Now()
		err := safely(func() error { return fn(ctx) })
		if ctx.Err() != nil || err == nil {
			return
		}
		if time.Since(begin) > restartMax {
			wait = restartMin
		}
		a.Metrics.Restarts.WithLabelValues(name).Inc()
		a.Log.Error("background work failed, starting it again", "name", name, "in", wait, "err", err)
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
		wait = min(wait*2, restartMax)
	}
}

func safely(fn func() error) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v", p)
		}
	}()
	return fn()
}
