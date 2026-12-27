package firefly

import (
	"context"
	"errors"
	"math/big"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/jobs"
	"aktenfuchs/internal/model"
)

const (
	kind = "firefly" // of the integration and of the link

	scanDays = 120 // how old an invoice may be to be looked at again

	// openInvoices are the filed documents of the tenant with an amount and
	// without a transaction.
	openInvoices = `select d.id, amount.num::text, coalesce(nullif(upper(amount.currency), ''), 'EUR'), coalesce(d.doc_date, d.added_at::date)::text,
			coalesce((select f.date::text from facts f where f.document_id = d.id and f.key = 'due_date'), ''), coalesce(d.correspondent_name, ''),
			coalesce((select f.value from facts f where f.document_id = d.id and f.key = 'iban'), ''),
			coalesce((select f.value from facts f where f.document_id = d.id and f.key = 'invoice_number'), '')
		from documents d cross join lateral (select f.num, f.currency from facts f where f.document_id = d.id and f.key in ('gross', 'net') and f.num <> 0
			order by f.key limit 1) amount
		where d.tenant_id = $1::uuid and d.status = 'filed' and not exists (select 1 from links l where l.document_id = d.id and l.kind = 'firefly')`
)

func sealContext(tenant model.ID) string { return "firefly:" + string(tenant) }

type eachTenant func(ctx context.Context, fn func(ctx context.Context, tenant model.ID) error) error

func (s *service) matchOne(ctx context.Context, j jobs.Job) error {
	var wait float64
	err := s.db.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select coalesce((select extract(epoch from busy_until - now()) from integrations where tenant_id = $1::uuid and kind = $2), 0)::float8`,
			j.Tenant, kind).Scan(&wait)
	})
	if err != nil {
		return err
	}
	if wait > 0 {
		return jobs.RetryAfter(errors.New("Firefly III is slow, waiting"), time.Duration(wait*float64(time.Second))) //nolint:staticcheck // a name
	}
	start := time.Now()
	err = s.match(ctx, j.Tenant, ` and d.id = $2::uuid`, j.Document)
	// The tenants take turns, so a slow Firefly III gets a fifth of the time.
	if took := time.Since(start); took > s.budget.time/30 {
		err = errors.Join(err, s.db.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `update integrations set busy_until = now() + make_interval(secs => $3) where tenant_id = $1::uuid and kind = $2`,
				j.Tenant, kind, 4*took.Seconds())
			return err
		}))
	}
	return err
}

// scanner looks at the recent open invoices of all tenants. What was imported
// is left alone.
func (s *service) scanner(each eachTenant) func(context.Context) error {
	return func(ctx context.Context) error {
		since := model.DateOf(s.now().AddDate(0, 0, -scanDays))
		return each(ctx, func(ctx context.Context, tenant model.ID) error {
			// A Firefly III that is down shows in its settings and is no error here.
			if err := s.match(ctx, tenant, ` and d.source_kind <> 'import' and coalesce(d.doc_date, d.added_at::date) >= $2::date`, string(since)); err != nil {
				s.log.WarnContext(ctx, "Firefly III not matched", "tenant", tenant, "err", err)
			}
			return nil
		})
	}
}

// match finds the transactions of the invoices that fit the condition, whose
// parameter is $2.
func (s *service) match(ctx context.Context, tenant model.ID, condition string, arg any) error {
	var c connection
	var sealed []byte
	var open []invoice
	taken := map[string]bool{}      // linked to a document
	refused := map[[2]string]bool{} // document and transaction that do not belong together
	// A right that ended switches it off at once. This is for settings that were
	// made at the same moment.
	if err := s.db.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `select app_check_hooks($1::uuid)`, tenant)
		return err
	}); err != nil {
		return err
	}
	err := s.db.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `select config->>'baseUrl', secret from integrations where tenant_id = $1::uuid and kind = $2
			and config->>'enabled' = 'true' and secret is not null and not app_access_rests(created_by)`, tenant, kind).Scan(&c.baseURL, &sealed)
		if err != nil {
			return err
		}
		if open, err = invoices(ctx, tx, condition, tenant, arg); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `select l.target_id from links l join documents d on d.id = l.document_id
			where d.tenant_id = $1::uuid and l.kind = $2 and l.target_id is not null`, tenant, kind)
		if err != nil {
			return err
		}
		var id string
		if _, err = pgx.ForEachRow(rows, []any{&id}, func() error { taken[id] = true; return nil }); err != nil {
			return err
		}
		rows, err = tx.Query(ctx, `select document_id, transaction_id from firefly_suggestions where tenant_id = $1::uuid and state = 'dismissed'`, tenant)
		if err != nil {
			return err
		}
		var document model.ID
		_, err = pgx.ForEachRow(rows, []any{&document, &id}, func() error { refused[[2]string{string(document), id}] = true; return nil })
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && len(open) == 0) {
		return nil // switched off, resting until its owner signs in again, or nothing to do
	}
	if err != nil {
		return err
	}
	token, err := s.config.Open(sealContext(tenant), sealed)
	if err != nil {
		return jobs.Permanent(err)
	}
	c.token = string(token)

	run, cancel := context.WithTimeout(ctx, s.budget.time)
	defer cancel()
	booked, err := s.fetch(run, c, open)
	if nerr := s.note(ctx, tenant, err); err != nil || nerr != nil {
		return errors.Join(err, nerr)
	}
	for _, i := range open {
		if err := run.Err(); err != nil {
			return err
		}
		found, certain := i.find(booked[i.kind()], func(id string) bool { return taken[id] || refused[[2]string{string(i.id), id}] })
		if err := s.store(ctx, tenant, c.baseURL, i, found, certain); err != nil {
			return err
		}
		if certain {
			taken[found[0].id] = true
		}
	}
	return nil
}

func invoices(ctx context.Context, tx pgx.Tx, condition string, args ...any) (list []invoice, err error) {
	rows, err := tx.Query(ctx, openInvoices+condition+" order by 4, d.id", args...)
	if err != nil {
		return nil, err
	}
	var i invoice
	var amount string
	var date, due model.Date
	_, err = pgx.ForEachRow(rows, []any{&i.id, &amount, &i.currency, &date, &due, &i.correspondent, &i.iban, &i.number}, func() error {
		i := i
		var ok bool
		if i.amount, ok = new(big.Rat).SetString(amount); ok {
			i.date, i.due, i.iban = date.Time(), due.Time(), compact(i.iban)
			list = append(list, i)
		}
		return nil
	})
	return list, err
}

// fetch reads each kind once, for the time that all invoices span.
func (s *service) fetch(ctx context.Context, c connection, open []invoice) (map[string][]transaction, error) {
	type span struct{ from, to time.Time }
	spans := map[string]span{}
	for _, i := range open {
		from, to := i.window()
		w, ok := spans[i.kind()]
		if !ok || from.Before(w.from) {
			w.from = from
		}
		if to.After(w.to) {
			w.to = to
		}
		spans[i.kind()] = w
	}
	tomorrow := s.now().AddDate(0, 0, 1)
	out := map[string][]transaction{}
	left := s.budget
	for k, w := range spans {
		if w.to.After(tomorrow) {
			w.to = tomorrow
		}
		if w.to.Before(w.from) {
			continue // dated in the future
		}
		list, err := s.transactions(ctx, c, &left, k, model.DateOf(w.from), model.DateOf(w.to))
		if err != nil {
			return nil, err
		}
		out[k] = list
	}
	return out, nil
}

func (s *service) note(ctx context.Context, tenant model.ID, problem error) error {
	text := ""
	if problem != nil {
		text = problem.Error()
	}
	return s.db.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update integrations set last_error = nullif($3, ''), last_ok_at = case when $3 = '' then now() else last_ok_at end
			where tenant_id = $1::uuid and kind = $2`, tenant, kind, text)
		return err
	})
}

func (s *service) store(ctx context.Context, tenant model.ID, baseURL string, i invoice, found []match, certain bool) error {
	if len(found) == 0 {
		return nil
	}
	return s.db.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if there, err := lock(ctx, tx, tenant, i.id); err != nil || !there {
			return err
		}
		// Somebody may have decided while Firefly III was asked.
		var decided bool
		if err := tx.QueryRow(ctx, `select exists (select 1 from links where document_id = $1::uuid and kind = $2)
				or exists (select 1 from firefly_suggestions where document_id = $1::uuid and tenant_id = $3::uuid and transaction_id = $4 and state = 'dismissed')`,
			i.id, kind, tenant, found[0].id).Scan(&decided); err != nil || decided {
			return err
		}
		if certain {
			return s.link(ctx, tx, i.id, baseURL, found[0].id, found[0].totalAmount, found[0].totalMoney, model.DateOf(found[0].date))
		}
		for _, m := range found {
			_, err := tx.Exec(ctx, `insert into firefly_suggestions as f (tenant_id, document_id, transaction_id, title, counterparty, amount, currency, date, confidence)
				values ($1::uuid, $2::uuid, $3, $4, $5, $6::numeric, $7, $8::date, $9::real)
				on conflict (tenant_id, document_id, transaction_id) do update set title = excluded.title, counterparty = excluded.counterparty,
					amount = excluded.amount, currency = excluded.currency, date = excluded.date, confidence = excluded.confidence
				where f.state = 'open'`,
				tenant, i.id, m.id, m.title, m.counterparty, m.totalAmount, m.totalMoney, string(model.DateOf(m.date)), min(m.score, 1))
			if err != nil {
				return err
			}
		}
		return nil
	})
}

// lock reserves the document, so that one decision about it is made at a time.
// It is not there if it was moved to somebody else or deleted.
func lock(ctx context.Context, tx pgx.Tx, tenant, document model.ID) (there bool, err error) {
	tag, err := tx.Exec(ctx, `select 1 from documents where id = $1::uuid and tenant_id = $2::uuid for update`, document, tenant)
	return tag.RowsAffected() == 1, err
}

// link connects the document, which the caller has locked, with the
// transaction. The title says no more than the document does, not what the
// account says.
func (s *service) link(ctx context.Context, tx pgx.Tx, document model.ID, baseURL, transaction, amount, currency string, date model.Date) error {
	err := s.documents().AddLink(ctx, tx, document, model.Link{Kind: model.LinkFirefly, TargetID: transaction,
		Title: strings.Join([]string{"Firefly III", string(date), amount + " " + currency}, " · "), URL: transactionURL(baseURL, transaction)})
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `delete from firefly_suggestions where document_id = $1::uuid and state = 'open'`, document)
	return err
}
