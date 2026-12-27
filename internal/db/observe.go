package db

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	packages    = "aktenfuchs/internal/"
	otherModule = "other"
)

// Observer learns how long things take. module is the package that called Tx,
// System or Snapshot, as its path below internal. It never sees statements.
type Observer interface {
	Query(module string, d time.Duration, err error)
	Tx(module string, d time.Duration)
	Acquired(d time.Duration) // a connection
}

// Observe sets the one observer.
func (d *DB) Observe(o Observer) { d.watch.o.Store(&o) }

// Stat returns the numbers of the pool.
func (d *DB) Stat() *pgxpool.Stat { return d.pool.Stat() }

type (
	moduleKey  struct{}
	startKey   struct{}
	acquireKey struct{}
)

// watch is a pgx.QueryTracer and a pgxpool.AcquireTracer.
type watch struct{ o atomic.Pointer[Observer] }

func (w *watch) observer() Observer {
	if o := w.o.Load(); o != nil {
		return *o
	}
	return nil
}

func (w *watch) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, startKey{}, time.Now())
}

func (w *watch) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	o := w.observer()
	start, ok := ctx.Value(startKey{}).(time.Time)
	if o == nil || !ok {
		return
	}
	module, ok := ctx.Value(moduleKey{}).(string)
	if !ok {
		module = otherModule
	}
	o.Query(module, time.Since(start), data.Err)
}

func (w *watch) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	return context.WithValue(ctx, acquireKey{}, time.Now())
}

func (w *watch) TraceAcquireEnd(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireEndData) {
	if start, ok := ctx.Value(acquireKey{}).(time.Time); ok {
		if o := w.observer(); o != nil {
			o.Acquired(time.Since(start))
		}
	}
}

// caller names the package that uses this one.
func caller() string {
	var pcs [16]uintptr
	frames := runtime.CallersFrames(pcs[:runtime.Callers(3, pcs[:])])
	for {
		f, more := frames.Next()
		if name, ok := strings.CutPrefix(f.Function, packages); ok {
			dir, last := "", name
			if i := strings.LastIndexByte(name, '/'); i >= 0 {
				dir, last = name[:i+1], name[i+1:]
			}
			last, _, _ = strings.Cut(last, ".")
			if dir+last != "db" {
				return strings.TrimSuffix(dir+last, "_test")
			}
		}
		if !more {
			return otherModule
		}
	}
}

// Reason sorts the errors of statements into a few kinds.
func Reason(err error) string {
	var pe *pgconn.PgError
	switch {
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case !errors.As(err, &pe):
		return "connection"
	}
	switch pe.Code {
	case "40P01":
		return "deadlock"
	case "40001":
		return "serialization"
	case "55P03":
		return "lock_timeout"
	case "57014":
		return "timeout"
	case "42501":
		return "permission"
	}
	switch pe.Code[:min(2, len(pe.Code))] {
	case "23":
		return "conflict"
	case "08", "57":
		return "connection"
	}
	return otherModule
}
