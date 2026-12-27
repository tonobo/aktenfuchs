package deadlines

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/db"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/tenancy"
)

// Reminders go out between these hours of the server's local time.
const (
	firstHour = 8
	lastHour  = 20
)

// Each deadline reminds once: early enough to do something about it, and if it
// was found late, only while that still makes sense. $1 is today.
const (
	dueDerived = ` and l.derived and (
			(l.kind = 'due' and $1::date between l.date - 3 and l.date + 7)
		or (l.kind = 'cancel_by' and $1::date between l.date - 14 and l.date)
		or (l.kind = 'warranty' and $1::date between l.date - 30 and l.date))
		and d.tenant_id = any (app_edit_tenants())`
	dueReminders = ` and l.kind = 'reminder' and $1::date between l.date and l.date + 7
		and l.tenant_id = (select t.id from tenants t where t.user_id = app_user())`
)

type eachTenant func(ctx context.Context, fn func(ctx context.Context, tenant model.ID) error) error

func (s *Service) remind(ctx context.Context, each eachTenant) error {
	if h := s.now().Hour(); h < firstHour || h >= lastHour {
		return nil
	}
	errs := []error{each(ctx, func(ctx context.Context, tenant model.ID) error {
		return s.remindOf(ctx, dueDerived, model.Notification{Tenant: tenant})
	})}
	// A person sees more documents than their tenant, for example through a
	// group. So their own reminders are read with their own rights.
	users, err := s.users(ctx)
	errs = append(errs, err)
	for _, u := range users {
		if ctx.Err() != nil {
			break
		}
		actor, err := s.db.Actor(ctx, u)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err == nil {
			err = s.remindOf(tenancy.With(ctx, actor), dueReminders, model.Notification{User: u})
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("user %s: %w", u, err))
		}
	}
	return errors.Join(errs...)
}

func (s *Service) users(ctx context.Context) (ids []model.ID, err error) {
	err = s.db.System(ctx, db.Auth, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select id from users where disabled_at is null order by id`)
		if err != nil {
			return err
		}
		ids, err = pgx.CollectRows(rows, pgx.RowTo[model.ID])
		return err
	})
	return ids, err
}

func (s *Service) remindOf(ctx context.Context, which string, to model.Notification) error {
	return s.db.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, "select "+columns+visible+which+" and l.done_at is null and l.reminded_at is null order by l.date, l.id", string(s.today()))
		if err != nil {
			return err
		}
		list, err := pgx.CollectRows(rows, scan)
		if err != nil {
			return err
		}
		for _, d := range list {
			if _, err := tx.Exec(ctx, `update deadlines set reminded_at = now() where id = $1::uuid`, d.ID); err != nil {
				return err
			}
			n := to
			n.Kind, n.Document, n.Href, n.DedupeKey = model.NotifyDeadline, d.DocumentID, "/documents/"+string(d.DocumentID), "deadline-"+string(d.ID)
			n.Params = map[string]any{"kind": string(d.Kind), "title": d.DocumentTitle, "date": string(d.Date), "amount": d.Amount, "currency": d.Currency}
			if err := s.notifier().Notify(ctx, tx, n); err != nil {
				return err
			}
		}
		return nil
	})
}
