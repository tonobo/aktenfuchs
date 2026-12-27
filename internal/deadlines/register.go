// Package deadlines keeps due dates, reminders and the calendar feed.
package deadlines

import (
	"context"
	"time"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/db"
	"aktenfuchs/internal/jobs"
)

const (
	jobDerive      = "deadlines.derive"
	remindInterval = 10 * time.Minute
)

// Service implements app.Deadlines.
type Service struct {
	db       *db.DB
	config   *config.Config
	notifier func() app.Notifier
	now      func() time.Time // local time: it decides what "today" is
}

// Register adds the module to the application.
func Register(a *app.App) error {
	s := newService(a)
	s.register(a)
	return nil
}

func newService(a *app.App) *Service {
	return &Service{db: a.DB, config: a.Config, notifier: a.Services.Notifier, now: time.Now}
}

func (s *Service) register(a *app.App) {
	a.Services.SetDeadlines(s)
	a.Jobs.Handle(jobDerive, jobs.HandlerOpts{}, s.runDerive)
	a.Jobs.Every("deadlines.remind", remindInterval, func(ctx context.Context) error { return s.remind(ctx, a.EachTenant) })

	a.Handle("GET /deadlines", s.list)
	a.Handle("POST /deadlines", s.create)
	a.Handle("PATCH /deadlines/{id}", s.change)
	a.Handle("DELETE /deadlines/{id}", s.remove)
	a.Handle("GET /calendar-token", s.showToken)
	a.Handle("POST /calendar-token", s.renewToken)
	a.Handle("POST /calendar-token/enable", s.wakeToken)
	a.Handle("GET /calendar/{token}", s.feed, app.Public(), app.Absolute())
}
