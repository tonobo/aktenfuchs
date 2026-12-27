// Package push sends notifications to devices, by Web Push. It also tells
// webhooks and Firefly III when a document is filed.
package push

import (
	"log/slog"
	"net/http"
	"time"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/db"
	"aktenfuchs/internal/jobs"
	"aktenfuchs/internal/metrics"
	"aktenfuchs/internal/outbound"
)

const (
	jobSend = "push.send"
	// Jobs of the packages webhooks and firefly.
	jobWebhook = "webhook"
	jobFirefly = "firefly.match"

	sendTimeout = 10 * time.Second
)

// services are the push services of the browsers. Those with a dot in front
// stand for all names below.
var services = []string{"fcm.googleapis.com", ".push.services.mozilla.com", ".push.apple.com", ".notify.windows.com"}

// Service implements app.Notifier.
type Service struct {
	db       *db.DB
	config   *config.Config
	log      *slog.Logger
	client   *http.Client
	metrics  *metrics.Metrics
	services []string
}

// Register adds the module to the application.
func Register(a *app.App) error { return register(a, services) }

func register(a *app.App, services []string) error {
	s := &Service{db: a.DB, config: a.Config, log: a.Log, client: a.Metrics.Client("push", outbound.Client(a.Config, sendTimeout)), metrics: a.Metrics, services: services}
	a.Services.SetNotifier(s)
	a.Jobs.Handle(jobSend, jobs.HandlerOpts{Concurrency: 2}, s.send)
	a.Handle("GET /push/subscriptions", s.subscriptions)
	a.Handle("POST /push/subscriptions", s.subscribe)
	a.Handle("DELETE /push/subscriptions", s.unsubscribe)
	return nil
}
