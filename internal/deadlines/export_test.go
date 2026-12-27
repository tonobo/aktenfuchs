package deadlines

import (
	"context"
	"time"

	"aktenfuchs/internal/app"
)

// RegisterAt is Register with a clock.
func RegisterAt(now func() time.Time, remind *func(ctx context.Context) error) func(*app.App) error {
	return func(a *app.App) error {
		s := newService(a)
		s.now = now
		s.register(a)
		*remind = func(ctx context.Context) error { return s.remind(ctx, a.EachTenant) }
		return nil
	}
}

// Fold and Escape are for tests of the calendar format.
var (
	Fold   = fold
	Escape = escape
)
