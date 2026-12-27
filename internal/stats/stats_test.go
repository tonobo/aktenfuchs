package stats_test

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
	"testing"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/stats"
)

type env struct {
	*apptest.Server
	t *testing.T
}

func setup(t *testing.T) env {
	return env{apptest.New(t, apptest.Options{Modules: []func(*app.App) error{stats.Register}}), t}
}

type bill struct {
	title, date, correspondent, category, file string
	gross, net, currency                       string
}

func (e env) bill(tenant model.ID, b bill) model.ID {
	e.t.Helper()
	id := e.Document(tenant, b.title)
	e.Exec(`update documents set doc_date = nullif($2, '')::date, correspondent_name = nullif($3, ''),
		category_id = (select id from categories where tenant_id = $4 and (key = $5 or name = $5)),
		original_sha256 = nullif($6, '') where id = $1`, id, b.date, b.correspondent, tenant, b.category, sha(b.file))
	for key, v := range map[string]string{"gross": b.gross, "net": b.net} {
		if v != "" {
			e.Exec(`insert into facts (document_id, key, type, value, currency, source) values ($1, $2, 'money', $3, nullif($4, ''), 'ai')`, id, key, v, b.currency)
		}
	}
	return id
}

func sha(s string) string {
	if s == "" {
		return ""
	}
	return strings.Repeat(fmt.Sprintf("%02x", s[0]), 32)
}

func (e env) facts(p dbtest.Person, q model.FactsQuery) model.FactsResult {
	e.t.Helper()
	res, err := e.App.Services.Facts().Query(e.Context(p), q)
	if err != nil {
		e.t.Fatal(err)
	}
	return res
}

// show writes rows as "group=value currency", joined by "; ".
func show(res model.FactsResult) string {
	var out []string
	for _, r := range res.Rows {
		var g []string
		for _, v := range r.Group {
			g = append(g, v)
		}
		slices.Sort(g)
		out = append(out, strings.TrimSpace(fmt.Sprintf("%s=%s %s", strings.Join(g, ","), r.Value, r.Currency)))
	}
	return strings.Join(out, "; ")
}

func (e env) want(name, got, want string) {
	e.t.Helper()
	if got != want {
		e.t.Errorf("%s:\n got %s\nwant %s", name, got, want)
	}
}

func TestSums(t *testing.T) {
	t.Parallel()
	e := setup(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	e.bill(anna.Tenant, bill{title: "a", date: "2025-01-10", gross: "0.10", net: "0.08", currency: "EUR"})
	e.bill(anna.Tenant, bill{title: "b", date: "2025-01-11", gross: "0.2", currency: "eur"})
	e.bill(anna.Tenant, bill{title: "only net", date: "2025-02-11", net: "100", currency: "EUR"})
	e.bill(anna.Tenant, bill{title: "credit note", date: "2025-02-12", gross: "-30.00", currency: "EUR"})
	e.bill(anna.Tenant, bill{title: "abroad", date: "2025-02-12", gross: "7", currency: "CHF"})
	e.bill(anna.Tenant, bill{title: "unknown currency", date: "2026-02-12", gross: "1"})
	trash := e.bill(anna.Tenant, bill{title: "trash", date: "2025-01-10", gross: "1000", currency: "EUR"})
	e.Exec(`update documents set status = 'trashed' where id = $1`, trash)
	e.bill(ben.Tenant, bill{title: "foreign", date: "2025-01-10", gross: "5000", currency: "EUR"})

	sum := model.FactsQuery{Key: "gross", Aggregate: "sum"}
	res := e.facts(anna, sum)
	e.want("all", show(res), "=71.30 EUR; =7.00 CHF")
	if len(res.Documents) != 6 || res.Rows[0].Count != 5 {
		t.Errorf("documents %d, count %d", len(res.Documents), res.Rows[0].Count)
	}
	q := sum
	q.GroupBy = []string{"month"}
	e.want("months", show(e.facts(anna, q)), "2025-01=0.30 EUR; 2025-02=70.00 EUR; 2025-02=7.00 CHF; 2026-02=1.00 EUR")
	q.Limit = 1
	if res := e.facts(anna, q); show(res) != "2026-02=1.00 EUR" || !res.Truncated {
		t.Errorf("limited: %+v", res)
	}
	q = sum
	q.Filter.From, q.Filter.To = "2025-01-01", "2025-12-31"
	q.GroupBy = []string{"year"}
	e.want("year", show(e.facts(anna, q)), "2025=70.30 EUR; 2025=7.00 CHF")
	q = sum
	q.Key = "net"
	e.want("net alone", show(e.facts(anna, q)), "=100.08 EUR")
	q.Key, q.Aggregate = "gross", "avg"
	e.want("avg", show(e.facts(anna, q)), "=14.26 EUR; =7.00 CHF")
	q.Aggregate = "min"
	e.want("min", show(e.facts(anna, q)), "=7.00 CHF; =-30.00 EUR")
	q.Aggregate = "count"
	e.want("count", show(e.facts(anna, q)), "=6")
	e.want("count nothing", show(e.facts(anna, model.FactsQuery{Aggregate: "count", Filter: model.DocumentFilter{Tenant: ben.Tenant}})), "")

	q = model.FactsQuery{Key: "gross", Aggregate: "list", Limit: 2}
	res = e.facts(anna, q)
	if len(res.Rows) != 2 || !res.Truncated || res.Rows[0].Title != "unknown currency" || res.Rows[0].Value != "1.00" || *res.Rows[0].Date != "2026-02-12" {
		t.Errorf("list: %+v", res)
	}
}

// Money that nobody has spent is no spending.
func TestAmountKinds(t *testing.T) {
	t.Parallel()
	e := setup(t)
	anna := e.User("Anna")
	for i, kind := range append([]string{""}, model.AmountKinds...) {
		id := e.bill(anna.Tenant, bill{title: kind, date: "2025-01-10", gross: fmt.Sprint(int(math.Pow10(i))), currency: "EUR"})
		if kind != "" {
			e.Exec(`insert into facts (document_id, key, type, value, source) values ($1, 'amount_kind', 'text', $2, 'ai')`, id, kind)
		}
	}
	q := model.FactsQuery{Key: "gross", Aggregate: "sum"}
	e.want("spent", show(e.facts(anna, q)), "=11.00 EUR")
	q.AmountKind = model.AmountIncome
	e.want("income", show(e.facts(anna, q)), "=100000.00 EUR")
	q.Aggregate = "list"
	e.want("list of income", show(e.facts(anna, q)), "=100000.00 EUR")
	q.AmountKind = ""
	res := e.facts(anna, q)
	if len(res.Rows) != 7 || slices.ContainsFunc(res.Rows, func(r model.FactsRow) bool { return r.AmountKind != r.Title }) {
		t.Errorf("a list has all, and says what they are: %+v", res.Rows)
	}
	q.AmountKind = "bribe"
	if _, err := e.App.Services.Facts().Query(e.Context(anna), q); !errors.Is(err, httpx.ErrBadRequest) {
		t.Error(err)
	}
}

func TestDateFacts(t *testing.T) {
	t.Parallel()
	e := setup(t)
	anna := e.User("Anna")
	for title, due := range map[string]string{"a": "2025-05-01", "b": "2025-03-01"} {
		e.Exec(`insert into facts (document_id, key, type, value, source) values ($1, 'due_date', 'date', $2, 'ai')`, e.Document(anna.Tenant, title), due)
	}
	e.want("first", show(e.facts(anna, model.FactsQuery{Key: "due_date", Aggregate: "min"})), "=2025-03-01")
	if res := e.facts(anna, model.FactsQuery{Key: "due_date", Aggregate: "list"}); len(res.Rows) != 2 || !strings.HasPrefix(res.Rows[0].Value, "2025-0") {
		t.Errorf("%+v", res)
	}
}

func TestInventedQueriesAreRefused(t *testing.T) {
	t.Parallel()
	e := setup(t)
	anna := e.User("Anna")
	for _, q := range []model.FactsQuery{
		{Aggregate: "median"}, {}, {Aggregate: "sum", GroupBy: []string{"iban"}}, {Aggregate: "sum", GroupBy: []string{"month", "month"}},
		{Aggregate: "sum", Key: "due_date"}, {Aggregate: "count", GroupBy: []string{"source"}},
		{Aggregate: "sum", GroupBy: []string{"month; drop table facts"}}, {Aggregate: "sum", Key: strings.Repeat("x", 500)},
	} {
		if _, err := e.App.Services.Facts().Query(e.Context(anna), q); !errors.Is(err, httpx.ErrBadRequest) {
			t.Errorf("%+v: %v", q, err)
		}
	}
	e.want("a key like SQL", show(e.facts(anna, model.FactsQuery{Aggregate: "sum", Key: "x' or '1'='1"})), "")
}

func TestSharedDocuments(t *testing.T) {
	t.Parallel()
	e := setup(t)
	anna, ben, eve := e.User("Anna"), e.User("Ben"), e.User("Eve")
	shared := e.bill(anna.Tenant, bill{title: "power", date: "2025-03-01", correspondent: "Stadtwerke", category: "electricity", gross: "50", currency: "EUR"})
	twice := e.bill(anna.Tenant, bill{title: "both have it", date: "2025-03-02", correspondent: "Stadtwerke", category: "water", gross: "20", currency: "EUR", file: "a"})
	secret := e.bill(anna.Tenant, bill{title: "secret", date: "2025-03-03", category: "health", gross: "999", currency: "EUR"})
	e.bill(ben.Tenant, bill{title: "both have it", date: "2025-04-02", correspondent: "stadtwerke", category: "insurance", gross: "20", currency: "EUR", file: "a"})
	e.bill(ben.Tenant, bill{title: "own power", date: "2025-03-05", correspondent: "stadtwerke", category: "electricity", gross: "7", currency: "EUR"})
	e.ShareDocument(anna.Tenant, shared, ben.Tenant, "read")
	e.ShareDocument(anna.Tenant, twice, ben.Tenant, "read")
	e.Exec(`update categories set name = 'Power' where tenant_id = $1 and key = 'electricity'`, anna.Tenant)

	sum := func(by ...string) model.FactsQuery {
		return model.FactsQuery{Key: "gross", Aggregate: "sum", GroupBy: by}
	}
	e.want("total", show(e.facts(ben, sum())), "=77.00 EUR")
	e.want("months add up", show(e.facts(ben, sum("month"))), "2025-03=57.00 EUR; 2025-04=20.00 EUR")
	march := sum()
	march.Filter.From, march.Filter.To = "2025-03-01", "2025-03-31"
	e.want("the own copy decides", show(e.facts(ben, march)), "=57.00 EUR")
	e.want("category", show(e.facts(ben, sum("category"))), "Strom=57.00 EUR; Versicherung=20.00 EUR")
	e.want("correspondent", show(e.facts(ben, sum("correspondent"))), "stadtwerke=77.00 EUR")
	e.want("tenant", show(e.facts(ben, sum("tenant"))), "Anna=50.00 EUR; Ben=27.00 EUR")
	own := sum()
	own.OwnOnly = true
	e.want("own", show(e.facts(ben, own)), "=27.00 EUR")
	fromAnna := sum()
	fromAnna.Filter.Tenant = anna.Tenant
	e.want("of Anna", show(e.facts(ben, fromAnna)), "=70.00 EUR")
	e.want("Eve", show(e.facts(eve, sum())), "")

	// The recipient sorts it differently, only for himself.
	e.Exec(`insert into document_categories (tenant_id, document_id, category_id) select $1, $2, id from categories where tenant_id = $1 and key = 'housing'`, ben.Tenant, shared)
	e.want("own category wins", show(e.facts(ben, sum("category"))), "Miete/Wohnen=50.00 EUR; Versicherung=20.00 EUR; Strom=7.00 EUR")
	e.want("owner", show(e.facts(anna, sum("category"))), "Gesundheit=999.00 EUR; Power=50.00 EUR; Wasser=20.00 EUR")

	// Tags: a document counts once per name, whoever has set it.
	for _, tenant := range []model.ID{anna.Tenant, ben.Tenant} {
		e.Exec(`insert into document_tags (tenant_id, document_id, tag_id) values ($1, $2, $3)`, tenant, shared, e.Tag(tenant, "Haus"))
	}
	e.Exec(`insert into document_tags (tenant_id, document_id, tag_id) values ($1, $2, $3)`, ben.Tenant, shared, e.Tag(ben.Tenant, "Privat"))
	e.want("tags", show(e.facts(ben, sum("tag"))), "Haus=50.00 EUR; Privat=50.00 EUR; =27.00 EUR")
	e.want("tags of the owner", show(e.facts(anna, sum("tag"))), "=1019.00 EUR; Haus=50.00 EUR")

	if res := e.facts(ben, sum()); slices.Contains(res.Documents, secret) || slices.Contains(res.Documents, twice) {
		t.Errorf("documents: %v", res.Documents)
	}
	e.Exec(`update shares set revoked_at = now() where document_id = $1`, shared)
	e.want("revoked", show(e.facts(ben, sum())), "=27.00 EUR")
}

func TestExcludeNoAI(t *testing.T) {
	t.Parallel()
	e := setup(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	e.bill(anna.Tenant, bill{title: "open", date: "2025-01-01", gross: "1", currency: "EUR"})
	none := e.bill(anna.Tenant, bill{title: "secret", date: "2025-01-01", category: "health", gross: "10", currency: "EUR"})
	mine := e.bill(anna.Tenant, bill{title: "mine none", date: "2025-01-01", gross: "100", currency: "EUR", file: "x"})
	theirs := e.bill(ben.Tenant, bill{title: "his with AI", date: "2025-01-01", gross: "100", currency: "EUR", file: "x"})
	e.Exec(`update documents set ai_policy = 'none' where id in ($1, $2)`, none, mine)
	e.ShareDocument(ben.Tenant, theirs, anna.Tenant, "read")

	q := model.FactsQuery{Key: "gross", Aggregate: "sum"}
	e.want("statistics", show(e.facts(anna, q)), "=111.00 EUR")
	q.ExcludeNoAI = true
	res := e.facts(anna, q)
	e.want("chat", show(res), "=101.00 EUR")
	if res.ExcludedNoAI != 1 || slices.Contains(res.Documents, none) || slices.Contains(res.Documents, mine) {
		t.Errorf("excluded %d, documents %v", res.ExcludedNoAI, res.Documents)
	}
	q.GroupBy = []string{"category"}
	if got := show(e.facts(anna, q)); strings.Contains(got, "Gesundheit") {
		t.Errorf("tells a category of documents without AI: %s", got)
	}
	q.Filter.From = "2026-01-01"
	if res := e.facts(anna, q); res.ExcludedNoAI != 0 {
		t.Errorf("counts documents out of the period: %d", res.ExcludedNoAI)
	}
}

func TestStats(t *testing.T) {
	t.Parallel()
	e := setup(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	firm := e.Tenant("business", "Firma")
	e.Member(firm, anna.ID, "admin", "active")
	e.Member(firm, ben.ID, "viewer", "active")
	e.bill(anna.Tenant, bill{title: "a", date: "2025-01-10", correspondent: "Stadtwerke", category: "electricity", gross: "10", currency: "EUR"})
	e.bill(firm, bill{title: "b", date: "2025-02-10", correspondent: "Stadtwerke", category: "electricity", gross: "20", currency: "EUR"})
	e.bill(firm, bill{title: "c", date: "2025-02-11", category: "tax", gross: "5", currency: "EUR"})
	e.bill(firm, bill{title: "loose", date: "2025-02-11", gross: "1", currency: "EUR"})
	power := e.bill(ben.Tenant, bill{title: "shared", date: "2025-02-11", correspondent: "Wasserwerk", category: "water", gross: "3", currency: "EUR"})
	e.ShareDocument(ben.Tenant, power, anna.Tenant, "read")
	e.Exec(`insert into ai_usage (tenant_id, provider, model, operation, tokens_in, tokens_out, cost_eur, at) values
		($1, 'hetzner', 'm', 'chat', 10, 5, 0.01, '2025-02-01'), ($1, 'hetzner', 'm', 'chat', 1, 0, 0.02, '2025-02-28 12:00+00'),
		($1, 'hetzner', 'm', 'chat', 7, 0, 9, '2024-02-01'), ($2, 'mistral', 'ocr', 'ocr', 0, 0, 0.5, '2025-02-01')`, firm, ben.Tenant)
	e.Exec(`insert into jobs (kind, tenant_id, state) values ('process', $1, 'dead'), ('process', $2, 'dead')`, firm, ben.Tenant)
	// Only reading documents is processing.
	e.Exec(`insert into jobs (kind, tenant_id, document_id, state) select k, $1, $2, s from unnest(array['webhook', 'firefly.match', 'deadlines.derive', 'push.send']) k,
		unnest(array['queued', 'dead']) s`, anna.Tenant, e.Document(anna.Tenant, "Notiz"))

	const year = "/stats?from=2025-01-01&to=2025-12-31"
	s := apptest.Get[model.Stats](e.As(anna), year)
	got := fmt.Sprint(s.DocumentsPerMonth, s.SpendPerMonth, s.BySource, s.Processing, s.AI)
	e.want("numbers", got, "[{2025-01 1} {2025-02 4}] [{2025-01 10.00 EUR} {2025-02 29.00 EUR}] [{upload 5}] {0 1} [{2025-02 hetzner m 16 0 0.0300}]")

	id := func(p model.ID, key string) model.ID {
		return dbtest.Get[model.ID](e.Env, `select id from categories where tenant_id = $1 and key = $2`, p, key)
	}
	want := []struct {
		name, total string
		id          model.ID
	}{{"Strom", "30.00", ""}, {"Steuer", "5.00", id(firm, "tax")}, {"Wasser", "3.00", id(anna.Tenant, "water")}, {"–", "1.00", ""}}
	if len(s.SpendByCategory) != len(want) {
		t.Fatalf("categories: %+v", s.SpendByCategory)
	}
	for i, w := range want {
		c := s.SpendByCategory[i]
		if c.CategoryName != w.name || c.Total != w.total || (c.ID == nil) != (w.id == "") || (c.ID != nil && *c.ID != w.id) {
			t.Errorf("category %d: %+v, want %+v", i, c, w)
		}
	}
	if c := s.SpendByCorrespondent; len(c) != 3 || c[0].Name != "Stadtwerke" || c[0].ID != nil || c[0].Total != "30.00" || c[1].Name != "–" {
		t.Errorf("correspondents: %+v", c)
	}

	// Ben is only a viewer of the business and does not see its costs.
	if s := apptest.Get[model.Stats](e.As(ben), year); len(s.AI) != 1 || s.AI[0].Provider != "mistral" || s.Processing.Dead != 2 {
		t.Errorf("Ben: %+v %+v", s.AI, s.Processing)
	}
	if s := apptest.Get[model.Stats](e.As(anna), year+"&tenant="+string(firm)); len(s.SpendPerMonth) != 1 || s.SpendPerMonth[0].Total != "26.00" {
		t.Errorf("only the business: %+v", s.SpendPerMonth)
	}
	if s := apptest.Get[model.Stats](e.As(anna), year+"&own=1"); s.SpendPerMonth[1].Total != "26.00" {
		t.Errorf("own: %+v", s.SpendPerMonth)
	}
	if status, _ := e.As(anna).JSON("GET", "/stats?from=x", nil, nil); status != http.StatusBadRequest {
		t.Errorf("bad date: %d", status)
	}
	if status, _ := e.Anonymous().JSON("GET", "/stats", nil, nil); status != http.StatusUnauthorized {
		t.Errorf("anonymous: %d", status)
	}
}
