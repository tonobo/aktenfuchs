package search_test

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/fakeai"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/search"
	"aktenfuchs/internal/search/searchtest"
)

func find(t *testing.T, w *searchtest.World, p dbtest.Person, q string, more ...string) model.SearchResult {
	t.Helper()
	path := "/search?q=" + url.QueryEscape(q)
	if len(more) > 0 {
		path += "&" + strings.Join(more, "&")
	}
	return apptest.Get[model.SearchResult](w.As(p), path)
}

func ids(r model.SearchResult) []model.ID {
	out := []model.ID{}
	for _, h := range r.Items {
		out = append(out, h.Document.ID)
	}
	return out
}

type expect struct{ t *testing.T }

func (e expect) only(what string, r model.SearchResult, want ...model.ID) {
	e.t.Helper()
	got := ids(r)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) || r.Total != len(want) {
		e.t.Errorf("%s: %v (total %d), want %v", what, got, r.Total, want)
	}
}

func TestSearchSeesOnlyWhatThePersonMay(t *testing.T) {
	t.Parallel()
	w := searchtest.New(t, nil)
	anna, ben, cleo := w.User("Anna"), w.User("Ben"), w.User("Cleo")
	is := expect{t}
	doc := searchtest.Doc{Title: "Rosenkohl Rezept", From: "Rosenkohl Verlag", Gross: "17.35", Tags: []string{"Rosenkohl"}, Pages: []string{"Alles über Rosenkohl für 17,35 €."}}
	private := w.Add(anna.Tenant, doc)
	shared := w.Add(anna.Tenant, doc)
	share := w.ShareDocument(anna.Tenant, shared, ben.Tenant, "read")
	trash := w.Add(anna.Tenant, doc)
	w.Exec(`update documents set status = 'trashed' where id = $1`, trash)

	for _, q := range []string{"Rosenkohl", "17,35", `"über Rosenkohl"`, "Rosnekohl"} {
		is.only("owner "+q, find(t, w, anna, q), private, shared)
		is.only("grantee "+q, find(t, w, ben, q), shared)
		is.only("stranger "+q, find(t, w, cleo, q))
	}
	is.only("trash", find(t, w, anna, "Rosenkohl", "status=trashed"), trash)
	is.only("own", find(t, w, ben, "Rosenkohl", "own=1"))
	quick := apptest.Get[model.QuickResult](w.As(cleo), "/search/quick?q=Rosenkohl")
	if len(quick.Documents)+len(quick.Tags)+len(quick.Correspondents) > 0 {
		t.Errorf("a stranger's palette: %+v", quick)
	}
	w.Revoke(share)
	is.only("revoked", find(t, w, ben, "Rosenkohl"))
	if status, _ := w.Anonymous().JSON("GET", "/search?q=x", nil, nil); status != http.StatusUnauthorized {
		t.Errorf("without login: %d", status)
	}
}

func TestNoAIDocuments(t *testing.T) {
	t.Parallel()
	w := searchtest.New(t, nil)
	anna := w.User("Anna")
	is := expect{t}
	open := w.Add(anna.Tenant, searchtest.Doc{Title: "Arztbrief Knie", Pages: []string{"Befund am Knie."}})
	secret := w.Add(anna.Tenant, searchtest.Doc{Title: "Arztbrief Psyche", None: true, Pages: []string{"Befund der Therapie."}})
	w.Add(anna.Tenant, searchtest.Doc{Title: "Brief der Schule", None: true, Pages: []string{"Der Ausflug fällt aus."}})
	is.only("people find them", find(t, w, anna, "Arztbrief"), open, secret)
	r, err := w.App.Services.Searcher().Search(w.Context(anna), model.SearchRequest{Query: "Arztbrief Befund", ExcludeNoAI: true, Passages: true})
	if err != nil {
		t.Fatal(err)
	}
	is.only("the chat does not", r.SearchResult, open)
	if r.ExcludedNoAI != 1 || len(r.Passages) != 1 || r.Passages[0].DocumentID != open || r.Passages[0].Text != "Befund am Knie." {
		t.Errorf("excluded %d, passages %+v", r.ExcludedNoAI, r.Passages)
	}
	if w.Fake.Saw("Therapie") {
		t.Error("the text went to the provider")
	}
}

// The model writes the queries of the chat, after it has read documents.
func TestQueryFromADocumentThatIsNoneNow(t *testing.T) {
	t.Parallel()
	w := searchtest.New(t, nil)
	anna, ben := w.User("Anna"), w.User("Ben")
	source := w.Add(anna.Tenant, searchtest.Doc{Title: "Attest", Pages: []string{"Diagnose Kuckuckskrankheit"}})
	other := w.Add(anna.Tenant, searchtest.Doc{Title: "Kuckuckskrankheit erklärt", Pages: []string{"Ein Artikel."}})
	lent := w.Add(ben.Tenant, searchtest.Doc{Title: "Bens Brief", Pages: []string{"Etwas über Dachsbauten."}})
	share := w.ShareDocument(ben.Tenant, lent, anna.Tenant, "read")
	ask := func(q string, doc model.ID) model.SearchResponse {
		t.Helper()
		r, err := w.App.Services.Searcher().Search(w.Context(anna), model.SearchRequest{Query: q, QueryDocs: []model.ID{doc}, ExcludeNoAI: true, Passages: true})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	w.Fake.Reset()
	if r := ask("Kuckuckskrankheit", source); r.Degraded || !w.Fake.Saw("Kuckuckskrankheit") {
		t.Errorf("while it is allowed the query is embedded: degraded %v", r.Degraded)
	}
	w.NoAI(source)
	w.Fake.Reset()
	r := ask("Kuckuckskrankheit Behandlung", source)
	if n := len(w.Fake.Requests("")); n != 0 {
		t.Errorf("%d requests to the provider", n)
	}
	if !r.Degraded || !slices.Contains(ids(r.SearchResult), other) || r.ExcludedNoAI != 1 {
		t.Errorf("text search goes on: degraded %v, %v, excluded %d", r.Degraded, ids(r.SearchResult), r.ExcludedNoAI)
	}
	w.Revoke(share)
	if ask("Dachsbauten", lent); w.Fake.Saw("Dachsbauten") {
		t.Error("the query was sent after the share had ended")
	}
}

func TestDegraded(t *testing.T) {
	t.Parallel()
	w := searchtest.New(t, nil)
	anna := w.User("Anna")
	is := expect{t}
	doc := w.Add(anna.Tenant, searchtest.Doc{Title: "Stromrechnung", Pages: []string{"Verbrauch 3000 kWh"}})
	reason := func(r model.SearchResult) string {
		if r.DegradedReason == nil {
			return ""
		}
		return *r.DegradedReason
	}

	search.SetPatience(w.App, 150*time.Millisecond)
	w.Fake.Fail(fakeai.Failure{Path: "embeddings", Delay: time.Second})
	start := time.Now()
	r := find(t, w, anna, "Strom")
	if took := time.Since(start); took > 900*time.Millisecond || !r.Degraded || reason(r) != "provider" {
		t.Errorf("slow provider: %v, degraded %v %q", took, r.Degraded, reason(r))
	}
	is.only("slow provider", r, doc)
	time.Sleep(1200 * time.Millisecond) // the late vector arrives
	if r = find(t, w, anna, "Strom"); r.Degraded {
		t.Error("the late vector is not used")
	}
	if n := len(w.Fake.Requests("embeddings")); n != 2 { // one for the document
		t.Errorf("%d requests, want one for the document and one for the query", n)
	}

	w.Fake.Fail(fakeai.Failure{Path: "embeddings", Status: 401})
	r = find(t, w, anna, "Verbrauch")
	is.only("broken provider", r, doc)
	if reason(r) != "provider" {
		t.Errorf("reason %q", reason(r))
	}
	if r = find(t, w, anna, `"3000 kWh"`); r.Degraded {
		t.Error("a phrase needs no vector")
	}

	off := searchtest.New(t, func(c *config.Config) { c.HetznerAPIKey = "" })
	ben := off.User("Ben")
	doc = off.Add(ben.Tenant, searchtest.Doc{Title: "Stromrechnung"})
	r = find(t, off, ben, "Strom")
	is.only("without AI", r, doc)
	if !r.Degraded || reason(r) != "not_configured" {
		t.Errorf("degraded %v %q", r.Degraded, reason(r))
	}
}

func TestExactHitsComeFirst(t *testing.T) {
	t.Parallel()
	w := searchtest.New(t, nil)
	anna := w.User("Anna")
	exact := w.Add(anna.Tenant, searchtest.Doc{Title: "Beleg", Gross: "89.90", Number: "KD-4711-22"})
	inText := w.Add(anna.Tenant, searchtest.Doc{Title: "Brief", Pages: []string{"Strom Strom Strom", "Sie zahlen 89,90 € bis Mai."}})
	near := w.Add(anna.Tenant, searchtest.Doc{Title: "Strom 1189,90", Gross: "1189.90", Pages: []string{"Strom kostet 1.189,90 € oder 89,905"}})
	r := find(t, w, anna, "Strom 89,90")
	got := ids(r)
	if len(got) != 3 || got[2] != near {
		t.Fatalf("order %v, want %s and %s before %s", got, exact, inText, near)
	}
	for _, h := range r.Items {
		if has := slices.Contains(h.Matched, model.MatchExact); has != (h.Document.ID != near) {
			t.Errorf("%s matched %v", h.Document.Title, h.Matched)
		}
		if h.Document.ID == inText && (h.Snippets[0].Page != 2 || h.Snippets[0].HTML != "Sie zahlen <mark>89,90</mark> € bis Mai.") {
			t.Errorf("snippet %+v", h.Snippets)
		}
	}
	for _, q := range []string{"KD-4711-22", "kd4711 22", "KD 4711"} {
		if r := find(t, w, anna, q); len(r.Items) == 0 || r.Items[0].Document.ID != exact {
			t.Errorf("%s: %v", q, ids(r))
		}
	}
}

func TestSnippetsAreSafe(t *testing.T) {
	t.Parallel()
	w := searchtest.New(t, nil)
	anna := w.User("Anna")
	w.Add(anna.Tenant, searchtest.Doc{Title: "Angriff", Pages: []string{`<script>alert("x")</script> Strom & <mark>Gas</mark> <img src=x onerror=y>`}})
	r := find(t, w, anna, "Strom")
	want := `&lt;script&gt;alert(&#34;x&#34;)&lt;/script&gt; <mark>Strom</mark> &amp; &lt;mark&gt;Gas&lt;/mark&gt; &lt;img src=x onerror=y&gt;`
	if len(r.Items) != 1 || len(r.Items[0].Snippets) != 1 || r.Items[0].Snippets[0].HTML != want {
		t.Errorf("%+v", r.Items)
	}
}

func TestSnippetNamesThePageWithTheWords(t *testing.T) {
	t.Parallel()
	w := searchtest.New(t, nil)
	anna := w.User("Anna")
	id := w.Add(anna.Tenant, searchtest.Doc{Title: "Vertrag", Pages: []string{"Erste Seite", "Hier steht die Kaution", "Dritte Seite"}})
	w.Exec(`delete from chunks where document_id = $1`, id)
	w.Exec(`insert into chunks (tenant_id, document_id, idx, page_from, page_to, text) values ($1, $2, 0, 1, 3, 'Erste Seite Hier steht die Kaution Dritte Seite')`, anna.Tenant, id)
	r := find(t, w, anna, "Kautionen")
	if len(r.Items) != 1 || r.Items[0].Snippets[0].Page != 2 || !strings.Contains(r.Items[0].Snippets[0].HTML, "<mark>Kaution</mark>") {
		t.Errorf("%+v", r.Items)
	}
}

func TestPeriodsAndFilters(t *testing.T) {
	t.Parallel()
	w := searchtest.New(t, nil)
	search.SetNow(w.App, time.Date(2026, 3, 18, 12, 0, 0, 0, time.UTC))
	anna := w.User("Anna")
	is := expect{t}
	bill24 := w.Add(anna.Tenant, searchtest.Doc{Title: "Miete", Date: "2024-06-01", Gross: "800.00", Category: "housing"})
	bill25 := w.Add(anna.Tenant, searchtest.Doc{Title: "Miete", Date: "2025-06-01", Gross: "850.00"})
	late := w.Add(anna.Tenant, searchtest.Doc{Title: "Miete Abrechnung 2024", Date: "2025-09-01"})

	r := find(t, w, anna, "Miete letztes Jahr")
	is.only("letztes Jahr", r, bill25, late)
	if r.Interpreted.From != "2025-01-01" || r.Interpreted.To != "2025-12-31" || r.Interpreted.PeriodText != "letztes Jahr" {
		t.Errorf("interpreted %+v", r.Interpreted)
	}
	is.only("a year also stands in titles", find(t, w, anna, "Miete 2024"), bill24, late)
	is.only("only a period", find(t, w, anna, "last year"), bill25, late)
	r = find(t, w, anna, "Miete letztes Jahr", "from=2024-01-01", "to=2024-12-31")
	is.only("chosen dates win", r, bill24)
	if r.Interpreted.PeriodText != "" || r.Interpreted.From != "" {
		t.Errorf("interpreted %+v", r.Interpreted)
	}
	is.only("period taken back", find(t, w, anna, "Miete letztes Jahr", "noPeriod=1"), bill24, bill25, late)
	is.only("amount", find(t, w, anna, "Miete", "amountMin=820"), bill25)
	cat := dbtest.Get[model.ID](w.Env, `select id from categories where tenant_id = $1 and key = 'housing'`, anna.Tenant)
	is.only("category", find(t, w, anna, "Miete", "category="+string(cat)), bill24)
	is.only("blank", find(t, w, anna, "  "))
	if status, _ := w.As(anna).JSON("GET", "/search?q=x&from=never", nil, nil); status != http.StatusBadRequest {
		t.Errorf("bad filter: %d", status)
	}
	if status, _ := w.As(anna).JSON("GET", "/search?q=x&cursor=%25", nil, nil); status != http.StatusBadRequest {
		t.Errorf("bad cursor: %d", status)
	}
	if r := find(t, w, anna, `"Miete Abrechnung"`); len(r.Items) != 1 || !slices.Equal(r.Interpreted.Phrases, []string{"Miete Abrechnung"}) {
		t.Errorf("phrase: %v %+v", ids(r), r.Interpreted)
	}
	// Whatever people type, it is no syntax.
	for _, q := range []string{`'`, `\`, `a & | ! ( ) :*`, `"`, `%`, `_`, "\x00a", "\xff", strings.Repeat("wort ", 400), `"a' b\"`, "🦊"} {
		find(t, w, anna, q)
	}
}

func TestPaging(t *testing.T) {
	t.Parallel()
	w := searchtest.New(t, nil)
	anna := w.User("Anna")
	for i := range 23 {
		w.Add(anna.Tenant, searchtest.Doc{Title: fmt.Sprintf("Beleg Nummer %d", i), Pages: []string{strings.Repeat("Beleg ", i%7+1)}})
	}
	seen := map[model.ID]bool{}
	cursor, pages := "", 0
	for {
		r := find(t, w, anna, "Beleg", "limit=10", "cursor="+cursor)
		pages++
		for _, id := range ids(r) {
			if seen[id] {
				t.Errorf("%s comes twice", id)
			}
			seen[id] = true
		}
		if r.Total != 23 {
			t.Errorf("total %d", r.Total)
		}
		if r.NextCursor == nil {
			break
		}
		cursor = *r.NextCursor
	}
	if len(seen) != 23 || pages != 3 {
		t.Errorf("%d documents on %d pages", len(seen), pages)
	}
}

func TestQuick(t *testing.T) {
	t.Parallel()
	w := searchtest.New(t, nil)
	anna := w.User("Anna")
	doc := w.Add(anna.Tenant, searchtest.Doc{Title: "Stromrechnung", From: "Stromio", Tags: []string{"Ökostrom", "Strom"}})
	w.Fake.Reset()
	r := apptest.Get[model.QuickResult](w.As(anna), "/search/quick?q=stro")
	if len(r.Documents) != 1 || r.Documents[0].ID != doc || len(r.Tags) != 2 || r.Tags[0].Name != "Strom" || len(r.Correspondents) != 1 {
		t.Errorf("%+v", r)
	}
	if r = apptest.Get[model.QuickResult](w.As(anna), "/search/quick?q="); len(r.Documents) != 0 {
		t.Errorf("blank: %+v", r)
	}
	if n := len(w.Fake.Requests("")); n != 0 {
		t.Errorf("the palette made %d requests to the provider", n)
	}
}

func TestProviderLimit(t *testing.T) {
	t.Parallel()
	w := searchtest.New(t, nil)
	search.SetPatience(w.App, 10*time.Second)
	anna, ben := w.User("Anna"), w.User("Ben")
	doc := w.Add(anna.Tenant, searchtest.Doc{Title: "Stromrechnung"})
	w.Fake.Reset()
	for i := range 30 {
		if r := find(t, w, anna, fmt.Sprintf("Strom wort%d", i)); r.Degraded {
			t.Fatalf("search %d is degraded", i)
		}
	}
	r := find(t, w, anna, "Strom")
	if !r.Degraded || len(r.Items) != 1 || r.Items[0].Document.ID != doc {
		t.Errorf("one more: degraded %v, %v", r.Degraded, ids(r))
	}
	if find(t, w, anna, "Strom wort1").Degraded {
		t.Error("what is known needs no request")
	}
	if n := len(w.Fake.Requests("embeddings")); n != 30 {
		t.Errorf("%d requests", n)
	}
	if find(t, w, ben, "Strom").Degraded {
		t.Error("the limit is for each user")
	}
	w.Exec(`update search_usage set at = array(select t - interval '1 minute' from unnest(at) t)`)
	if find(t, w, anna, "Strom").Degraded {
		t.Error("a minute later it works again")
	}
}
