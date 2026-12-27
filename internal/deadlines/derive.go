package deadlines

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/events"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/jobs"
	"aktenfuchs/internal/model"
)

const maxNote = 1000 // characters

// upsertDerived brings the derived deadlines of $1 in line with its facts; $2 is
// today.
//
//   - What is done stays done, and is kept even if its fact goes.
//   - Money one gets back is not due.
//   - The end of a contract says when to cancel only together with the notice
//     period.
//   - An import brings years of old bills, and so do an old mailbox and a stack
//     of paper. What was over when the document came is stored as done, with
//     done_at = created_at: for an import what is over today, else what was over
//     for a month, since a bill may well come late. Only such a row opens again
//     when somebody corrects its date to one that is not over.
const upsertDerived = `with f as (
		select max(date) filter (where key = 'due_date') as due, max(date) filter (where key = 'cancel_by') as cancel_by,
			max(date) filter (where key = 'contract_end') as contract_end, max(date) filter (where key = 'warranty_until') as warranty,
			max(num) filter (where key = 'notice_period_days' and num between 0 and 3650) as notice,
			max(num) filter (where key = 'gross') as gross, max(currency) filter (where key = 'gross') as gross_currency,
			max(num) filter (where key = 'net') as net, max(currency) filter (where key = 'net') as net_currency
		from facts where document_id = $1),
	wanted as (
		select 'due' as kind, due as date, coalesce(gross, net) as amount, case when gross is null then net_currency else gross_currency end as currency
			from f where coalesce(gross, net, 0) >= 0
		union all select 'cancel_by', coalesce(cancel_by, contract_end - notice::int), null, null from f
		union all select 'warranty', warranty, null, null from f),
	gone as (
		delete from deadlines d where d.document_id = $1 and d.derived and d.done_at is null
			and not exists (select 1 from wanted w where w.kind = d.kind and w.date is not null)
		returning 1),
	kept as (
		insert into deadlines as d (tenant_id, document_id, kind, derived, date, amount, currency, done_at)
		select o.tenant_id, o.id, w.kind, true, w.date, w.amount, w.currency,
			case when w.date < case when o.source_kind = 'import' then $2::date else least(o.added_at::date, $2::date) - 30 end then now() end
		from wanted w join documents o on o.id = $1 where w.date is not null
		on conflict (document_id, kind) where derived do update set date = excluded.date, amount = excluded.amount, currency = excluded.currency,
			reminded_at = case when d.date = excluded.date then d.reminded_at end,
			done_at = case when d.done_at = d.created_at and excluded.done_at is null then null else d.done_at end
		where (d.date, d.amount, d.currency) is distinct from (excluded.date, excluded.amount, excluded.currency)
		returning 1)
	select (select count(*) from gone) + (select count(*) from kept)`

// Derive implements app.Deadlines. Somebody the document is only shared with
// may change facts, but the deadlines belong to the owner: then a job does it.
func (s *Service) Derive(ctx context.Context, tx pgx.Tx, document model.ID) error {
	var tenant model.ID
	var owner bool
	err := tx.QueryRow(ctx, `select tenant_id, tenant_id = any (app_edit_tenants()) from documents where id = $1::uuid`, document).Scan(&tenant, &owner)
	if errors.Is(err, pgx.ErrNoRows) {
		return httpx.ErrNotFound
	}
	if err != nil {
		return err
	}
	if !owner {
		return jobs.Enqueue(ctx, tx, jobs.Spec{Kind: jobDerive, Tenant: tenant, Document: document, DedupeKey: string(document)})
	}
	var changed int
	if err := tx.QueryRow(ctx, upsertDerived, document, string(s.today())).Scan(&changed); err != nil || changed == 0 {
		return err
	}
	return events.Publish(ctx, tx, events.Event{Type: events.TypeDeadline, Tenant: tenant, Document: document})
}

func (s *Service) runDerive(ctx context.Context, j jobs.Job) error {
	err := s.db.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error { return s.Derive(ctx, tx, j.Document) })
	if errors.Is(err, httpx.ErrNotFound) {
		return nil // deleted meanwhile
	}
	return err
}

// CreateReminder implements app.Deadlines. The reminder belongs to the person,
// whoever owns the document.
func (s *Service) CreateReminder(ctx context.Context, tx pgx.Tx, document model.ID, date model.Date, note string) (d model.Deadline, err error) {
	if note, err = cleanNote(note); err != nil {
		return d, err
	}
	if date, err = model.ParseDate(string(date)); err != nil {
		return d, httpx.Invalid("date", "invalid")
	}
	var part bool // of a stack that they see: there the reminder would be shown nowhere
	if err := tx.QueryRow(ctx, `select exists (select 1 from documents d join documents w on w.id = d.part_of where d.id = $1)`, document).Scan(&part); err != nil {
		return d, err
	}
	if part {
		return d, httpx.ErrPartOfStack
	}
	id := model.NewID()
	tag, err := tx.Exec(ctx, `insert into deadlines (id, tenant_id, document_id, kind, date, note, created_by)
		select $1::uuid, t.id, d.id, 'reminder', $3::date, nullif($4, ''), app_user()
		from documents d, tenants t where d.id = $2::uuid and d.status <> 'trashed' and t.user_id = app_user()`, id, document, string(date), note)
	if err != nil {
		return d, err
	}
	if tag.RowsAffected() == 0 {
		return d, httpx.ErrNotFound
	}
	if d, err = one(ctx, tx, id); err != nil {
		return d, err
	}
	return d, publish(ctx, tx, d)
}

func cleanNote(note string) (string, error) {
	note = strings.TrimSpace(note)
	if utf8.RuneCountInString(note) > maxNote {
		return "", httpx.Invalid("note", "too_long")
	}
	return note, nil
}

func (s *Service) today() model.Date { return model.DateOf(s.now()) }

// publish tells everybody who sees the deadline: all who see the document, or
// for a reminder only its tenant.
func publish(ctx context.Context, tx pgx.Tx, d model.Deadline) error {
	e := events.Event{Type: events.TypeDeadline, Tenant: d.TenantID}
	if d.Kind != model.DeadlineReminder {
		e.Document = d.DocumentID
		if err := tx.QueryRow(ctx, `select tenant_id from documents where id = $1::uuid`, d.DocumentID).Scan(&e.Tenant); err != nil {
			return err
		}
	}
	return events.Publish(ctx, tx, e)
}
