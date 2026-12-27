// Package mail receives mail over SMTP and fetches it over IMAP and JMAP. Every
// mail goes to the Ingestor as it is; what becomes of it is decided there.
package mail

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/channels/feed"
	"aktenfuchs/internal/db"
	"aktenfuchs/internal/model"
)

const (
	pollInterval = 2 * time.Minute
	pollMaxPause = time.Hour
	pollParallel = 4

	keepReceived = 30 * 24 * time.Hour
)

// Register adds the module to the application.
func Register(a *app.App) error {
	a.Background(app.RoleIngest, "smtp", func(ctx context.Context) error { return newReceiver(a).run(ctx) })
	a.Background(app.RoleIngest, "mailboxes", feed.Poller{
		App: a, Kinds: []string{string(model.ChannelIMAP), string(model.ChannelJMAP)},
		Interval: pollInterval, MaxPause: pollMaxPause, Parallel: pollParallel,
		Poll: func(ctx context.Context, c feed.Channel) (feed.Result, error) { return fetch(ctx, a, c) },
	}.Run)
	a.Jobs.Every("mail.cleanup", 24*time.Hour, func(ctx context.Context) error {
		return a.EachTenant(ctx, func(ctx context.Context, tenant model.ID) error { return cleanup(ctx, a, tenant) })
	})
	a.Jobs.Every("mail.logins", time.Hour, func(ctx context.Context) error {
		return a.DB.System(ctx, db.Ingress, func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `delete from mailbox_logins where expires_at < now()`)
			return err
		})
	})
	return nil
}

// cleanup forgets mails that came over SMTP. Mails in mailboxes stay known,
// because they are still there.
func cleanup(ctx context.Context, a *app.App, tenant model.ID) error {
	return a.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `delete from mail_seen where tenant_id = $1 and starts_with(mail_key, $2)
			and seen_at < now() - make_interval(secs => $3)`, tenant, smtpKey, keepReceived.Seconds())
		return err
	})
}

// Check tries out a channel of kind smtp, imap or jmap. detail says what was
// found.
func Check(ctx context.Context, a *app.App, c feed.Channel) (detail string, err error) {
	switch c.Kind {
	case model.ChannelSMTP:
		return checkSMTP(ctx, a, c)
	case model.ChannelIMAP:
		return checkIMAP(ctx, a, c)
	default:
		return checkJMAP(ctx, a, c)
	}
}
