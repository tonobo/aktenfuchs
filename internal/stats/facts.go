package stats

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/db"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
)

const (
	defaultRows  = 200
	maxRows      = 1000
	maxDocuments = 200
	maxKeyLen    = 100

	// Money without a currency is taken for this one, like in the user interface.
	defaultCurrency = "EUR"

	// amountKind says what the amount of a document "d" is.
	amountKind = `(select k.value from facts k where k.document_id = d.id and k.key = '` + model.FactAmountKind + `')`
)

// Service answers questions about facts. It implements app.Facts.
type Service struct {
	db *db.DB
}

// row is a FactsRow with what only the statistics need.
type row struct {
	model.FactsRow
	id *model.ID // of the category or correspondent; nil if several or none
}

type result struct {
	rows      []row
	documents []model.ID
	excluded  int
	truncated bool
}

// Query implements app.Facts. Wrong values are a bad request, because the
// chat model makes them up.
func (s *Service) Query(ctx context.Context, q model.FactsQuery) (model.FactsResult, error) {
	var res result
	err := s.tx(ctx, func(ctx context.Context, tx pgx.Tx) (err error) {
		res, err = query(ctx, tx, q)
		return err
	})
	if err != nil {
		return model.FactsResult{}, err
	}
	out := model.FactsResult{Documents: res.documents, ExcludedNoAI: res.excluded, Truncated: res.truncated}
	for _, r := range res.rows {
		out.Rows = append(out.Rows, r.FactsRow)
	}
	return out, nil
}

func badQuery(field, value string) error {
	return httpx.ErrBadRequest.With("%s %q is not supported.", field, value)
}

// dimension is one way to group. The expressions work on the CTE "x".
type dimension struct {
	label, by, id string // by is what makes the group, label what it is called
	join          string
	time          bool
}

// The viewer's own category counts, else the owner's. Entries of several
// owners are one group if they have the same key or name. An id stands for the
// group only if it is the only one; for documents of others it is the viewer's
// own entry of that name.
var dimensions = map[string]dimension{
	model.GroupMonth: {label: "to_char(x.day, 'YYYY-MM')", by: "to_char(x.day, 'YYYY-MM')", time: true},
	model.GroupYear:  {label: "to_char(x.day, 'YYYY')", by: "to_char(x.day, 'YYYY')", time: true},
	model.GroupCategory: {
		label: "coalesce(cat.name, '')", by: "coalesce(cat.key, 'name:' || lower(cat.name), '')", id: "cat.id",
		join: ` left join lateral (
			select o.id, o.name, o.key from (
				select c.id, c.name, c.key, 0 as rank, t.user_id is not distinct from app_user() as mine
					from document_categories dc join categories c on c.id = dc.category_id left join tenants t on t.id = dc.tenant_id
					where dc.document_id = x.id
				union all
				select coalesce((select c.id from categories c where c.id = d.category_id),
						case when not x.own then (select c.id from categories c join tenants t on t.id = c.tenant_id
							where t.user_id = app_user() and (c.key = d.category_key or lower(c.name) = lower(d.category_name))
							order by c.key = d.category_key desc nulls last limit 1) end),
					d.category_name, d.category_key, 1, true
					from documents d where d.id = x.id and d.category_name is not null) o
			order by o.rank, o.mine desc, o.id limit 1) cat on true`,
	},
	model.GroupCorrespondent: {
		label: "coalesce(cor.name, '')", by: "coalesce(lower(cor.name), '')", id: "cor.id",
		join: ` left join lateral (
			select d.correspondent_name as name, coalesce((select c.id from correspondents c where c.id = d.correspondent_id),
				case when not x.own then (select c.id from correspondents c join tenants t on t.id = c.tenant_id
					where t.user_id = app_user() and lower(c.name) = lower(d.correspondent_name) limit 1) end) as id
			from documents d where d.id = x.id) cor on true`,
	},
	model.GroupTenant: {label: "coalesce(ten.name, '')", by: "x.tenant_id::text",
		join: ` left join app_directory() ten on ten.id = x.tenant_id`},
	model.GroupTag: {label: "coalesce(tag.name, '')", by: "coalesce(lower(tag.name), '')",
		join: ` left join lateral (
			select min(t.name) as name from document_tags dt join tags t on t.id = dt.tag_id
			where dt.document_id = x.id and dt.state = 'confirmed' group by lower(t.name)) tag on true`},
}

// base builds the CTE "x": the documents of the query, each file once, with its
// fact. Without a key every document counts. With noAI it is about what
// ExcludeNoAI leaves out.
//
// Which copy of a file counts is decided among everything in the scope of the
// question, before filters on dates and names. So a file counts in one month
// and one category, whatever else is asked.
func base(q model.FactsQuery, noAI bool, prefix string, args *db.Args) string {
	f := q.Filter
	f.Own = f.Own || q.OwnOnly
	scope := db.DocumentWhere(model.DocumentFilter{Status: f.Status, Tenant: f.Tenant, Own: f.Own, Shared: f.Shared, AI: f.AI, IDs: f.IDs}, args)
	if q.ExcludeNoAI {
		if noAI {
			scope += " and " + db.WithoutAI(f, args)
		} else {
			scope += " and not " + db.WithoutAI(f, args)
		}
	}
	fact := `select null::numeric as num, null::date as date, '' as value, '' as currency, false as money, '' as kind`
	if q.Key != "" {
		keys := []string{q.Key}
		if q.Key == model.FactGross { // the net amount only where there is no other
			keys = append(keys, model.FactNet)
		}
		fact = `select f.num, f.date, f.value, f.type = 'money' as money,
				case when f.type = 'money' then coalesce(nullif(upper(btrim(f.currency)), ''), '` + defaultCurrency + `') else '' end as currency,
				case when f.type = 'money' then coalesce(` + amountKind + `, '') else '' end as kind
			from facts f where f.document_id = d.id and f.key = any (` + args.Add(keys) + `::text[])`
		switch q.Aggregate {
		case model.AggregateSum, model.AggregateAvg:
			fact += ` and f.num is not null`
		case model.AggregateMin, model.AggregateMax:
			fact += ` and (f.num is not null or f.date is not null)`
		}
		if q.Key == model.FactGross || q.Key == model.FactNet {
			wanted := q.AmountKind
			if q.Aggregate != model.AggregateList {
				wanted = cmp.Or(wanted, model.AmountCost)
			}
			if wanted != "" {
				fact += ` and coalesce(` + amountKind + `, '` + model.AmountCost + `') = ` + args.Add(wanted)
			}
		}
		fact += ` order by f.key <> ` + args.Add(q.Key) + `::text limit 1`
	}
	rest := db.DocumentWhere(model.DocumentFilter{Status: f.Status, Tags: f.Tags, Correspondent: f.Correspondent, Category: f.Category,
		From: f.From, To: f.To, AmountMin: f.AmountMin, AmountMax: f.AmountMax, MIME: f.MIME, Source: f.Source}, args)
	return prefix + `one as materialized (
			select distinct on (coalesce(d.original_sha256, d.id::text)) coalesce(d.original_sha256, d.id::text) as file,
				d.id, d.tenant_id = any ((select app_read_tenants())::uuid[]) as own, v.num, v.date, v.value, v.currency, v.money, v.kind
			from documents d cross join lateral (` + fact + `) v
			where ` + scope + `
			order by 1, 3 desc, d.added_at, d.id),
		` + prefix + `x as materialized (
			select one.*, d.tenant_id, d.title, d.source_kind, coalesce(d.doc_date, d.added_at::date) as day
			from ` + prefix + `one one join documents d on d.id = one.id where ` + rest + `)`
}

// tidy gives money two decimals, or more if there are any.
func tidy(v string) string {
	return fmt.Sprintf("case when bool_or(x.money) then round(%[1]s, greatest(2, min_scale(%[1]s))) else trim_scale(%[1]s) end::text", v)
}

func query(ctx context.Context, tx pgx.Tx, q model.FactsQuery) (res result, err error) {
	if q.Key == "" && q.Aggregate != model.AggregateCount && q.Aggregate != model.AggregateList {
		q.Key = model.FactGross
	}
	if len(q.Key) > maxKeyLen {
		return res, badQuery("key", q.Key[:maxKeyLen])
	}
	kind, known := model.FactTypes[q.Key]
	if number := kind == model.FactMoney || kind == model.FactNumber; known && !number &&
		(q.Aggregate == model.AggregateSum || q.Aggregate == model.AggregateAvg) {
		return res, badQuery("aggregate", q.Aggregate+" of "+q.Key)
	}
	if q.AmountKind != "" && !slices.Contains(model.AmountKinds, q.AmountKind) {
		return res, badQuery("amountKind", q.AmountKind)
	}
	limit := q.Limit
	if limit <= 0 {
		limit = defaultRows
	}
	limit = min(limit, maxRows)

	var args db.Args
	with := "with " + base(q, false, "", &args)
	if q.Aggregate == model.AggregateList {
		err = list(ctx, tx, with, args, limit, &res)
	} else {
		err = aggregate(ctx, tx, q, with, args, limit, &res)
	}
	if err != nil || !q.ExcludeNoAI {
		return res, err
	}
	// Left out are the files of which no other copy may be used.
	args = nil
	sql := "with " + base(q, true, "hidden_", &args) + ", " + base(q, false, "", &args)
	err = tx.QueryRow(ctx, sql+" select count(*) from hidden_x h where not exists (select 1 from one where one.file = h.file)", args...).
		Scan(&res.excluded)
	return res, err
}

func list(ctx context.Context, tx pgx.Tx, with string, args db.Args, limit int, res *result) error {
	rows, err := tx.Query(ctx, with+` select x.id, x.title, x.day::text, x.currency,
			case when x.money then round(x.num, greatest(2, min_scale(x.num)))::text else x.value end, x.kind
		from x order by x.day desc, x.id limit `+args.Add(limit+1), args...)
	if err != nil {
		return err
	}
	var r row
	var day model.Date
	_, err = pgx.ForEachRow(rows, []any{&r.DocumentID, &r.Title, &day, &r.Currency, &r.Value, &r.AmountKind}, func() error {
		if len(res.rows) == limit {
			res.truncated = true
			return nil
		}
		r := r
		r.Count, r.Date, r.Group = 1, day.Ptr(), map[string]string{}
		res.rows = append(res.rows, r)
		if len(res.documents) < maxDocuments {
			res.documents = append(res.documents, r.DocumentID)
		}
		return nil
	})
	return err
}

func aggregate(ctx context.Context, tx pgx.Tx, q model.FactsQuery, with string, args db.Args, limit int, res *result) error {
	value := ""
	switch q.Aggregate {
	case model.AggregateSum:
		value = tidy("sum(x.num)")
	case model.AggregateAvg:
		value = tidy("round(avg(x.num), 2)")
	case model.AggregateMin, model.AggregateMax:
		value = "coalesce(" + tidy(q.Aggregate+"(x.num)") + ", " + q.Aggregate + "(x.date)::text)"
	case model.AggregateCount:
		value = "count(*)::text"
	default:
		return badQuery("aggregate", q.Aggregate)
	}

	labels, joins, ids := []string{}, "", []string{"null::uuid[]"}
	var by, order, times []string
	categoryKey := "null::text"
	for i, g := range q.GroupBy {
		d, ok := dimensions[g]
		if !ok || slices.Contains(q.GroupBy[:i], g) {
			return badQuery("groupBy", g)
		}
		// The viewer's own wording first.
		labels = append(labels, "(array_agg("+d.label+" order by x.own desc, x.day desc, x.id))[1]")
		joins += d.join
		by = append(by, d.by)
		if d.time {
			times = append(times, g)
			order = append(order, d.by+" desc")
		}
		if d.id != "" {
			ids = append(ids, "array_agg(distinct "+d.id+") filter (where "+d.id+" is not null)")
		}
		if g == model.GroupCategory {
			categoryKey = "min(cat.key)"
		}
	}
	currency := "''"
	if q.Aggregate != model.AggregateCount { // amounts of different currencies stay apart
		currency = "x.currency"
		by = append(by, currency)
	}
	switch q.Aggregate {
	case model.AggregateCount:
		order = append(order, "count(*) desc")
	case model.AggregateSum, model.AggregateAvg, model.AggregateMin, model.AggregateMax:
		order = append(order, q.Aggregate+"(x.num) desc nulls last")
	}
	order = append(order, by...)
	group := ""
	if len(by) > 0 {
		group = " group by " + strings.Join(by, ", ")
	} else {
		group = " having count(*) > 0"
	}
	sql := with + " select array[" + strings.Join(labels, ", ") + "]::text[], " + ids[len(ids)-1] + ", " + categoryKey + ", " + currency + ", " + value +
		", count(*), (array_agg(x.id order by x.day desc, x.id))[1:" + args.Add(maxDocuments) + "]" +
		" from x" + joins + group + " order by " + strings.Join(order, ", ") + " limit " + args.Add(limit+1)

	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return err
	}
	seen := map[model.ID]bool{}
	for rows.Next() {
		if len(res.rows) == limit {
			res.truncated = true
			break
		}
		var r row
		var names []string
		var found, docs []model.ID
		if err := rows.Scan(&names, &found, &r.Key, &r.Currency, &r.Value, &r.Count, &docs); err != nil {
			rows.Close()
			return err
		}
		r.Group = map[string]string{}
		for i, g := range q.GroupBy {
			r.Group[g] = names[i]
		}
		if len(found) == 1 {
			r.id = &found[0]
		}
		res.rows = append(res.rows, r)
		for _, d := range docs {
			if !seen[d] && len(res.documents) < maxDocuments {
				seen[d] = true
				res.documents = append(res.documents, d)
			}
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if len(times) > 0 { // the newest were taken, they are shown from the oldest
		slices.SortStableFunc(res.rows, func(a, b row) int {
			for _, g := range times {
				if c := strings.Compare(a.Group[g], b.Group[g]); c != 0 {
					return c
				}
			}
			return 0
		})
	}
	return nil
}
