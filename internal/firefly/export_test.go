package firefly

import (
	"context"
	"time"

	"aktenfuchs/internal/app"
)

// RegisterAt is Register with a clock and the periodic task in the hand of the
// test.
func RegisterAt(now time.Time, scan *func(context.Context) error) func(*app.App) error {
	return RegisterWith(now, scan, usual.time, usual.transactions, usual.bytes)
}

// RegisterWith also sets the budget of a run.
func RegisterWith(now time.Time, scan *func(context.Context) error, limit time.Duration, transactions int, bytes int64) func(*app.App) error {
	return func(a *app.App) error {
		s := newService(a)
		s.now = func() time.Time { return now }
		s.budget = budget{limit, transactions, bytes}
		s.register(a)
		*scan = s.scanner(a.EachTenant)
		return nil
	}
}
