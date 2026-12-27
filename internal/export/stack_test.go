package export

import (
	"slices"
	"strings"
	"testing"
	"time"

	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/export/names"
	"aktenfuchs/internal/model"
)

// A document that was joined from others is that again after a restore, unless
// somebody has taken it apart there.
func TestStacksComeBack(t *testing.T) {
	t.Parallel()
	s := start(t, nil, false)
	anna := s.User("Anna")
	var ids []model.ID
	for i, title := range []string{"Blatt zwei", "Blatt eins", "Der ganze Brief", "Weg", "Teil von Weg"} {
		id := s.Document(anna.Tenant, title)
		addFile(t, s, anna.Tenant, id, "original", title+".pdf", pdf, 1, random(100, uint64(20+i)))
		ids = append(ids, id)
	}
	const join = `update documents set part_from = status, status = 'part', part_of = $2, part_no = $3 where id = $1`
	s.Exec(join, ids[1], ids[2], 1)
	s.Exec(join, ids[0], ids[2], 2)
	s.Exec(join, ids[4], ids[3], 1)
	s.Exec(`update documents set status = 'trashed', trashed_at = now() where id = $1`, ids[3])
	s.Exec(`update documents set ai_policy = 'none', part_closed = part_of is not null where id = any ($1::uuid[])`, ids[:3])
	s.Exec(`insert into stack_refusals (refusal, document_id, size) select x.r, unnest($1::uuid[]), 2 from (select gen_random_uuid() as r) x`, ids[:2])
	dir := mustExport(t, s, "--tenant", "Anna")
	found := false
	for name, b := range tree(t, dir) {
		found = found || !strings.HasSuffix(name, metadataName) && strings.Contains(string(b), "Blatt eins (Teil 1 von „Der ganze Brief“)")
	}
	if !found {
		t.Error("the index does not say that a document is a part")
	}

	other := start(t, nil, false)
	clara := other.User("Clara")
	back := func(want string) {
		t.Helper()
		if out, _, err := runCLI(t, other, restore, "--tenant", "Clara", dir); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		if got := dbtest.Get[string](other.Env, `select string_agg(concat_ws(' ', d.title, d.status, d.part_no, w.title), ', ' order by d.title) from documents d left join documents w on w.id = d.part_of where d.tenant_id = $1`, clara.Tenant); got != want {
			t.Errorf("got  %s\nwant %s", got, want)
		}
	}
	const joined = "Blatt eins part 1 Der ganze Brief, Blatt zwei part 2 Der ganze Brief, Der ganze Brief filed"
	back(joined)
	if n := dbtest.Get[int](other.Env, `select count(*) from stack_refusals group by refusal`); n != 2 {
		t.Errorf("the refusal came back for %d of 2 documents", n)
	}
	if n := dbtest.Get[int](other.Env, `select count(*) from documents where part_closed and ai_policy = 'none'`); n != 2 {
		t.Errorf("%d of 2 parts are closed with their stack", n)
	}
	other.Exec(`update documents set status = part_from, part_of = null, part_no = null, part_from = null, part_closed = false where part_of is not null`) // the first run had stopped before the end
	back(joined)
	other.Exec(`insert into audit_log (tenant_id, document_id, action) select tenant_id, id, 'apart' from documents where part_of is not null`)
	other.Exec(`update documents set status = part_from, part_of = null, part_no = null, part_from = null, part_closed = false where part_of is not null`)
	back("Blatt eins filed, Blatt zwei filed, Der ganze Brief filed")
}

// What is left out with a stack in the trash comes with it afterwards.
func TestPartsAreExportedWhenTheirStackIsBack(t *testing.T) {
	s := start(t, nil, false)
	anna := s.User("Anna")
	whole, part := s.Document(anna.Tenant, "Ganzes"), s.Document(anna.Tenant, "Teil")
	s.Exec(`update documents set part_from = status, status = 'part', part_of = $2, part_no = 1 where id = $1`, part, whole)
	s.Exec(`update documents set trashed_from = status, status = 'trashed', trashed_at = now() where id = $1`, whole)
	s.Exec(`update document_changes set changed_at = now() - interval '2 days'`)
	s.Exec(`update documents set status = 'filed', trashed_from = null, trashed_at = null where id = $1`, whole)
	hs, err := (&loader{db: s.App.DB, tenant: anna.Tenant}).heads(s.AsTenant(anna.Tenant), time.Now().Add(-24*time.Hour), names.New(names.Normal))
	if err != nil {
		t.Fatal(err)
	}
	if hs = slices.DeleteFunc(hs, func(h head) bool { return !h.changed }); len(hs) != 2 {
		t.Errorf("%d of 2 documents", len(hs))
	}
}

// A duplicate stands behind its document again, and a pair that somebody wants
// to keep is not asked about again.
func TestDuplicatesComeBack(t *testing.T) {
	t.Parallel()
	s := start(t, nil, false)
	anna := s.User("Anna")
	var ids []model.ID
	for i, title := range []string{"Rechnung", "Scan der Rechnung", "Vertrag", "Vertrag, anderer"} {
		id := s.Document(anna.Tenant, title)
		addFile(t, s, anna.Tenant, id, "original", title+".pdf", pdf, 1, random(100, uint64(30+i)))
		ids = append(ids, id)
	}
	s.Exec(`update documents set part_from = status, status = 'part', part_of = $2, part_no = 1, part_copy = true where id = $1`, ids[1], ids[0])
	s.Exec(`insert into duplicate_refusals (refusal, document_id) select x.r, unnest($1::uuid[]) from (select gen_random_uuid() as r) x`, ids[2:])
	dir := mustExport(t, s, "--tenant", "Anna")

	other := start(t, nil, false)
	clara := other.User("Clara")
	back := func(want string) {
		t.Helper()
		if out, _, err := runCLI(t, other, restore, "--tenant", "Clara", dir); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		if got := dbtest.Get[string](other.Env, `select concat_ws(' ', d.status, d.part_copy, w.title) from documents d left join documents w on w.id = d.part_of where d.tenant_id = $1 and d.title = 'Scan der Rechnung'`, clara.Tenant); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	back("part t Rechnung")
	if n := dbtest.Get[int](other.Env, `select count(*) from duplicate_refusals group by refusal`); n != 2 {
		t.Errorf("the refusal came back for %d of 2 documents", n)
	}
	other.Exec(`insert into audit_log (tenant_id, document_id, action) select tenant_id, id, 'no_duplicate' from documents where part_of is not null`)
	other.Exec(`update documents set status = part_from, part_of = null, part_no = null, part_from = null, part_copy = false where part_of is not null`)
	back("filed f")
}
