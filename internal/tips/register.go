// Package tips offers rule-based tips.
package tips

import (
	"context"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/db"
	"aktenfuchs/internal/duplicates"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/shares/sharing"
	"aktenfuchs/internal/stacks"
)

type service struct {
	db  *db.DB
	now func() time.Time // local time
}

// Register adds the module to the application.
func Register(a *app.App) error {
	(&service{db: a.DB, now: time.Now}).register(a)
	return nil
}

func (s *service) register(a *app.App) {
	a.Handle("GET /tips", s.list)
	a.Handle("POST /tips/{key}/dismiss", s.dismiss)
}

// rule finds one tip. The query gets today as $1 and returns no row if there is
// nothing to say. Documents and channels count only where the user can do
// something about them.
type rule struct {
	key  string
	href string
	sql  string
	scan func(row pgx.Row, t *model.Tip) error
	// monthly tips come once a month: dismissing them ends with the month.
	monthly bool
	// news come again with the next event: the query looks for what has happened
	// since they were dismissed.
	news bool
}

// stored is the key in dismissed_tips.
func (r rule) stored(today string) string {
	if r.monthly {
		return r.key + ":" + today[:len("2006-01")]
	}
	return r.key
}

// rules, the most useful first: only one tip is shown at a time.
var rules = []rule{
	{
		key: model.TipAccountWaiting, href: "/settings/admin", scan: count, // somebody cannot go on without the user
		sql: `select app_accounts_waiting() where $1::date is not null`,
	},
	{
		// The archive of a child was there before its login. Whoever gets one hears who else reads there.
		key: model.TipArchiveManaged, href: "/settings/people",
		sql: `select string_agg(n.name, ', ' order by lower(n.name)) from memberships m join tenants t on t.id = m.tenant_id join app_directory_users() n on n.id = m.user_id
			where $1::date is not null and t.kind = 'person' and t.user_id = app_user() and m.state = 'active' and m.user_id <> app_user() having count(*) > 0`,
		scan: func(row pgx.Row, t *model.Tip) error {
			var names string
			err := row.Scan(&names)
			t.Params = map[string]any{"names": names}
			return err
		},
	},
	{
		key: model.TipDeadlinesWeek, href: "/deadlines", scan: count,
		// The same file, one's own and shared, is one bill.
		sql: `select count(distinct coalesce(d.original_sha256, d.id::text)) from deadlines l join documents d on d.id = l.document_id
			where $1::date is not null and l.kind = 'due' and l.done_at is null and l.date between $1::date and $1::date + 6 and ` + db.Shown + ``,
	},
	{
		key: model.TipAIMoved, href: "/settings/ai", news: true, // the documents of others go somewhere else
		sql: `select who, names from app_ai_moved() where $1::date is not null and who is not null`,
		scan: func(row pgx.Row, t *model.Tip) error {
			var who, names string
			err := row.Scan(&who, &names)
			t.Params = map[string]any{"name": who, "archives": names}
			return err
		},
	},
	{
		key: model.TipAICapReached, href: "/settings/ai", scan: percent, monthly: true,
		sql: `select 100 from app_ai_mine() where $1::date is not null and allowed and cap > 0 and chat + document + search >= cap`,
	},
	{
		key: model.TipAITotalReached, href: "/settings/admin", scan: percent, monthly: true,
		sql: `select 100 from app_ai_limits() where $1::date is not null and total_cap > 0
			and (select sum(chat + document + search) from app_ai_costs()) >= total_cap`,
	},
	{
		key: model.TipAIOwnProblem, href: "/settings/ai", scan: count, // short outages are no news
		sql: `select greatest(1, waiting) from app_ai_own_mine() where $1::date is not null and problem is not null and (problem <> 'unreachable' or problem_at < now() - interval '30 minutes')`,
	},
	{
		key: model.TipChannelLogin,
		sql: `select id, name from channels where $1::date is not null and enabled and last_problem in ('login_expired', 'login_refused', 'mailbox_refused')
			and tenant_id = any (app_admin_tenants()) order by last_ok_at nulls first, id limit 1`,
		scan: func(row pgx.Row, t *model.Tip) error {
			var id model.ID
			var name string
			err := row.Scan(&id, &name)
			t.Href, t.Params = "/settings/channels/"+string(id), map[string]any{"name": name}
			return err
		},
	},
	{
		key: model.TipChannelError, href: "/settings/channels",
		sql: `select name from channels where $1::date is not null and enabled and last_error is not null
			and coalesce(last_problem, '') not in ('login_expired', 'login_refused', 'mailbox_refused') and tenant_id = any (app_admin_tenants()) order by last_ok_at nulls first, id limit 1`,
		scan: func(row pgx.Row, t *model.Tip) error {
			var name string
			err := row.Scan(&name)
			t.Params = map[string]any{"name": name}
			return err
		},
	},
	{
		key: model.TipAICapNear, href: "/settings/ai", scan: percent, monthly: true,
		sql: `select floor(100 * (chat + document + search) / cap)::integer from app_ai_mine()
			where $1::date is not null and allowed and cap > 0 and chat + document + search >= 0.8 * cap and chat + document + search < cap`,
	},
	{
		key: model.TipAITotalNear, href: "/settings/admin", scan: percent, monthly: true,
		sql: `select floor(100 * s.eur / total_cap)::integer from app_ai_limits(), (select sum(chat + document + search) as eur from app_ai_costs()) s
			where $1::date is not null and total_cap > 0 and s.eur >= 0.8 * total_cap and s.eur < total_cap`,
	},
	{
		key: model.TipHandoverWaiting, href: "/settings/people", scan: count,
		sql: `select count(*) from handovers where $1::date is not null and state = 'open' and to_tenant = any (app_edit_tenants())`,
	},
	{
		key: model.TipMissingAttachment, href: "/inbox", scan: count,
		sql: `select count(*) from documents where $1::date is not null and missing_attachment and status = 'inbox' and tenant_id = any (app_edit_tenants())`,
	},
	{
		key: model.TipStacksFound, href: "/tidy", scan: count,
		sql: `select count(*) from ` + stacks.OpenStacks + ` and p.verdict is distinct from 'no' and $1::date is not null`,
	},
	{
		key: model.TipDuplicatesFound, href: "/tidy", scan: count,
		sql: `select count(*) from ` + duplicates.Open + ` and $1::date is not null`,
	},
	{
		key: model.TipInboxWaiting, href: "/inbox", scan: count,
		// What has just arrived is no news to anybody.
		sql: `select case when min(added_at) < $1::date then count(*) else 0 end from documents
			where status = 'inbox' and tenant_id = any (app_edit_tenants())`,
	},
	{
		key: model.TipShareSuggested,
		sql: `select d.id, d.title, t.name from document_suggestions s join documents d on d.id = s.document_id join app_directory() t on t.id = s.target_tenant
			where $1::date is not null and s.kind = 'share' and s.state = 'open' and ` + sharing.StillSuggested + ` and d.status in ('inbox', 'filed') and d.title <> ''
				and d.tenant_id = any (app_edit_tenants())
				and not exists (select 1 from document_grants g where g.document_id = d.id and g.target_tenant = s.target_tenant)
			order by s.created_at desc, s.id limit 1`,
		scan: func(row pgx.Row, t *model.Tip) error {
			var id model.ID
			var title, name string
			err := row.Scan(&id, &title, &name)
			t.Href, t.Params = "/documents/"+string(id), map[string]any{"title": title, "name": name}
			return err
		},
	},
}

func percent(row pgx.Row, t *model.Tip) error {
	var n int
	err := row.Scan(&n)
	t.Params = map[string]any{"percent": n}
	return err
}

func count(row pgx.Row, t *model.Tip) error {
	var n int
	if err := row.Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return pgx.ErrNoRows
	}
	t.Params = map[string]any{"count": n}
	return nil
}

func (s *service) list(w http.ResponseWriter, r *http.Request) error {
	var out struct {
		Items []model.Tip `json:"items"`
	}
	today := string(model.DateOf(s.now()))
	err := s.db.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select key from dismissed_tips where user_id = app_user()`)
		if err != nil {
			return err
		}
		keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		dismissed := map[string]bool{}
		for _, k := range keys {
			dismissed[k] = true
		}
		for _, rule := range rules {
			if !rule.news && dismissed[rule.stored(today)] {
				continue
			}
			t := model.Tip{Key: rule.key, Href: rule.href, Once: rule.monthly || rule.news}
			switch err := rule.scan(tx.QueryRow(ctx, rule.sql, today), &t); err {
			case nil:
				out.Items = append(out.Items, t)
			case pgx.ErrNoRows:
			default:
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// dismiss switches a kind of tip off for good: "don't show again". A monthly
// one comes back next month.
func (s *service) dismiss(w http.ResponseWriter, r *http.Request) error {
	key := r.PathValue("key")
	i := slices.IndexFunc(rules, func(r rule) bool { return r.key == key })
	if i < 0 {
		return httpx.ErrNotFound
	}
	key = rules[i].stored(string(model.DateOf(s.now())))
	err := s.db.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into dismissed_tips (user_id, key) values (app_user(), $1) on conflict (user_id, key) do update set dismissed_at = now()`, key)
		return err
	})
	if err != nil {
		return err
	}
	return httpx.NoContent(w)
}
