package stats_test

import (
	"os"
	"slices"
	"testing"
	"time"

	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/model"
)

// TestLatency runs on demand:
//
//	AKTENFUCHS_LATENCY=1 go test -run Latency -v ./internal/stats
//
// Anna has 10,000 documents of four years, Ben as many, and each sees 500 of the
// other. Every document has an amount, a history and AI usage, and Anna has
// asked 5,000 questions.
func TestLatency(t *testing.T) {
	if os.Getenv("AKTENFUCHS_LATENCY") == "" {
		t.Skip("set AKTENFUCHS_LATENCY=1")
	}
	const documents, limit = 10_000, 500 * time.Millisecond
	e := setup(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	for _, p := range []struct{ tenant, user, other model.ID }{{anna.Tenant, anna.ID, ben.Tenant}, {ben.Tenant, ben.ID, anna.Tenant}} {
		e.Exec(`insert into documents (tenant_id, title, correspondent_name, category_id, doc_date, added_at, filed_at, status, size, original_sha256, source_kind)
			select $1, 'Rechnung ' || i, 'Firma ' || (i % 300), (select id from categories where tenant_id = $1 order by name offset i % 11 limit 1),
				current_date - i % 1460, now() - make_interval(days => i % 1460), now() - make_interval(days => i % 1460, hours => -5), 'filed', 1000 + i,
				encode(sha256(($1::uuid::text || i)::bytea), 'hex'), (array['upload', 'mail', 'camera', 'smtp'])[1 + i % 4] from generate_series(1, $2::int) i`, p.tenant, documents)
		e.Exec(`insert into facts (document_id, key, type, value, currency, source) select id, 'gross', 'money', (10 + random() * 900)::numeric(10, 2)::text, 'EUR', 'ai' from documents where tenant_id = $1`, p.tenant)
		e.Exec(`insert into audit_log (tenant_id, document_id, user_id, action, detail, at)
			select tenant_id, id, $2::uuid, a, case a when 'updated' then '{"fields": ["title"]}' else '{"auto": false}' end::jsonb, filed_at
			from documents, unnest(array['created', 'updated', 'filed']) a where tenant_id = $1`, p.tenant, p.user)
		e.Exec(`insert into ai_usage (tenant_id, document_id, provider, model, operation, tokens_in, cost, at)
			select tenant_id, id, 'hetzner', o, o, 1000, 0.001, added_at from documents, unnest(array['extract', 'embed', 'ocr']) o where tenant_id = $1`, p.tenant)
		e.Exec(`insert into ai_usage (tenant_id, user_id, provider, model, operation, tokens_in, cost, at)
			select $1, $2, 'hetzner', 'chat', 'chat', 1000, 0.001, now() - make_interval(hours => i) from generate_series(1, 20000) i`, p.tenant, p.user)
		e.Exec(`insert into blobs (tenant_id, sha256, size) select tenant_id, encode(sha256((id::text || r)::bytea), 'hex'), 100 from documents, unnest(array['a', 'b', 'c']) r where tenant_id = $1`, p.tenant)
		e.Exec(`insert into document_files (tenant_id, document_id, role, sha256, mime, size) select tenant_id, id, r.role, encode(sha256((id::text || r.name)::bytea), 'hex'), 'application/pdf', 100
			from documents, (values ('a', 'original'), ('b', 'thumbnail')) r (name, role) where tenant_id = $1`, p.tenant)
		e.Exec(`insert into deadlines (tenant_id, document_id, kind, derived, date, done_at) select tenant_id, id, 'due', true, doc_date + 14, filed_at from documents where tenant_id = $1`, p.tenant)
		e.Exec(`insert into shares (owner_tenant, document_id, target_tenant) select tenant_id, id, $2 from documents where tenant_id = $1 order by doc_date desc limit 500`, p.tenant, p.other)
	}
	e.Exec(`insert into chats (user_id) select $1 from generate_series(1, 1000)`, anna.ID)
	e.Exec(`insert into chat_messages (chat_id, role, created_at, source_documents)
		select c.id, r, now() - make_interval(hours => i), case r when 'assistant' then array(select id from documents where tenant_id = $1 offset i * 7 limit 8) else '{}' end
		from (select id, row_number() over () as n from chats) c, generate_series(1, 5) i, unnest(array['user', 'assistant']) r`, anna.Tenant)
	e.Exec(`vacuum analyze`)

	client := e.As(anna)
	from, to := time.Now().AddDate(-1, 0, 1).Format(time.DateOnly), time.Now().Format(time.DateOnly)
	year, all := "?from="+from+"&to="+to, "?from=2000-01-01&to="+to
	for _, path := range []string{
		"/stats" + year, "/stats" + all, "/stats/spending" + year, "/stats/spending" + all, "/stats/filing" + year, "/stats/filing" + all,
		"/stats/fips" + year, "/stats/documents" + all + "&list=filed", "/stats/documents" + all + "&list=corrected",
		"/stats/documents" + all + "&list=late", "/stats/documents" + all + "&list=read", "/stats/documents" + all + "&list=largest",
	} {
		var took []time.Duration
		for range 11 {
			start := time.Now()
			apptest.Get[any](client, path)
			took = append(took, time.Since(start))
		}
		slices.Sort(took)
		t.Logf("median %4d ms, slowest of 11 %4d ms  %s", took[5].Milliseconds(), took[10].Milliseconds(), path)
		if took[5] > limit {
			t.Errorf("%s takes too long", path)
		}
	}
}
