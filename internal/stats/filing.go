package stats

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/db"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
)

const (
	listRows = 200

	// What somebody corrects in what the AI has found. Tags are left out: people
	// add their own, which says nothing about what was found.
	recognizedFields = `array['title', 'docDate', 'correspondentName', 'categoryId']`
)

// filed is the CTE of the documents that the viewer has filed by hand in the
// period, by their first filing. Only the viewer's own actions are read.
func filed(f model.DocumentFilter, args *db.Args) string {
	from, to := args.Add(day(f.From)), args.Add(day(f.To))
	where := db.DocumentWhere(model.DocumentFilter{Status: model.StatusFiled, Tenant: f.Tenant, Own: true}, args)
	return `filed as materialized (
			select d.id, d.title, d.tenant_id, d.size, a.at, d.added_at,
				d.ai_policy <> 'none' and d.source_kind <> 'import' and exists (
					select 1 from ai_usage u where u.document_id = d.id and u.operation = 'extract') as recognized
			from (select document_id, min(at) as at from audit_log
					where user_id = (select app_user()) and action = 'filed' and detail->>'auto' = 'false' group by 1) a
				join documents d on d.id = a.document_id
			where (` + from + `::date is null or a.at >= ` + from + `::date) and (` + to + `::date is null or a.at < ` + to + `::date + 1) and ` + where + `),
		checked as materialized (
			select filed.*, recognized and exists (select 1 from audit_log h where h.document_id = filed.id and h.user_id is not null
				and (h.action = 'facts_changed' or h.action = 'updated' and h.detail->'fields' ?| ` + recognizedFields + `)) as corrected
			from filed)`
}

// passed is the CTE of the deadlines of the period that are over. Those of
// another person with a login are left out: when somebody ticks something off
// is shown nowhere. So are bills that were over when they were imported, see
// deadlines.upsertDerived.
func passed(f model.DocumentFilter, args *db.Args) string {
	from, to, tenant := args.Add(day(f.From)), args.Add(day(f.To)), args.Add(f.Tenant)
	return `passed as materialized (
			select l.date, d.id, d.title, d.tenant_id, d.size,
				case when l.done_at is null then 'open' when l.done_at::date <= l.date then 'met' else 'late' end as state
			from deadlines l join documents d on d.id = l.document_id join tenants t on t.id = l.tenant_id
			where l.kind <> 'warranty' and l.tenant_id = any ((select app_read_tenants())::uuid[]) and (t.user_id is null or t.user_id = (select app_user()))
				and ` + db.Shown + ` and l.done_at is distinct from l.created_at and (l.done_at is not null or l.date < current_date) and l.date <= current_date
				and (` + from + `::date is null or l.date >= ` + from + `::date) and (` + to + `::date is null or l.date <= ` + to + `::date)
				and (` + tenant + `::uuid is null or l.tenant_id = ` + tenant + `::uuid))`
}

func (s *Service) filing(w http.ResponseWriter, r *http.Request) error {
	f, err := filter(r)
	if err != nil {
		return err
	}
	var out model.FilingStats
	err = s.tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var args db.Args
		if err := tx.QueryRow(ctx, "with "+filed(f, &args)+` select count(*), count(*) filter (where recognized), count(*) filter (where corrected),
				coalesce(percentile_cont(0.5) within group (order by extract(epoch from at - added_at)), 0)::bigint from checked`, args...).
			Scan(&out.Filed, &out.Recognized, &out.Corrected, &out.WaitSeconds); err != nil {
			return err
		}
		args = nil
		if err := tx.QueryRow(ctx, "with "+passed(f, &args)+` select count(*) filter (where state = 'met'), count(*) filter (where state = 'late'),
				count(*) filter (where state = 'open') from passed`, args...).
			Scan(&out.DeadlinesMet, &out.DeadlinesLate, &out.DeadlinesOpen); err != nil {
			return err
		}
		return present(ctx, tx, f, &out)
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// present collects how things are now. It counts what the lists behind the
// numbers show.
func present(ctx context.Context, tx pgx.Tx, f model.DocumentFilter, out *model.FilingStats) error {
	var args db.Args
	where := func(m model.DocumentFilter) string {
		args = nil
		m.Tenant, m.Own = f.Tenant, m.Own || f.Own
		return db.DocumentWhere(m, &args)
	}
	// The same number as at the inbox in the menu: what the person can file now.
	inbox := where(model.DocumentFilter{Status: model.StatusInbox, Own: true})
	if err := tx.QueryRow(ctx, `select count(*), min(d.added_at) from documents d where d.status = 'inbox' and d.tenant_id = any ((select app_edit_tenants())::uuid[]) and `+inbox, args...).Scan(&out.Inbox, &out.OldestInbox); err != nil {
		return err
	}
	byMe := where(model.DocumentFilter{Shared: model.SharedByMe})
	if err := tx.QueryRow(ctx, `select count(*) from documents d where `+byMe, args...).Scan(&out.SharedByMe); err != nil {
		return err
	}
	shares := func(sql string, to *[]model.SharedCount) error {
		rows, err := tx.Query(ctx, sql, args...)
		if err != nil {
			return err
		}
		*to, err = pgx.CollectRows(rows, pgx.RowToStructByPos[model.SharedCount])
		return err
	}
	byMe = where(model.DocumentFilter{Shared: model.SharedByMe})
	if err := shares(`select g.target_tenant, coalesce(t.name, ''), count(distinct d.id) from documents d join document_grants g on g.document_id = d.id
			left join app_directory() t on t.id = g.target_tenant where `+byMe+` group by 1, 2 order by 3 desc, 2, 1`, &out.SharedTo); err != nil {
		return err
	}
	withMe := where(model.DocumentFilter{Shared: model.SharedWithMe})
	if err := shares(`select d.tenant_id, coalesce(t.name, ''), count(*) from documents d
			left join app_directory() t on t.id = d.tenant_id where `+withMe+` group by 1, 2 order by 3 desc, 2, 1`, &out.SharedWithMe); err != nil {
		return err
	}
	// Only files of documents of the tenant itself. Others in the same place,
	// such as an export, would show what another member does. A shared document
	// takes up room of its owner.
	rows, err := tx.Query(ctx, `select b.tenant_id, sum(b.size)::bigint from blobs b where b.tenant_id = any ((select app_read_tenants())::uuid[])
		and ($1::uuid is null or b.tenant_id = $1::uuid)
		and (b.tenant_id, b.sha256) in (select f.tenant_id, f.sha256 from document_files f where f.tenant_id = any ((select app_read_tenants())::uuid[]))
		group by 1 order by 2 desc, 1`, f.Tenant)
	if err != nil {
		return err
	}
	out.Storage, err = pgx.CollectRows(rows, pgx.RowToStructByPos[model.TenantStorage])
	return err
}

// documents lists what is behind a number, in the same words as the number.
func (s *Service) documents(w http.ResponseWriter, r *http.Request) error {
	f, err := filter(r)
	if err != nil {
		return err
	}
	var args db.Args
	var sql string
	switch list := r.URL.Query().Get("list"); list {
	case model.StatsFiled:
		sql = "with " + filed(f, &args) + ` select id, title, tenant_id, at::date::text, size from filed order by at desc, id`
	case model.StatsCorrected:
		sql = "with " + filed(f, &args) + ` select id, title, tenant_id, at::date::text, size from checked where corrected order by at desc, id`
	case model.StatsLate, model.StatsOpen:
		sql = "with " + passed(f, &args) + ` select id, title, tenant_id, date::text, size from passed where state = ` + args.Add(list) + `::text order by date desc, id`
	case model.StatsRead:
		sql = "with " + read(f, &args) + ` select id, title, tenant_id, coalesce(doc_date, added_at::date)::text, size from read order by coalesce(doc_date, added_at::date) desc, id`
	case model.StatsLargest:
		where := db.DocumentWhere(model.DocumentFilter{Tenant: f.Tenant, Own: true}, &args)
		sql = `select d.id, d.title, d.tenant_id, coalesce(d.doc_date, d.added_at::date)::text, d.size from documents d where ` + where + ` order by d.size desc, d.id`
	default:
		return httpx.ErrBadRequest.With("list %q is not known.", list)
	}
	page := model.Page[model.StatsDocument]{}
	err = s.tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select l.*, count(*) over () from (`+sql+`) l limit `+args.Add(listRows), args...)
		if err != nil {
			return err
		}
		page.Items, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (d model.StatsDocument, err error) {
			err = row.Scan(&d.ID, &d.Title, &d.TenantID, &d.Date, &d.Size, &page.Total)
			return d, err
		})
		return err
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, page)
}
