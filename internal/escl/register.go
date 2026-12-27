// Package escl talks to network scanners. eSCL, also called AirScan or Mopria
// Scan, is plain HTTP with XML.
package escl

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/channels/feed"
	"aktenfuchs/internal/jobs"
	"aktenfuchs/internal/model"
)

const (
	jobKind     = "scan"
	scanTimeout = 30 * time.Minute
)

type payload struct {
	Channel model.ID `json:"channel"`
	Options Options  `json:"options"`
}

// Register adds the module to the application.
func Register(a *app.App) error {
	// One attempt only: a second one would find an empty feeder, or scan twice.
	a.Jobs.Handle(jobKind, jobs.HandlerOpts{Concurrency: 2, Timeout: scanTimeout, MaxAttempts: 1}, func(ctx context.Context, j jobs.Job) error {
		var p payload
		if err := json.Unmarshal(j.Payload, &p); err != nil {
			return jobs.Permanent(err)
		}
		c, err := feed.Load(ctx, a, p.Channel)
		if err != nil || c.Tenant != j.Tenant {
			return jobs.Permanent(feed.ErrNoChannel)
		}
		if err := report(ctx, a, c, scan(ctx, a, c, p.Options)); err != nil {
			return jobs.Permanent(err)
		}
		return nil
	})
	return nil
}

// Start queues a scan in the transaction of the request. Two scans on one
// device run one after the other.
func Start(ctx context.Context, tx pgx.Tx, c feed.Channel, o Options) error {
	return jobs.Enqueue(ctx, tx, jobs.Spec{Kind: jobKind, Tenant: c.Tenant, Payload: payload{c.ID, o}, DedupeKey: jobKind + ":" + string(c.ID)})
}

// report stores how a scan went and returns err in words.
func report(ctx context.Context, a *app.App, c feed.Channel, err error) error {
	h := feed.Health{OK: err == nil}
	if err != nil {
		var known bool
		if h.Problem, known = feed.Explain(err); !known {
			a.Log.Error("scan", "channel", c.ID, "err", err)
		}
		err = feed.Problem(h.Problem)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), storeTimeout)
	defer cancel()
	if err := feed.Report(ctx, a, c.ID, h); err != nil {
		a.Log.Error("store channel health", "channel", c.ID, "err", err)
	}
	return err
}
