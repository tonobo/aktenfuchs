package stats

import (
	"cmp"
	"context"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/db"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
)

// spending answers what the sums of GET /stats leave open: how they compare
// with the year before, and what comes again and again.
func (s *Service) spending(w http.ResponseWriter, r *http.Request) error {
	f, err := filter(r)
	if err != nil {
		return err
	}
	today := model.DateOf(time.Now())
	out := model.SpendingStats{Compared: compare(f.From, f.To, today)}
	err = s.tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if out.Compared != nil {
			if err := changes(ctx, tx, f, out.Compared, &out); err != nil {
				return err
			}
		}
		recent, err := recentBills(ctx, tx, f, today)
		out.Recurring = recurring(recent, today)
		return err
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// filter reads what all statistics can be limited to.
func filter(r *http.Request) (model.DocumentFilter, error) {
	f, err := httpx.DocumentFilter(r)
	return model.DocumentFilter{From: f.From, To: f.To, Tenant: f.Tenant, Own: f.Own}, err
}

// compare returns the part of a period that is over and the same part of the
// year before. Nothing longer than a year: the two spans would overlap.
func compare(from, to, today model.Date) *model.Comparison {
	if from == "" || to == "" {
		return nil
	}
	until := min(to, today)
	if until < from || until >= yearBefore(from, -1) {
		return nil
	}
	return &model.Comparison{From: from, To: until, BeforeFrom: yearBefore(from, 1), BeforeTo: yearBefore(until, 1)}
}

// yearBefore keeps the end of February the end of February.
func yearBefore(d model.Date, years int) model.Date {
	t := d.Time()
	end := t.AddDate(0, 0, 1).Day() == 1
	first := time.Date(t.Year()-years, t.Month(), 1, 0, 0, 0, 0, time.UTC)
	last := first.AddDate(0, 1, -1).Day()
	day := min(t.Day(), last)
	if end && t.Month() == time.February {
		day = last
	}
	return model.DateOf(first.AddDate(0, 0, day-1))
}

// group is one line of breakdown: by is a month, a category, a correspondent, or
// empty for everything in one currency.
type group struct {
	by string
	model.SpendChange
	count, countBefore int
}

// breakdown sums up the amounts by month, category and correspondent in one
// pass over the documents. With c it covers both spans, and the months are those
// of the later year. Months come from the oldest to the newest, all others from
// the largest sum to the smallest. Currencies stay apart.
func breakdown(ctx context.Context, tx pgx.Tx, f model.DocumentFilter, c *model.Comparison, each func(group)) error {
	var args db.Args
	now, spans := "true", ""
	if c != nil {
		f.From, f.To = c.BeforeFrom, c.To
	}
	with := "with " + bills(f, &args)
	if c != nil {
		now = "x.day >= " + args.Add(string(c.From)) + "::date"
		spans = " where " + now + " or x.day <= " + args.Add(string(c.BeforeTo)) + "::date"
	}
	cat, cor := dimensions[model.GroupCategory], dimensions[model.GroupCorrespondent]
	const later, earlier = "filter (where y.now)", "filter (where not y.now)"
	total := func(filter string) string {
		return "round(coalesce(sum(y.num) " + filter + ", 0), greatest(2, coalesce(min_scale(sum(y.num) " + filter + "), 0)))::text"
	}
	rows, err := tx.Query(ctx, with+`, y as (
			select x.id, x.own, x.day, x.num, x.currency, `+now+` as now,
				to_char(case when `+now+` then x.day else x.day + interval '1 year' end, 'YYYY-MM') as month,
				`+cat.by+` as cat, `+cat.label+` as cat_name, `+cat.id+` as cat_id, cat.key as cat_key,
				`+cor.by+` as cor, `+cor.label+` as cor_name, `+cor.id+` as cor_id
			from x`+cat.join+cor.join+spans+`)
		select case when grouping(y.month) = 0 then 'month' when grouping(y.cat) = 0 then 'category' when grouping(y.cor) = 0 then 'correspondent' else '' end,
			y.currency, coalesce(y.month, ''),
			coalesce((array_agg(y.cat_name order by y.own desc, y.day desc, y.id))[1], ''),
			coalesce((array_agg(y.cor_name order by y.own desc, y.day desc, y.id))[1], ''), min(y.cat_key),
			array_agg(distinct y.cat_id) filter (where y.cat_id is not null), array_agg(distinct y.cor_id) filter (where y.cor_id is not null),
			`+total(later)+`, `+total(earlier)+`, count(*) `+later+`, count(*) `+earlier+`
		from y group by grouping sets ((y.currency), (y.currency, y.month), (y.currency, y.cat), (y.currency, y.cor))
		order by y.month, coalesce(sum(y.num) `+later+`, 0) desc, sum(y.num) desc, y.cat, y.cor, y.currency`, args...)
	if err != nil {
		return err
	}
	var g group
	var month, category, correspondent string
	var key *string
	var categoryIDs, correspondentIDs []model.ID
	_, err = pgx.ForEachRow(rows, []any{&g.by, &g.Currency, &month, &category, &correspondent, &key, &categoryIDs, &correspondentIDs,
		&g.Total, &g.Before, &g.count, &g.countBefore}, func() error {
		g := g
		var ids []model.ID
		switch g.by {
		case model.GroupMonth:
			g.Name = month
		case model.GroupCategory:
			g.Name, g.Key, ids = cmp.Or(category, unnamed), key, categoryIDs
		case model.GroupCorrespondent:
			g.Name, ids = cmp.Or(correspondent, unnamed), correspondentIDs
		}
		if len(ids) == 1 { // the group has one entry, which can stand for it
			g.ID = ids[0].Ptr()
		}
		each(g)
		return nil
	})
	return err
}

func changes(ctx context.Context, tx pgx.Tx, f model.DocumentFilter, c *model.Comparison, out *model.SpendingStats) error {
	return breakdown(ctx, tx, f, c, func(g group) {
		switch g.by {
		case model.GroupMonth:
			out.Months = append(out.Months, g.SpendChange)
		case model.GroupCategory:
			out.Categories = append(out.Categories, g.SpendChange)
		case model.GroupCorrespondent:
			out.Correspondents = append(out.Correspondents, g.SpendChange)
		default:
			out.Totals = append(out.Totals, model.SpendTotal{Currency: g.Currency, Total: g.Total, Before: g.Before, Count: g.count, BeforeCount: g.countBefore})
		}
	})
}

// bills is the CTE "x" with the amounts to pay of a period.
func bills(f model.DocumentFilter, args *db.Args) string {
	return base(model.FactsQuery{Key: model.FactGross, Aggregate: model.AggregateSum, Filter: f}, false, "", args)
}

// recentBills returns the bills that recurring looks at, the oldest first.
func recentBills(ctx context.Context, tx pgx.Tx, f model.DocumentFilter, today model.Date) ([]bill, error) {
	var args db.Args
	f.From, f.To = model.DateOf(today.Time().AddDate(0, -recurringMonths, 0)), today
	with := "with " + bills(f, &args)
	cat, cor := dimensions[model.GroupCategory], dimensions[model.GroupCorrespondent]
	rows, err := tx.Query(ctx, with+` select `+cor.by+`, `+cor.label+`, `+cor.id+`, `+cat.by+`, `+cat.label+`, cat.key,
			x.day::text, round(x.num * 100)::bigint, x.currency
		from x`+cat.join+cor.join+` where x.num > 0 and `+cor.by+` <> '' order by x.day, x.id`, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[bill])
}
