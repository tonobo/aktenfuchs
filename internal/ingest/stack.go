package ingest

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/events"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
)

// stack puts the parts behind the document that was made of them, in this order.
// They keep all that they have. The caller holds their locks.
func (s *service) stack(ctx context.Context, tx pgx.Tx, whole stored, parts []model.ID) error {
	var ready int
	if err := tx.QueryRow(ctx, `select count(*) from documents where id = any ($1::uuid[]) and status in ('inbox', 'filed') and id <> $2`, parts, whole.id).Scan(&ready); err != nil {
		return err
	}
	if ready != len(parts) {
		return httpx.ErrConflict.With("Not all of the documents are ready to be joined.")
	}
	if !whole.fresh {
		return httpx.ErrConflict.With("There is such a document already.")
	}
	for _, step := range []struct {
		sql  string
		args []any
	}{
		{`update documents d set part_from = d.status, status = 'part', part_of = $1, part_no = p.n, updated_at = now()
			from unnest($2::uuid[]) with ordinality p(id, n) where d.id = p.id`, []any{whole.id, parts}},
		// The stack is read and asked about instead of them.
		{`update document_ingest set waits_since = null, waits_for = null where document_id = any ($1::uuid[])`, []any{parts}},
		{`update handovers set state = 'withdrawn', decided_at = now() where document_id = any ($1::uuid[]) and state = 'open'`, []any{parts}},
		// Whom each part was shared with sees the stack, and may change it if they may
		// change all of it. Shared tags follow below. Who sees less keeps seeing just that.
		{`insert into shares (owner_tenant, document_id, target_tenant, permission, created_by)
			select s.owner_tenant, $1::uuid, s.target_tenant, case when bool_and(s.permission = 'edit') then 'edit' else 'read' end, app_user()
			from shares s join documents d on d.id = s.document_id and d.tenant_id = s.owner_tenant
			where s.document_id = any ($2::uuid[]) and s.revoked_at is null
			group by 1, 3 having count(*) = cardinality($2::uuid[])
			on conflict do nothing`, []any{whole.id, parts}},
	} {
		if _, err := tx.Exec(ctx, step.sql, step.args...); err != nil {
			return err
		}
	}
	var tenant model.ID
	if err := tx.QueryRow(ctx, `select tenant_id from documents where id = $1`, whole.id).Scan(&tenant); err != nil {
		return err
	}
	for _, id := range parts {
		if err := events.Audit(ctx, tx, tenant, id, model.HistoryJoined, map[string]any{"documentId": whole.id}); err != nil {
			return err
		}
		if err := events.PublishDocument(ctx, tx, id); err != nil {
			return err
		}
	}
	detail := map[string]any{"documents": len(parts)}
	others, err := s.takeOver(ctx, tx, whole.id, parts)
	if err != nil {
		return err
	}
	if len(others) > 0 {
		detail["others"] = others
	}
	if err := events.Audit(ctx, tx, tenant, whole.id, model.HistoryMadeOf, detail); err != nil {
		return err
	}
	return events.PublishDocument(ctx, tx, whole.id)
}

// other is something that a person has set on a part and that the stack does not
// have, because an earlier part has something else there.
type other struct {
	Field string `json:"field"` // title, date, correspondent, category, or the key of a fact
	Value string `json:"value"`
}

// takeOver gives the stack what people have set on its parts, or an import or an
// e-invoice knew.
// The rest is found anew in the whole text. If two parts differ, the first wins.
func (s *service) takeOver(ctx context.Context, tx pgx.Tx, whole model.ID, parts []model.ID) (others []other, err error) {
	set, category := map[string]string{}, ""
	note := func(field, value, shown string) bool {
		if value == "" {
			return false
		}
		if have, ok := set[field]; ok {
			if have != value {
				others = append(others, other{field, shown})
			}
			return false
		}
		set[field] = value
		return true
	}
	facts := map[string]model.Fact{}
	for _, id := range parts {
		d, err := load(ctx, tx, id, false)
		if err != nil {
			return nil, err
		}
		byPerson := func(field, value string) string {
			if w, ok := d.auto.Fields[field]; ok && w.Value == value {
				return ""
			}
			return value
		}
		note(fieldTitle, byPerson(fieldTitle, d.title), d.title)
		note(fieldDate, byPerson(fieldDate, string(d.date)), string(d.date))
		note(fieldCorrespondent, byPerson(fieldCorrespondent, d.sender), d.sender)
		if c := byPerson(fieldCategory, string(d.category)); c != "" {
			var name string
			if err := tx.QueryRow(ctx, `select coalesce(name, key) from categories where id = $1`, c).Scan(&name); err != nil {
				return nil, err
			}
			if note(fieldCategory, c, name) {
				category = c
			}
		}
		rows, err := tx.Query(ctx, `select key, type, value, coalesce(currency, ''), source, confidence from facts where document_id = $1 and source in ('user', 'import', 'einvoice') order by key`, id)
		if err != nil {
			return nil, err
		}
		list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (f model.Fact, err error) {
			return f, row.Scan(&f.Key, &f.Type, &f.Value, &f.Currency, &f.Source, &f.Confidence)
		})
		if err != nil {
			return nil, err
		}
		for _, f := range list {
			shown := strings.TrimSpace(f.Value + " " + f.Currency)
			if note("fact "+f.Key, shown, shown) {
				facts[f.Key] = f
			}
		}
	}
	for i := range others {
		others[i].Field = strings.TrimPrefix(others[i].Field, "fact ")
	}
	if _, err := tx.Exec(ctx, `update documents set title = coalesce(nullif($2, ''), title), doc_date = coalesce(nullif($3, '')::date, doc_date),
			correspondent_name = coalesce(nullif($4, ''), correspondent_name), category_id = coalesce(nullif($5, '')::uuid, category_id) where id = $1`,
		whole, set[fieldTitle], set[fieldDate], set[fieldCorrespondent], category); err != nil {
		return nil, err
	}
	for _, key := range slices.Sorted(maps.Keys(facts)) {
		if err := writeFact(ctx, tx, whole, facts[key]); err != nil {
			return nil, err
		}
	}
	if _, err := tx.Exec(ctx, `select app_stack_takes($1)`, whole); err != nil {
		return nil, err
	}
	if len(facts) > 0 {
		return others, s.deadlines(ctx, tx, whole)
	}
	return others, nil
}
