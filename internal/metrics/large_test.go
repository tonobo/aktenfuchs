package metrics_test

import (
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/metrics"
)

// TestLargeArchive measures, so it runs only on demand:
//
//	AKTENFUCHS_LATENCY=1 go test -run LargeArchive -v ./internal/metrics
//
// A scrape must stay cheap with 10,000 documents and 200,000 requests to the
// AI. The log says what each group costs on its own; the first scrape does not
// wait for all of them.
func TestLargeArchive(t *testing.T) {
	if os.Getenv("AKTENFUCHS_LATENCY") == "" {
		t.Skip("set AKTENFUCHS_LATENCY=1")
	}
	e := dbtest.NewEnv(t)
	for _, sql := range []string{
		`insert into users (name, email) select 'P' || g, 'p' || g || '@example.org' from generate_series(1, 50) g`,
		`insert into tenants (kind, name, user_id) select 'person', name, id from users`,
		`insert into documents (tenant_id, title, status, filed_at, added_at, source_kind, page_count, mime, size, doc_date)
			select t.id, 'Brief ' || g, case when g % 10 = 0 then 'inbox' else 'filed' end, case when g % 10 > 0 then now() - g * interval '1 hour' end,
				now() - g * interval '1 hour' - interval '1 day', 'upload', 3, 'application/pdf', 1000, '2026-01-01'
			from generate_series(1, 200) g, tenants t`,
		`insert into document_ingest (document_id, auto) select id, jsonb_build_object('fields', jsonb_build_object('title', jsonb_build_object('value', title, 'by', 2)))
			from documents on conflict (document_id) do update set auto = excluded.auto`,
		`insert into chunks (tenant_id, document_id, idx, page_from, page_to, text) select tenant_id, id, 0, 1, 1, 'Wort' from documents`,
		`insert into audit_log (tenant_id, document_id, user_id, action, at) select d.tenant_id, d.id, t.user_id, (array['created', 'filed', 'updated'])[g], d.added_at
			from documents d join tenants t on t.id = d.tenant_id, generate_series(1, 3) g`,
		`insert into ai_usage (tenant_id, user_id, provider, model, operation, tokens_in, tokens_out, pages, cost, currency, at)
			select t.id, case when g % 3 = 0 then t.user_id end, 'hetzner', 'm' || g % 4, (array['chat', 'extract', 'embed'])[g % 3 + 1], 1000, 100, 0, 0.001, 'EUR', now() - g * interval '20 minutes'
			from tenants t, generate_series(1, 4000) g`,
		`insert into jobs (kind, tenant_id, document_id, state) select 'process', tenant_id, id, 'done' from documents`,
		`insert into pages (document_id, n, text, source, confidence) select id, g, 'Wort', 'mistral_ocr', 0.9 from documents, generate_series(1, 3) g`,
		`insert into blobs (tenant_id, sha256, size) select tenant_id, encode(sha256((id::text || g)::bytea), 'hex'), 1000 from documents, generate_series(1, 5) g`,
		`insert into document_files (tenant_id, document_id, role, page, sha256, mime, size)
			select tenant_id, id, (array['original', 'archive', 'thumbnail', 'page_image', 'page_image'])[g], g, encode(sha256((id::text || g)::bytea), 'hex'), 'application/pdf', 1000
			from documents, generate_series(1, 5) g`,
		`insert into chats (user_id, title) select id, 'Chat' from users, generate_series(1, 20)`,
		`insert into chat_messages (chat_id, role, content, created_at) select c.id, (array['user', 'assistant'])[g % 2 + 1], 'Wort', now() - g * interval '5 hours'
			from chats c, generate_series(1, 40) g`,
		`analyze`,
	} {
		e.Exec(sql)
	}
	if n := dbtest.Get[int](e, `select count(*) from documents`); n != 10_000 {
		t.Fatalf("%d documents", n)
	}
	m := metrics.New(e.DB, metrics.Options{Users: 20})
	t.Cleanup(m.Close)
	once := func() (time.Duration, int) {
		start, w := time.Now(), httptest.NewRecorder()
		m.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
		return time.Since(start), w.Body.Len()
	}
	first, _ := once()
	if first > 5*time.Second {
		t.Errorf("the first scrape took %v", first)
	}
	body := scrape(t, m)
	second, size := once()
	if second > time.Second {
		t.Errorf("a scrape from the cache took %v", second)
	}
	t.Logf("first %v, then %v, %d bytes", first, second, size)
	for _, line := range groupTimes.FindAllString(body, -1) {
		t.Log(line)
	}
}
