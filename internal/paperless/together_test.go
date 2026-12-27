package paperless

import (
	"testing"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/deadlines"
	"aktenfuchs/internal/documents"
	"aktenfuchs/internal/firefly"
	"aktenfuchs/internal/ingest"
	"aktenfuchs/internal/push"
	"aktenfuchs/internal/webhooks"
)

// The import with the real modules. Nobody hears of old documents: no push, no
// webhook, no search in Firefly, no reminder of dates long past.
func TestTogether(t *testing.T) {
	t.Parallel()
	s := household("2")
	s.document(40, "letter.eml", "From: school@example.org\r\nSubject: Trip\r\nMessage-ID: <1@example.org>\r\nContent-Type: text/plain\r\n\r\nHello\r\n", fields{"title": "School trip"})
	s.document(41, "note.txt", "only text", fields{"title": "A note", "tags": []int{5}})
	h := &home{exports: s.write(t), Server: apptest.New(t, apptest.Options{Jobs: true, Modules: []func(*app.App) error{
		Register, documents.Register, deadlines.Register, push.Register, webhooks.Register, firefly.Register, ingest.Register,
	}})}
	h.anna, h.ben = h.User("Anna"), h.User("Ben")
	h.shop, h.parents = h.Tenant("business", "Laden"), h.Tenant("virtual", "Eltern")
	h.Member(h.parents, h.ben.ID, "viewer", "active")
	h.setMapping(t, mappingText)
	has(t, h.mustRun(t), "Anna: 4 documents, 2 of them without AI", "1 links between documents made")
	h.WaitForJobs()

	if got := dbtest.Get[string](h.Env, `select string_agg(title || ' ' || status || ' ' || ai_policy, ', ' order by title collate "C") from documents`); got !=
		"A note filed none, Ben's letter filed none, Doctor inbox none, Energy bill filed standard, Nobody's filed standard, Offer filed standard, School trip filed standard" {
		t.Errorf("documents: %s", got)
	}
	bill := h.anna.Tenant
	if got := dbtest.Get[string](h.Env, `select d.doc_date || ' ' || d.correspondent_name || ' ' || (select string_agg(key || '=' || value, ',' order by key collate "C") from facts f where f.document_id = d.id and key in ('gross', 'due_date', 'Room'))
		|| ' ' || (select string_agg(source, ',') from pages p where p.document_id = d.id) from documents d where tenant_id = $1 and title = 'Energy bill'`, bill); got !=
		"2025-01-01 Example Energy Room=Cellar,due_date=2025-02-01,gross=89.90 import,import" {
		t.Errorf("bill: %s", got)
	}
	if got := dbtest.Get[string](h.Env, `select string_agg(kind || ' ' || date || ' ' || (done_at is not null), ',') from deadlines`); got != "due 2025-02-01 true" {
		t.Errorf("deadlines: %s", got)
	}
	if got := dbtest.Get[string](h.Env, `select coalesce(string_agg(distinct kind, ','), '') from jobs where kind not in ('process', 'classify', 'embed', 'stacks.find', 'duplicates.find')`); got != "" {
		t.Errorf("the import caused jobs: %s", got)
	}
	if n := dbtest.Get[int](h.Env, `select count(*) from document_grants g join tenants t on t.id = g.target_tenant where t.name = 'Eltern'`); n != 1 {
		t.Errorf("%d documents shared with the parents", n)
	}
}
