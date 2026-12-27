package documents_test

import (
	"fmt"
	"net/url"
	"slices"
	"testing"
	"time"

	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
)

func walk(t *testing.T, c *apptest.Client, limit int, query string, between func()) (ids []model.ID, total int) {
	t.Helper()
	next := ""
	for range 100 {
		p := apptest.Get[model.Page[model.Document]](c, fmt.Sprint("/documents?limit=", limit, "&", query, "&cursor=")+url.QueryEscape(next))
		for _, d := range p.Items {
			ids = append(ids, d.ID)
		}
		if total == 0 {
			total = p.Total
		}
		if p.NextCursor == nil {
			return ids, total
		}
		next = *p.NextCursor
		if between != nil {
			between()
			between = nil
		}
	}
	t.Fatal("the list does not end")
	return nil, 0
}

// many creates documents of which many have the same date, title, amount and
// time of arrival. The ones called "Zeugnis", an eighth, are shared with target.
func many(s *apptest.Server, owner, target model.ID, n int) {
	s.Exec(`insert into documents (tenant_id, title, status, added_at, doc_date)
		select $1, (array['Rechnung', 'rechnung', 'Übersicht', 'Zeugnis', 'Äpfel', '', '1/2 "x"', 'a\b'])[1 + n % 8], case when n % 10 = 0 then 'inbox' else 'filed' end,
			timestamptz '2026-01-01 00:00:00.123456+00' + (n / 50) * interval '1 hour', case when n % 5 > 0 then date '2020-01-01' + n % 90 end
		from generate_series(1, $2::int) n`, owner, n)
	s.Exec(`insert into facts (document_id, key, type, value, currency, source) select id, 'gross', 'money', (abs(hashtext(id::text)) % 40 - 5)::text || '.50', 'EUR', 'ai'
		from documents where tenant_id = $1 and abs(hashtext(id::text)) % 3 > 0`, owner)
	tag := s.Tag(owner, "Familie")
	s.Exec(`insert into document_tags (tenant_id, document_id, tag_id) select tenant_id, id, $2 from documents where tenant_id = $1 and title = 'Zeugnis'`, owner, tag)
	shareTag(s, owner, tag, target)
	s.Exec(`analyze documents; analyze facts; analyze document_tags; analyze document_grants`)
}

var sortKeys = map[string]string{
	"added": "added_at", "date": "coalesce(doc_date, added_at::date)", "title": `lower(title) collate "und-x-icu"`,
	"amount": "(select num from facts f where f.document_id = d.id and key = 'gross')",
}

// ordered is what a list of the owner's documents must be.
func ordered(s *apptest.Server, owner model.ID, sort, dir string) []model.ID {
	return dbtest.Get[[]model.ID](s.Env, `select array_agg(id order by `+sortKeys[sort]+` `+dir+` nulls last, id `+dir+`) from documents d where tenant_id = $1`, owner)
}

// Every document comes exactly once and in the right order, also when a page
// ends among documents with the same value.
func TestListOrders(t *testing.T) {
	t.Parallel()
	s, _ := start(t)
	anna, ben, cleo := s.User("Anna"), s.User("Ben"), s.User("Cleo")
	many(s, anna.Tenant, ben.Tenant, 400)
	s.Document(cleo.Tenant, "Geheim")
	a, b := s.As(anna), s.As(ben)
	for sort := range sortKeys {
		for _, dir := range []string{"asc", "desc"} {
			query := "sort=" + sort + "&dir=" + dir
			if got, total := walk(t, a, 37, query, nil); total != 400 || !slices.Equal(got, ordered(s, anna.Tenant, sort, dir)) {
				t.Errorf("%s: total %d, %d documents, not in the expected order", query, total, len(got))
			}
			if got, total := walk(t, b, 37, query, nil); total != 50 || len(got) != 50 {
				t.Errorf("Ben, %s: total %d, %d documents, want 50", query, total, len(got))
			}
		}
	}
	if got, _ := walk(t, s.As(cleo), 37, "", nil); len(got) != 1 {
		t.Errorf("Cleo sees %d documents", len(got))
	}
	// Documents that arrive while somebody scrolls shift nothing.
	got, _ := walk(t, a, 37, "", func() { s.Document(anna.Tenant, "Neu") })
	if n := len(got); n != 400 || len(slices.Compact(slices.Sorted(slices.Values(idStrings(got))))) != n {
		t.Errorf("%d documents while one arrived", n)
	}
}

func TestListOf7000(t *testing.T) {
	t.Parallel()
	s, _ := start(t)
	anna, ben, cleo := s.User("Anna"), s.User("Ben"), s.User("Cleo")
	many(s, anna.Tenant, ben.Tenant, 7000)
	s.Document(cleo.Tenant, "Geheim")
	a := s.As(anna)
	for _, sort := range []string{"added", "amount"} {
		if got, total := walk(t, a, 200, "sort="+sort, nil); total != 7000 || !slices.Equal(got, ordered(s, anna.Tenant, sort, "desc")) {
			t.Errorf("%s: total %d, %d documents, not in the expected order", sort, total, len(got))
		}
	}
	for _, x := range []struct {
		name  string
		as    dbtest.Person
		total int
	}{{"owner", anna, 7000}, {"recipient", ben, 875}, {"stranger", cleo, 1}} {
		c := s.As(x.as)
		for sort := range sortKeys {
			began := time.Now()
			page := apptest.Get[model.Page[model.Document]](c, "/documents?limit=50&sort="+sort)
			took := time.Since(began)
			t.Logf("%s, by %s: %s", x.name, sort, took.Round(time.Millisecond))
			if page.Total != x.total || took > 3*time.Second {
				t.Errorf("%s, by %s: %d documents in %s, want %d", x.name, sort, page.Total, took, x.total)
			}
		}
	}
}

func idStrings(ids []model.ID) (s []string) {
	for _, id := range ids {
		s = append(s, string(id))
	}
	return s
}

func TestListFilters(t *testing.T) {
	t.Parallel()
	s, _ := start(t)
	anna, ben, cleo := s.User("Anna"), s.User("Ben"), s.User("Cleo")
	child := s.Tenant("person", "Kind")
	s.Member(child, anna.ID, "admin", "active")
	power, letter, waiting, school, fromBen := s.Document(anna.Tenant, "Strom"), s.Document(anna.Tenant, "Brief"), inbox(s, anna.Tenant, "Neu"), s.Document(child, "Zeugnis"), s.Document(ben.Tenant, "Von Ben")
	s.Document(cleo.Tenant, "Geheim")
	gone := s.Document(anna.Tenant, "Weg")
	s.Exec(`update documents set status = 'trashed', trashed_at = now() where id = $1`, gone)
	s.Exec(`update documents set doc_date = '2026-03-31', category_id = $2, correspondent_name = 'Stadtwerke', mime = 'application/pdf', ai_policy = 'none' where id = $1`, power, category(s, anna.Tenant, "electricity"))
	s.Exec(`insert into facts (document_id, key, type, value, currency, source) values ($1, 'gross', 'money', '89.90', 'EUR', 'ai')`, power)
	home, year := s.Tag(anna.Tenant, "Haus"), s.Tag(anna.Tenant, "2026")
	s.Exec(`insert into document_tags (tenant_id, document_id, tag_id) values ($1, $2, $4), ($1, $2, $5), ($1, $3, $4)`, anna.Tenant, power, letter, home, year)
	suggest(s, anna.Tenant, waiting, year)
	s.ShareDocument(ben.Tenant, fromBen, anna.Tenant, "read")
	s.ShareDocument(anna.Tenant, letter, ben.Tenant, "read")
	a := s.As(anna)

	for query, want := range map[string][]model.ID{
		"":                              {power, letter, waiting, school, fromBen},
		"status=inbox":                  {waiting},
		"status=trashed":                {gone},
		"tenant=" + string(child):       {school},
		"tenant=" + string(cleo.Tenant): nil,
		"tag=" + string(home):           {power, letter},
		"tag=" + string(home) + "&tag=" + string(year): {power},
		"from=2026-03-31&to=2026-03-31":                {power},
		"amountMin=89.90&amountMax=90":                 {power},
		"amountMin=90":                                 nil,
		"mime=application/pdf":                         {power},
		"shared=with_me":                               {fromBen},
		"shared=by_me":                                 {letter},
		"ai=none":                                      {power},
		"category=" + string(category(s, anna.Tenant, "electricity")): {power},
	} {
		page := apptest.Get[model.Page[model.Document]](a, "/documents?"+query)
		var got []model.ID
		for _, d := range page.Items {
			got = append(got, d.ID)
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) || page.Total != len(want) {
			t.Errorf("%q: %v (total %d), want %v", query, got, page.Total, want)
		}
	}
	first := apptest.Get[model.Page[model.Document]](a, "/documents?limit=1")
	for _, q := range []string{"sort=size", "dir=up", "status=lost", "limit=0", "cursor=x", "sort=title&cursor=" + *first.NextCursor, "dir=asc&cursor=" + *first.NextCursor, "tag=7"} {
		if st, code := a.JSON("GET", "/documents?"+q, nil, nil); st != 400 && st != 422 {
			t.Errorf("%s: %d %s", q, st, code)
		}
	}
	expect(t, s.Anonymous(), "GET", "/documents", nil, 401, "unauthorized")
}
