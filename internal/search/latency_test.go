package search_test

import (
	"context"
	"os"
	"slices"
	"testing"
	"time"

	"aktenfuchs/internal/model"
	"aktenfuchs/internal/search"
	"aktenfuchs/internal/search/searchtest"
)

// TestLatency needs some minutes and disk space, so it runs only on demand:
//
//	AKTENFUCHS_LATENCY=1 go test -run Latency -v -timeout 30m ./internal/search
//
// The archive has 2400 documents of the person who searches, as many of
// somebody else and three passages each. One in six passages has a frequent
// word.
//
// It takes about 400 MB in the database, whose disk may be small and is used by
// others: never run it twice at the same time, and look before making it larger.
func TestLatency(t *testing.T) {
	const documents = 2400
	if os.Getenv("AKTENFUCHS_LATENCY") == "" {
		t.Skip("set AKTENFUCHS_LATENCY=1")
	}
	w := searchtest.New(t, nil)
	search.SetPatience(w.App, 10*time.Second)
	anna, ben := w.User("Anna"), w.User("Ben")
	small := w.User("Cleo")
	run := func(sql string, args ...any) {
		t.Helper()
		if _, err := w.Super.Exec(context.Background(), sql, args...); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	start := time.Now()
	run(`drop index chunks_embedding`)
	for _, p := range []struct {
		tenant model.ID
		n      int
	}{{anna.Tenant, documents}, {ben.Tenant, documents}, {small.Tenant, 300}} {
		run(`insert into documents (tenant_id, title, correspondent_name, doc_date, lang, status)
			select $1, (array['Stromrechnung','Mietvertrag','Arztbrief','Versicherungsschein','Bestellung','Kontoauszug','Gehaltsabrechnung'])[1 + i % 7] || ' ' || i,
				'Firma ' || (i % 200), date '2015-01-01' + i % 4000, 'de', 'filed' from generate_series(1, $2::int) i`, p.tenant, p.n)
	}
	run(`create temp table vocabulary as select (row_number() over ())::int as n, w from (select unnest(string_to_array(
		'Rechnung Betrag Vertrag Kunde Strom Zähler Verbrauch Miete Wohnung Nachzahlung Versicherung Beitrag Schaden Arzt Befund Behandlung Konto Buchung Gehalt Steuer Bescheid Garantie Gerät Bestellung Lieferung Straße Haus Termin Frist Kündigung', ' ')) as w
		union all select substr(translate(md5(i::text), '0123456789', 'ghijklmnop'), 1, 9) from generate_series(1, 5000) i) x`)
	run(`insert into chunks (tenant_id, document_id, idx, text, embed_model)
		select d.tenant_id, d.id, k, (select string_agg(v.w, ' ') from (select case when g % 4 = 0 then 1 + (abs(hashtext(d.id::text || k)) % 30 + g % 20 / 4 * 7) % 30 else 1 + floor(random() * 5030) end::int as pick
			from generate_series(1, 300) g where d.id is not null) r join vocabulary v on v.n = r.pick) || ' Betrag ' || (k * 7 + 10) || ',90 €', 'fake'
		from documents d, generate_series(0, 2) k`)
	run(`insert into facts (document_id, key, type, value, currency, source) select id, 'gross', 'money', (10 + random() * 900)::numeric(10,2)::text, 'EUR', 'ai' from documents`)
	run(`insert into facts (document_id, key, type, value, source) select id, 'invoice_number', 'text', 'RE-' || (100000 + row_number() over ()), 'ai' from documents`)
	// Random vectors around 200 centers, since real ones form clusters, too.
	run(`alter table chunks disable trigger user`)
	run(`create temp table centers as select c, array_agg((random() - 0.5)::float4 order by i) as v from generate_series(0, 199) c, generate_series(1, 1024) i group by c`)
	run(`update chunks set embedding = x.v::vector from (select ch.id, (select array_agg(e + (random() - 0.5)::float4 * 0.6 order by o) from unnest(ce.v) with ordinality u(e, o) where ch.id is not null) as v
		from (select id, (row_number() over () % 200)::int as c from chunks) ch join centers ce using (c)) x where x.id = chunks.id`)
	run(`alter table chunks enable trigger user`)
	run(`set max_parallel_maintenance_workers = 0`)
	run(`set maintenance_work_mem = '256MB'`)
	run(`create index chunks_embedding on chunks using hnsw (embedding vector_cosine_ops)`)
	run(`vacuum analyze`)
	t.Logf("prepared in %v", time.Since(start).Round(time.Second))

	for _, q := range []struct {
		name string
		ctx  context.Context
		r    model.SearchRequest
	}{
		{"one frequent word", w.Context(anna), model.SearchRequest{Query: "Rechnung"}},
		{"three frequent words", w.Context(anna), model.SearchRequest{Query: "Strom Rechnung Nachzahlung"}},
		{"eight frequent words", w.Context(anna), model.SearchRequest{Query: "Strom Rechnung Nachzahlung Zähler Verbrauch Beitrag Kunde Miete"}},
		{"title and number", w.Context(anna), model.SearchRequest{Query: "Mietvertrag RE-104711"}},
		{"amount", w.Context(anna), model.SearchRequest{Query: "17,90 €"}},
		{"phrase", w.Context(anna), model.SearchRequest{Query: `"Betrag 24,90"`}},
		{"one year", w.Context(anna), model.SearchRequest{Query: "Strom Rechnung 2019"}},
		{"nothing fits", w.Context(anna), model.SearchRequest{Query: "Xylophon"}},
		{"few documents, much of others", w.Context(small), model.SearchRequest{Query: "Strom Nachzahlung"}},
		{"chat", w.Context(anna), model.SearchRequest{Query: "Strom Nachzahlung", ExcludeNoAI: true, Passages: true, Limit: 8}},
	} {
		var took []time.Duration
		found := 0
		for range 21 {
			start := time.Now()
			r, err := w.App.Services.Searcher().Search(q.ctx, q.r)
			if err != nil {
				t.Fatal(err)
			}
			took, found = append(took, time.Since(start)), r.Total
		}
		slices.Sort(took)
		t.Logf("%-30s median %4d ms, slowest of 21 %4d ms, %d documents", q.name, took[10].Milliseconds(), took[20].Milliseconds(), found)
	}
}
