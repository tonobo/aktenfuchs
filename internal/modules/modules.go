// Package modules lists all modules of the application.
package modules

import (
	"context"
	"fmt"
	"log/slog"

	"aktenfuchs/internal/ai"
	"aktenfuchs/internal/app"
	"aktenfuchs/internal/backup"
	"aktenfuchs/internal/channels"
	"aktenfuchs/internal/chat"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/deadlines"
	"aktenfuchs/internal/demo"
	"aktenfuchs/internal/documents"
	"aktenfuchs/internal/duplicates"
	"aktenfuchs/internal/einvoice"
	"aktenfuchs/internal/escl"
	"aktenfuchs/internal/export"
	"aktenfuchs/internal/firefly"
	"aktenfuchs/internal/ingest"
	"aktenfuchs/internal/integrity"
	"aktenfuchs/internal/mail"
	"aktenfuchs/internal/mcp"
	"aktenfuchs/internal/paperless"
	"aktenfuchs/internal/push"
	"aktenfuchs/internal/search"
	"aktenfuchs/internal/shares"
	"aktenfuchs/internal/stacks"
	"aktenfuchs/internal/stats"
	"aktenfuchs/internal/taxonomy"
	"aktenfuchs/internal/tenants"
	"aktenfuchs/internal/tips"
	"aktenfuchs/internal/watch"
	"aktenfuchs/internal/webhooks"
)

// all is the order of registration: who offers a service comes before who uses
// it. The order does not matter for correctness, services are looked up late.
var all = []struct {
	name     string
	register func(*app.App) error
}{
	{"ai", ai.Register},
	{"einvoice", einvoice.Register},
	{"tenants", tenants.Register},
	{"taxonomy", taxonomy.Register},
	{"shares", shares.Register},
	{"documents", documents.Register},
	{"deadlines", deadlines.Register},
	{"stats", stats.Register},
	{"push", push.Register},
	{"webhooks", webhooks.Register},
	{"firefly", firefly.Register},
	{"tips", tips.Register},
	{"ingest", ingest.Register},
	{"stacks", stacks.Register},
	{"duplicates", duplicates.Register},
	{"search", search.Register},
	{"chat", chat.Register},
	{"mcp", mcp.Register},
	{"channels", channels.Register},
	{"mail", mail.Register},
	{"watch", watch.Register},
	{"escl", escl.Register},
	{"export", export.Register},
	{"paperless", paperless.Register},
	{"integrity", integrity.Register},
	{"backup", backup.Register},
	{"demo", demo.Register},
}

// New builds the application with all modules. It connects to nothing.
func New(ctx context.Context, cfg *config.Config, log *slog.Logger, o app.Options) (*app.App, error) {
	a, err := app.New(ctx, cfg, log, o)
	if err != nil {
		return nil, err
	}
	if err := Register(a); err != nil {
		a.Close()
		return nil, err
	}
	return a, nil
}

// Register adds all modules to a.
func Register(a *app.App) error {
	for _, m := range all {
		if err := m.register(a); err != nil {
			return fmt.Errorf("register %s: %w", m.name, err)
		}
	}
	return a.Err()
}
