package ingest

import (
	"cmp"
	"context"
	"time"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/model"
)

// Sweep runs the periodic work now.
func Sweep(ctx context.Context, a *app.App) error { return newService(a).sweep(ctx) }

// Arrive ends the processing of a document.
func Arrive(ctx context.Context, a *app.App, id model.ID) error {
	return newService(a).arrive(ctx, id, false)
}

// Resume lets waiting documents go on now.
func Resume(ctx context.Context, a *app.App) error { return newService(a).resume(ctx) }

// Limits that tests change.
type Limits struct {
	Batch      int           // pages per OCR request
	Budget     time.Duration // of a run
	InkTime    time.Duration
	InkTimeout int
	Entries    int // in a mail or archive
	MailPages  int
	LookedAt   int
}

// RegisterWithBatch is Register with another number of pages per OCR request.
func RegisterWithBatch(n int) func(*app.App) error { return RegisterWith(Limits{Batch: n}) }

// RegisterWith is Register with other limits, where they are set.
func RegisterWith(l Limits) func(*app.App) error {
	return func(a *app.App) error {
		s := newService(a)
		s.limits.ocrBatch = cmp.Or(l.Batch, s.limits.ocrBatch)
		s.limits.jobBudget = cmp.Or(l.Budget, s.limits.jobBudget)
		s.limits.inkTimeout = cmp.Or(l.InkTimeout, s.limits.inkTimeout)
		s.limits.entries = cmp.Or(l.Entries, s.limits.entries)
		s.limits.mailPages = cmp.Or(l.MailPages, s.limits.mailPages)
		s.limits.lookedAt = cmp.Or(l.LookedAt, s.limits.lookedAt)
		s.pdf.InkTime = l.InkTime
		a.Services.SetIngestor(s)
		s.routes()
		s.jobs()
		return nil
	}
}
