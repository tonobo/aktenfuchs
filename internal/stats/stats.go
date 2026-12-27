package stats

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/db"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
)

// unnamed is shown for documents without category or correspondent.
const unnamed = "–"

func (s *Service) stats(w http.ResponseWriter, r *http.Request) error {
	f, err := httpx.DocumentFilter(r)
	if err != nil {
		return err
	}
	f = model.DocumentFilter{From: f.From, To: f.To, Tenant: f.Tenant, Own: f.Own}
	var out model.Stats
	err = s.tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return collect(ctx, tx, f, &out)
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

func collect(ctx context.Context, tx pgx.Tx, f model.DocumentFilter, out *model.Stats) error {
	if err := counts(ctx, tx, f, out); err != nil {
		return err
	}
	err := breakdown(ctx, tx, f, nil, func(g group) {
		switch g.by {
		case model.GroupMonth:
			out.SpendPerMonth = append(out.SpendPerMonth, model.MonthSpend{Month: g.Name, Total: g.Total, Currency: g.Currency})
		case model.GroupCategory:
			if len(out.SpendByCategory) < maxRows {
				out.SpendByCategory = append(out.SpendByCategory, model.CategorySpend{ID: g.ID, CategoryName: g.Name, Key: g.Key, Total: g.Total, Currency: g.Currency})
			}
		case model.GroupCorrespondent:
			if len(out.SpendByCorrespondent) < maxRows {
				out.SpendByCorrespondent = append(out.SpendByCorrespondent, model.CorrespondentSpend{ID: g.ID, Name: g.Name, Total: g.Total, Currency: g.Currency})
			}
		}
	})
	if err != nil {
		return err
	}

	// The jobs of package ingest; others do not read documents.
	err = tx.QueryRow(ctx, `select count(*) filter (where state in ('queued', 'running') and document_id is not null), count(*) filter (where state = 'dead')
		from jobs where kind in ('process', 'classify', 'embed') and ($1::uuid is null or tenant_id = $1::uuid)`, f.Tenant).Scan(&out.Processing.Queued, &out.Processing.Dead)
	if err != nil {
		return err
	}
	// Members see the documents of a tenant, but its costs concern who manages it.
	// What others have asked is not in there, see the policy in 0019_stats.sql.
	rows, err := tx.Query(ctx, `select to_char(at, 'YYYY-MM'), provider, model, sum(tokens_in + tokens_out)::bigint, sum(pages)::int,
			coalesce(sum(cost_eur), 0)::numeric(20, 4)::text
		from ai_usage where tenant_id = any ((select app_admin_tenants())::uuid[]) and ($1::uuid is null or tenant_id = $1::uuid)
			and ($2::date is null or at >= $2::date) and ($3::date is null or at < $3::date + 1)
		group by 1, 2, 3 order by 1, 2, 3`, f.Tenant, day(f.From), day(f.To))
	if err != nil {
		return err
	}
	out.AI, err = pgx.CollectRows(rows, pgx.RowToStructByPos[model.AIUsageStats])
	return err
}

// counts counts the documents by month and by the way they came in.
func counts(ctx context.Context, tx pgx.Tx, f model.DocumentFilter, out *model.Stats) error {
	var args db.Args
	rows, err := tx.Query(ctx, "with "+base(model.FactsQuery{Filter: f}, false, "", &args)+`
		select coalesce(to_char(date_trunc('month', x.day), 'YYYY-MM'), ''), coalesce(x.source_kind, ''), count(*) from x
			group by grouping sets ((date_trunc('month', x.day)), (x.source_kind)) order by 1, 3 desc, 2`, args...)
	if err != nil {
		return err
	}
	var month, source string
	var n int
	_, err = pgx.ForEachRow(rows, []any{&month, &source, &n}, func() error {
		if month != "" {
			out.DocumentsPerMonth = append(out.DocumentsPerMonth, model.MonthCount{Month: month, Count: n})
		} else {
			out.BySource = append(out.BySource, model.SourceCount{Kind: model.SourceKind(source), Count: n})
		}
		return nil
	})
	return err
}

func day(d model.Date) *string {
	if d == "" {
		return nil
	}
	s := string(d)
	return &s
}
