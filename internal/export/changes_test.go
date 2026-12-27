package export

import (
	"testing"
	"time"

	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/export/names"
	"aktenfuchs/internal/model"
)

// An incremental export has every document of which its metadata.json or a file
// would be different now, whatever has changed and whoever did it.
func TestSinceFindsEveryChange(t *testing.T) {
	t.Parallel()
	s := start(t, nil, false)
	anna, ben, invoice, mail := archive(t, s)
	other := s.Document(anna.Tenant, "Bleibt gleich")
	l := &loader{db: s.App.DB, tenant: anna.Tenant}
	changed := func() (ids []model.ID) {
		t.Helper()
		hs, err := l.heads(s.AsTenant(anna.Tenant), time.Now().Add(-time.Hour), names.New(names.Normal))
		if err != nil {
			t.Fatal(err)
		}
		for _, h := range hs {
			if h.changed {
				ids = append(ids, h.id)
			}
		}
		return ids
	}
	// Everything so far was long ago.
	calm := func() {
		s.Exec(`update document_changes set changed_at = '2025-01-01'`)
	}
	calm()
	if ids := changed(); len(ids) != 0 {
		t.Fatalf("nothing has changed, got %v", ids)
	}
	sum := addFile(t, s, anna.Tenant, other, "page_image", "", "image/png", 1, random(10, 77))
	for _, c := range []struct {
		name, sql string
		args      []any
	}{
		{"text read again", `update pages set text = 'better' where document_id = $1 and n = 1`, []any{invoice}},
		{"page gone", `delete from pages where document_id = $1 and n = 2`, []any{invoice}},
		{"file replaced", `update document_files set sha256 = $2 where document_id = $1 and role = 'thumbnail'`, []any{invoice, sum}},
		{"file gone", `delete from document_files where document_id = $1 and role = 'thumbnail'`, []any{invoice}},
		{"fact corrected", `update facts set value = '90.00' where document_id = $1 and key = 'gross'`, []any{invoice}},
		{"fact gone", `delete from facts where document_id = $1 and key = 'gross'`, []any{invoice}},
		{"tag confirmed", `update document_tags set state = 'confirmed' where document_id = $1 and state = 'suggested'`, []any{invoice}},
		{"tag taken off", `delete from document_tags where document_id = $1 and tenant_id = $2`, []any{invoice, anna.Tenant}},
		{"deadline done", `update deadlines set done_at = now() where document_id = $1`, []any{invoice}},
		{"deadline moved", `update deadlines set date = '2031-01-01' where document_id = $1`, []any{invoice}},
		{"reminder gone", `delete from deadlines where document_id = $1`, []any{invoice}},
		{"target in the trash", `update documents set status = 'trashed' where id = $1`, []any{mail}},
		{"link gone", `delete from links where document_id = $1`, []any{invoice}},
		{"came again", `insert into document_origins (document_id, source_kind) values ($1, 'mail')`, []any{invoice}},
		{"title", `update documents set title = 'Neu' where id = $1`, []any{invoice}},
		{"correspondent renamed", `update correspondents set name = 'Neue Stadtwerke' where tenant_id = $1`, []any{anna.Tenant}},
		{"category renamed", `update categories set name = 'Energie' where tenant_id = $1 and key = 'electricity'`, []any{anna.Tenant}},
		{"shared", `insert into audit_log (tenant_id, document_id, action) values ($2, $1, 'shared')`, []any{invoice, anna.Tenant}},
	} {
		calm()
		s.Exec(c.sql, c.args...)
		if ids := changed(); len(ids) != 1 || ids[0] != invoice {
			t.Errorf("%s: %v, want only %s", c.name, ids, invoice)
		}
	}
	// What is not in the export does not count.
	calm()
	s.Exec(`update documents set processing_step = 'process' where id = $1`, other)
	s.Exec(`insert into document_tags (tenant_id, document_id, tag_id) values ($1, $2, $3)`, ben.Tenant, invoice, s.Tag(ben.Tenant, "Seins"))
	if ids := changed(); len(ids) != 0 {
		t.Errorf("exported for nothing: %v", ids)
	}
	// A renamed suggested tag, and a document that is new but dated back.
	calm()
	s.Exec(`insert into document_tags (tenant_id, document_id, tag_id, state) select tenant_id, $1, id, 'suggested' from tags where tenant_id = $2 and name = 'Haus'`, invoice, anna.Tenant)
	calm()
	s.Exec(`update tags set name = 'Wohnung' where tenant_id = $1 and name = 'Haus'`, anna.Tenant)
	if ids := changed(); len(ids) != 1 {
		t.Errorf("a renamed tag: %v", ids)
	}
	calm()
	s.Exec(`insert into documents (tenant_id, title, status, added_at, updated_at) values ($1, 'Alt', 'filed', '2020-01-01', '2020-01-01')`, anna.Tenant)
	if ids := changed(); len(ids) != 1 {
		t.Errorf("an import dated back: %v", ids)
	}

	// Only the last change of each document is kept, and none of deleted ones.
	s.Exec(`update document_changes set changed_at = now() - interval '2 days' + random() * interval '1 hour'`)
	s.Exec(`insert into document_changes (document_id, changed_at) values (gen_random_uuid(), '2025-01-01')`)
	if err := (&module{app: s.App, now: time.Now}).cleanup(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n, want := dbtest.Get[int](s.Env, `select count(*) from document_changes`), dbtest.Get[int](s.Env, `select count(*) from documents`); n != want {
		t.Errorf("%d rows for %d documents", n, want)
	}
}
