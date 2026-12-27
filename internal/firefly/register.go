// Package firefly links invoices to Firefly III transactions. It only reads
// from Firefly III, there is no code that could write.
package firefly

import (
	"log/slog"
	"net/http"
	"time"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/db"
	"aktenfuchs/internal/jobs"
	"aktenfuchs/internal/outbound"
)

const (
	jobMatch     = "firefly.match" // queued by package push, see Notifier.DocumentFiled
	scanInterval = 12 * time.Hour
	timeout      = 30 * time.Second
)

// usual is far more than a household needs.
var usual = budget{time: time.Minute, transactions: 10_000, bytes: 32 << 20}

// budget is what one run for one tenant may use. A run that needs more fails: a
// match that is clear among some transactions may not be clear among all.
type budget struct {
	time         time.Duration
	transactions int
	bytes        int64
}

type service struct {
	db        *db.DB
	config    *config.Config
	log       *slog.Logger
	client    *http.Client
	documents func() app.Documents
	now       func() time.Time
	budget    budget
}

// Register adds the module to the application.
func Register(a *app.App) error {
	newService(a).register(a)
	return nil
}

func newService(a *app.App) *service {
	return &service{db: a.DB, config: a.Config, log: a.Log, client: a.Metrics.Client("firefly", outbound.Client(a.Config, timeout)),
		documents: a.Services.Documents, now: time.Now, budget: usual}
}

func (s *service) register(a *app.App) {
	a.Jobs.Handle(jobMatch, jobs.HandlerOpts{Concurrency: 1}, s.matchOne)
	// Most bills are filed before they are paid, so all open ones are looked at
	// again.
	a.Jobs.Every("firefly.scan", scanInterval, s.scanner(a.EachTenant))
	a.Handle("GET /integrations/firefly", s.settings)
	a.Handle("PUT /integrations/firefly", s.change)
	a.Handle("GET /integrations/firefly/suggestions", s.suggestions)
	a.Handle("POST /integrations/firefly/suggestions/{id}/accept", s.accept)
	a.Handle("POST /integrations/firefly/suggestions/{id}/dismiss", s.dismiss)
}
