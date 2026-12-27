package events_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/events"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/metrics"
	"aktenfuchs/internal/tenancy"
)

func TestEventsReachEverybodyWithAccess(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna, ben, cleo := e.User("Anna"), e.User("Ben"), e.User("Cleo")
	doc := e.Document(anna.Tenant, "Brief")
	e.ShareDocument(anna.Tenant, doc, ben.Tenant, "read")

	hub := events.NewHub(e.DB, slog.New(slog.DiscardHandler), metrics.New(nil, metrics.Options{}))
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	go func() { _ = hub.Run(ctx) }()
	ch, cancel := hub.Subscribe()
	defer cancel()

	actor := func(p dbtest.Person) tenancy.Actor {
		a, err := e.DB.Actor(t.Context(), p.ID)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	// The hub ignores what was there before its first poll, so publish until
	// something arrives.
	deadline := time.After(10 * time.Second)
	for {
		if err := e.DB.Tx(e.As(anna.ID), func(ctx context.Context, tx pgx.Tx) error {
			return events.PublishDocument(ctx, tx, doc)
		}); err != nil {
			t.Fatal(err)
		}
		select {
		case ev := <-ch:
			if ev.Type != events.TypeDocument || ev.Document != doc || string(ev.Data) == "" {
				t.Errorf("event %+v", ev)
			}
			if !ev.For(actor(anna)) || !ev.For(actor(ben)) || ev.For(actor(cleo)) {
				t.Errorf("wrong audience %v", ev.Audience)
			}
			return
		case <-time.After(300 * time.Millisecond):
		case <-deadline:
			t.Fatal("no event arrived")
		}
	}
}

func TestStrangersCannotPublishOrAudit(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	doc := e.Document(anna.Tenant, "Brief")
	for name, fn := range map[string]func(context.Context, pgx.Tx) error{
		"publish": func(ctx context.Context, tx pgx.Tx) error {
			return events.Publish(ctx, tx, events.Event{Type: events.TypeDocument, Tenant: anna.Tenant, Document: doc})
		},
		"audit": func(ctx context.Context, tx pgx.Tx) error {
			return events.Audit(ctx, tx, anna.Tenant, doc, "viewed", nil)
		},
	} {
		if err := e.DB.Tx(e.As(ben.ID), fn); !errors.Is(httpx.FromError(err), httpx.ErrForbidden) {
			t.Errorf("%s: %v", name, err)
		}
		if err := e.DB.Tx(e.As(anna.ID), fn); err != nil {
			t.Errorf("%s by the owner: %v", name, err)
		}
	}
	if who := dbtest.Get[string](e, `select actor_name from audit_log`); who != "Anna" {
		t.Errorf("actor %q", who)
	}
}
