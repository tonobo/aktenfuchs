package duplicates_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/duplicates"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/modules"
)

type env struct {
	*apptest.Server
	t *testing.T
}

func start(t *testing.T) *env {
	t.Parallel()
	return &env{apptest.New(t, apptest.Options{Modules: []func(*app.App) error{modules.Register}, Jobs: true}), t}
}

type paper struct {
	ID      model.ID
	Only    []string
	Digital bool
}

type question struct {
	ID        model.ID
	Documents []paper
	Mixed     bool
}

// add stores a document that has been read.
func (e *env) add(tenant model.ID, title, source string, texts []string) model.ID {
	id := e.Document(tenant, title)
	e.Exec(`update documents set page_count = $2 where id = $1`, id, len(texts))
	for i, text := range texts {
		e.Exec(`insert into pages (document_id, n, text, source) values ($1, $2, $3, $4)`, id, i+1, text, source)
	}
	return id
}

// look lets the job run until it has seen everything.
func (e *env) look(tenant model.ID) {
	e.t.Helper()
	e.Exec(`insert into jobs (kind, tenant_id, dedupe_key) values ('duplicates.find', $1, 'all') on conflict do nothing`, tenant)
	e.Exec(`update jobs set run_at = now() where kind = 'duplicates.find' and state = 'queued'`)
	e.WaitForJobs()
}

func (e *env) open(who dbtest.Person) []question {
	e.t.Helper()
	return apptest.Get[struct{ Open []question }](e.As(who), "/duplicates").Open
}

func (e *env) post(who dbtest.Person, path string, in, out any) {
	e.t.Helper()
	if status, code := e.As(who).JSON("POST", path, in, out); status >= 300 {
		e.t.Fatal(path, status, code)
	}
}

func (e *env) merge(who dbtest.Person, main model.ID) {
	e.t.Helper()
	open := e.open(who)
	if len(open) != 1 {
		e.t.Fatalf("%+v", open)
	}
	e.post(who, "/duplicates/"+string(open[0].ID)+"/merge", map[string]any{"main": main}, nil)
}

func (e *env) get(who dbtest.Person, id model.ID) model.DocumentDetail {
	e.t.Helper()
	return apptest.Get[model.DocumentDetail](e.As(who), "/documents/"+string(id))
}

func TestABillThatCameTwice(t *testing.T) {
	e := start(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	scan := e.add(anna.Tenant, "Scan", "mistral_ocr", duplicates.Scanned(duplicates.Bill(1, 5)))
	pdf := e.add(anna.Tenant, "Anhang", "pdf_text", duplicates.Bill(1, 5))
	for month := range 5 {
		e.add(anna.Tenant, "Monat", "pdf_text", duplicates.Bill(1, month))
	}
	e.add(ben.Tenant, "bei Ben", "pdf_text", duplicates.Bill(1, 5))
	e.look(anna.Tenant)
	e.look(ben.Tenant)
	if len(e.open(ben)) != 0 {
		t.Error("a document of somebody else counts")
	}
	open := e.open(anna)
	if len(open) != 1 || open[0].Documents[0].ID != pdf || open[0].Documents[1].ID != scan || !open[0].Documents[0].Digital {
		t.Fatalf("%+v", open)
	}
	path := "/duplicates/" + string(open[0].ID)
	for _, p := range []string{"/merge", "/refuse"} {
		if status, _ := e.As(ben).JSON("POST", path+p, map[string]any{"main": pdf}, nil); status != http.StatusNotFound {
			t.Errorf("Ben, %s: %d", p, status)
		}
	}
	if status, _ := e.As(anna).JSON("POST", path+"/merge", map[string]any{"main": model.NewID()}, nil); status != http.StatusUnprocessableEntity {
		t.Errorf("another document as the main one: %d", status)
	}
	if tips := apptest.Get[json.RawMessage](e.As(anna), "/tips"); !strings.Contains(string(tips), model.TipDuplicatesFound) {
		t.Errorf("no tip: %s", tips)
	}

	e.merge(anna, scan) // the person may choose
	if n := len(e.open(anna)); n != 0 {
		t.Errorf("%d questions are left", n)
	}
	main, second := e.get(anna, scan), e.get(anna, pdf)
	if len(main.Duplicates) != 1 || main.Duplicates[0].ID != pdf || len(main.MadeOf) != 0 || second.DuplicateOf != scan || second.PartOf == nil {
		t.Errorf("%+v\n%+v", main.Duplicates, second.PartOf)
	}
	if status, code := e.As(anna).JSON("PATCH", "/documents/"+string(pdf), map[string]any{"title": "x"}, nil); status != http.StatusConflict {
		t.Error("the copy can be changed alone", status, code)
	}
	if status, _ := e.As(ben).JSON("POST", "/documents/"+string(pdf)+"/separate", nil, nil); status != http.StatusNotFound {
		t.Errorf("Ben separates: %d", status)
	}
	if status, _ := e.As(anna).JSON("POST", "/documents/"+string(scan)+"/separate", nil, nil); status != http.StatusConflict {
		t.Errorf("the main document is no copy: %d", status)
	}
	if status, _ := e.As(anna).JSON("POST", "/documents/"+string(scan)+"/apart", nil, nil); status != http.StatusConflict {
		t.Errorf("it is no stack either: %d", status)
	}

	e.post(anna, "/documents/"+string(pdf)+"/separate", nil, nil)
	if d := e.get(anna, pdf); d.Status == model.StatusPart || d.DuplicateOf != "" {
		t.Errorf("%+v", d.Document)
	}
	if open = e.open(anna); len(open) != 1 {
		t.Fatal("the question is not open again")
	}
	e.post(anna, "/duplicates/"+string(open[0].ID)+"/refuse", nil, nil)
	e.Exec(`delete from document_prints`)
	e.look(anna.Tenant)
	if open = e.open(anna); len(open) != 0 {
		t.Errorf("asked again: %+v", open)
	}
	dbtest.CheckIsolation(e.Env)
}

// state is all that a person can see or set around some documents.
func (e *env) state(ids ...model.ID) string {
	return dbtest.Get[string](e.Env, `select string_agg(concat_ws(' ', d.title, d.status, d.doc_date, d.correspondent_name, d.category_id, d.part_of, d.part_no, d.part_copy, d.part_closed, d.filed_at,
		(select string_agg(concat_ws('/', t.tag_id, t.state, t.confirmed_by_filing, t.source), ',' order by t.tag_id) from document_tags t where t.document_id = d.id), '|',
		(select string_agg(concat_ws('/', f.key, f.value, f.source), ',' order by f.key) from facts f where f.document_id = d.id), '|',
		(select string_agg(concat_ws('/', l.kind, l.url, l.target_document_id), ',' order by l.id) from links l where l.document_id = d.id), '|',
		(select string_agg(concat_ws('/', x.tenant_id, x.kind, x.date, x.note, x.done_at, x.derived), ',' order by x.tenant_id, x.kind, x.date, x.note) from deadlines x where x.document_id = d.id), '|',
		(select string_agg(concat_ws('/', c.tenant_id, c.category_id), ',' order by c.tenant_id) from document_categories c where c.document_id = d.id), '|',
		(select string_agg(concat_ws('/', g.target_tenant, g.permission), ',' order by g.target_tenant, g.permission) from document_grants g where g.document_id = d.id), '|',
		(select string_agg(concat_ws('/', s.kind, s.target_tenant, s.state), ',' order by s.kind, s.target_tenant) from document_suggestions s where s.document_id = d.id)), E'\n' order by d.id)
		from documents d where d.id = any ($1::uuid[])`, ids)
}

// Nothing gets lost, nobody sees more than before, and undo is exact.
func TestWhatTheMainDocumentIsGiven(t *testing.T) {
	e := start(t)
	anna, ben, cleo := e.User("Anna"), e.User("Ben"), e.User("Cleo")
	main := e.add(anna.Tenant, "Haupt", "pdf_text", duplicates.Bill(2, 5))
	second := e.add(anna.Tenant, "Zweites", "mistral_ocr", duplicates.Bill(2, 5))
	plain, family, both, guess, own := e.Tag(anna.Tenant, "Strom"), e.Tag(anna.Tenant, "Familie"), e.Tag(anna.Tenant, "Haus"), e.Tag(anna.Tenant, "Vielleicht"), e.Tag(ben.Tenant, "von Ben")
	for _, id := range []model.ID{main, second} {
		e.ShareDocument(anna.Tenant, id, ben.Tenant, "read")
	}
	e.Exec(`insert into shares (owner_tenant, tag_id, target_tenant) values ($1, $2, $3)`, anna.Tenant, family, cleo.Tenant)
	set := `insert into document_tags (tenant_id, document_id, tag_id, state) values ($1, $2, $3, $4)`
	for _, x := range []struct {
		tenant, doc, tag model.ID
		state            string
	}{{anna.Tenant, second, plain, "confirmed"}, {anna.Tenant, second, family, "confirmed"}, {anna.Tenant, second, both, "confirmed"}, {anna.Tenant, main, both, "suggested"},
		{anna.Tenant, second, guess, "suggested"}, {ben.Tenant, second, own, "confirmed"}} {
		e.Exec(set, x.tenant, x.doc, x.tag, x.state)
	}
	e.Exec(`insert into document_categories select tenant_id, $2, id from categories where tenant_id = $1 order by id limit 1`, ben.Tenant, second)
	e.Exec(`update documents set correspondent_name = 'Stadtwerke Fuchsbau', category_id = (select id from categories where tenant_id = $2 order by id limit 1), status = 'filed', filed_at = now() where id = $1`, second, anna.Tenant)
	e.Exec(`update documents set status = 'inbox' where id = $1`, main)
	e.Exec(`insert into facts (document_id, key, type, value, source) values ($1, 'gross', 'money', '10.00', 'user'), ($1, 'due_date', 'date', '2031-02-01', 'user'), ($2, 'gross', 'money', '10.00', 'ai')`, second, main)
	e.Exec(`insert into deadlines (tenant_id, document_id, kind, derived, date, done_at) values ($1, $2, 'due', true, '2031-02-01', now())`, anna.Tenant, second)
	e.Exec(`insert into deadlines (tenant_id, document_id, kind, date, note) values ($1, $3, 'reminder', '2031-01-01', 'anrufen'), ($2, $3, 'reminder', '2031-01-02', 'Ben fragt')`, anna.Tenant, ben.Tenant, second)
	e.Exec(`insert into links (document_id, kind, url) values ($1, 'url', 'https://example.org/a'), ($1, 'mail', 'https://example.org/mail')`, second)
	e.look(anna.Tenant)
	before := e.state(main, second)
	if q := e.open(anna); len(q) != 1 || !q[0].Mixed {
		t.Fatalf("%+v", q)
	}

	e.merge(anna, main)
	d := e.get(anna, main)
	names := func(tags []model.Tag) (out []string) {
		for _, x := range tags {
			out = append(out, x.Name)
		}
		return out
	}
	if got := names(d.Tags); !slices.Equal(got, []string{"Haus", "Strom"}) {
		t.Errorf("tags %v", got)
	}
	if got := names(d.SuggestedTags); !slices.Equal(got, []string{"Familie"}) {
		t.Errorf("suggested %v", got)
	}
	if d.Correspondent == nil || d.Category == nil || len(d.Links) != 1 || len(d.Facts) != 2 || d.Status != model.StatusInbox {
		t.Errorf("%+v", d)
	}
	if len(d.Suggestions) != 1 || d.Suggestions[0].TenantID != cleo.Tenant || d.Suggestions[0].Reason != model.ReasonDuplicate {
		t.Errorf("suggestions %+v", d.Suggestions)
	}
	if got := e.get(ben, main); !slices.Contains(names(got.Tags), "von Ben") || got.Category == nil {
		t.Errorf("Ben has lost his things: %+v %+v", got.Tags, got.Category)
	}
	if n := apptest.Get[model.Page[model.Document]](e.As(ben), "/documents").Total; n != 1 {
		t.Errorf("Ben sees %d documents", n)
	}
	if status, _ := e.As(cleo).JSON("GET", "/documents/"+string(main), nil, nil); status != http.StatusNotFound {
		t.Errorf("Cleo sees the main document now: %d", status)
	}
	if page := apptest.Get[model.Page[model.Document]](e.As(cleo), "/documents"); page.Total != 1 || page.Items[0].ID != second {
		t.Errorf("Cleo has lost hers: %+v", page)
	}
	if d := e.get(cleo, second); d.DuplicateOf != "" || d.PartOf != nil {
		t.Errorf("Cleo hears of a document that she does not see: %+v", d)
	}
	type list struct{ Items []model.Deadline }
	for _, x := range apptest.Get[list](e.As(anna), "/deadlines").Items {
		if x.DocumentID != main || x.Kind == "due" && !x.Done {
			t.Errorf("deadline %+v", x)
		}
	}

	e.post(anna, "/documents/"+string(second)+"/separate", nil, nil)
	if after := e.state(main, second); after != before {
		t.Errorf("before\n%s\nafter\n%s", before, after)
	}
}

// What people have done since the merge holds.
func TestChangesSinceTheMergeStay(t *testing.T) {
	e := start(t)
	anna := e.User("Anna")
	main := e.add(anna.Tenant, "Haupt", "pdf_text", duplicates.Bill(3, 5))
	second := e.add(anna.Tenant, "Zweites", "mistral_ocr", duplicates.Bill(3, 5))
	e.Exec(`insert into deadlines (tenant_id, document_id, kind, date, note) values ($1, $2, 'reminder', '2031-01-01', 'anrufen')`, anna.Tenant, second)
	e.Exec(`update documents set correspondent_name = 'Stadtwerke' where id = $1`, second)
	e.look(anna.Tenant)
	e.merge(anna, main)
	e.Exec(`update deadlines set done_at = now(), note = 'angerufen' where document_id = $1`, main)
	e.Exec(`update documents set correspondent_name = 'Wasserwerke' where id = $1`, main)
	e.post(anna, "/documents/"+string(second)+"/separate", nil, nil)
	if got := dbtest.Get[string](e.Env, `select string_agg(concat_ws(' ', document_id = $1, note, done_at is not null), ',') from deadlines`, second); got != "t angerufen t" {
		t.Errorf("reminders: %s", got)
	}
	if got := e.get(anna, main).Correspondent; got == nil || got.Name != "Wasserwerke" {
		t.Errorf("%+v", got)
	}
}

// The copy is in no list, search or sum.
func TestACopyIsShownOnce(t *testing.T) {
	e := start(t)
	anna := e.User("Anna")
	main := e.add(anna.Tenant, "Haupt", "pdf_text", duplicates.Bill(4, 5))
	second := e.add(anna.Tenant, "Zweitstück", "mistral_ocr", duplicates.Bill(4, 5))
	for _, id := range []model.ID{main, second} {
		e.Exec(`update documents set status = 'filed', filed_at = now(), doc_date = '2026-03-01' where id = $1`, id)
		e.Exec(`insert into chunks (document_id, tenant_id, idx, text) values ($1, $2, 0, 'Rechnung Zweitstück')`, id, anna.Tenant)
		e.Exec(`insert into facts (document_id, key, type, value, currency, source) values ($1, 'gross', 'money', '10.00', 'EUR', 'user')`, id)
	}
	e.look(anna.Tenant)
	e.merge(anna, main)
	for _, path := range []string{"/documents", "/documents?status=filed", "/documents?status=inbox", "/search?q=Zweitst%C3%BCck", "/search/quick?q=Zweit", "/deadlines", "/stats", "/stats/documents?list=largest",
		"/stats/documents?list=filed", "/stats/spending", "/tips", "/stacks", "/duplicates"} {
		if out := string(apptest.Get[json.RawMessage](e.As(anna), path)); strings.Contains(out, string(second)) {
			t.Errorf("%s shows the copy: %.300s", path, out)
		}
	}
	if n := dbtest.Get[int](e.Env, `select sum(n)::int from metrics_library`); n != 1 {
		t.Errorf("metrics count %d documents", n)
	}

	// Its trash is that of the main document, and deleting that keeps the copy.
	if status, code := e.As(anna).JSON("DELETE", "/documents/"+string(main), nil, nil); status >= 300 {
		t.Fatal(status, code)
	}
	if status, code := e.As(anna).JSON("DELETE", "/documents/"+string(main)+"?permanent=1", nil, nil); status >= 300 {
		t.Fatal(status, code)
	}
	if d := e.get(anna, second); d.Status != model.StatusTrashed || d.DuplicateOf != "" {
		t.Errorf("%+v", d.Document)
	}
	e.post(anna, "/documents/"+string(second)+"/restore", nil, nil)
	if d := e.get(anna, second); d.Status != model.StatusFiled {
		t.Errorf("%+v", d.Document)
	}
}

func TestThreeCopies(t *testing.T) {
	e := start(t)
	anna := e.User("Anna")
	var docs []model.ID
	for _, title := range []string{"a", "b", "c"} {
		docs = append(docs, e.add(anna.Tenant, title, "pdf_text", duplicates.Bill(5, 5)))
	}
	e.look(anna.Tenant)
	if n := len(e.open(anna)); n != 3 {
		t.Fatalf("%d questions", n)
	}
	before := e.state(docs...)
	merge := func(main, second model.ID) {
		t.Helper()
		for _, q := range e.open(anna) {
			if ids := []model.ID{q.Documents[0].ID, q.Documents[1].ID}; slices.Contains(ids, main) && slices.Contains(ids, second) {
				e.post(anna, "/duplicates/"+string(q.ID)+"/merge", map[string]any{"main": main}, nil)
				return
			}
		}
		t.Fatal("no such question")
	}
	merge(docs[0], docs[1])
	if n := len(e.open(anna)); n != 1 {
		t.Errorf("%d questions after the first", n)
	}
	merge(docs[2], docs[0]) // the main document of one becomes the copy of another
	if n := apptest.Get[model.Page[model.Document]](e.As(anna), "/documents").Total; n != 1 {
		t.Errorf("%d documents are shown", n)
	}
	e.post(anna, "/documents/"+string(docs[1])+"/separate", nil, nil)
	e.post(anna, "/documents/"+string(docs[0])+"/separate", nil, nil)
	if after := e.state(docs...); after != before {
		t.Errorf("before\n%s\nafter\n%s", before, after)
	}
	if n := len(e.open(anna)); n != 3 {
		t.Errorf("%d questions at the end", n)
	}
}

// What is offered, closed to the AI, on its way or changed is not asked about.
func TestWhatIsLeftAlone(t *testing.T) {
	e := start(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	a := e.add(anna.Tenant, "a", "pdf_text", duplicates.Bill(6, 5))
	b := e.add(anna.Tenant, "b", "pdf_text", duplicates.Bill(6, 5))
	e.look(anna.Tenant)
	open := e.open(anna)
	if len(open) != 1 {
		t.Fatalf("%+v", open)
	}
	for name, x := range map[string][2]string{
		"offered":   {`insert into handovers (document_id, title, from_tenant, to_tenant) select id, 'x', tenant_id, '` + string(ben.Tenant) + `' from documents where id = $1`, `delete from handovers where document_id = $1`},
		"closed":    {`update documents set ai_policy = 'none' where id = $1`, `update documents set ai_policy = 'standard' where id = $1`},
		"trashed":   {`update documents set trashed_from = status, status = 'trashed' where id = $1`, `update documents set status = trashed_from, trashed_from = null where id = $1`},
		"corrected": {`insert into facts (document_id, key, type, value, source) select id, 'gross', 'money', case when id = $1 then '1.00' else '2.00' end, 'user' from documents where tenant_id = '` + string(anna.Tenant) + `'`, `delete from facts where $1::uuid is not null`},
	} {
		e.Exec(x[0], b)
		if q := e.open(anna); len(q) != 0 {
			t.Errorf("%s: %+v", name, q)
		}
		if name != "corrected" { // that is no reason to forbid it
			if status, _ := e.As(anna).JSON("POST", "/duplicates/"+string(open[0].ID)+"/merge", map[string]any{"main": a}, nil); status != http.StatusConflict {
				t.Errorf("%s: merged with %d", name, status)
			}
		}
		e.Exec(x[1], b)
	}
}

// A main document takes its copies along, and a stack gives them back first.
func TestCopiesOfWhatMovesOrIsTakenApart(t *testing.T) {
	e := start(t)
	anna := e.User("Anna")
	firm := e.Tenant("business", "Firma")
	e.Member(firm, anna.ID, "admin", "active")
	a := e.add(anna.Tenant, "a", "pdf_text", duplicates.Bill(7, 5))
	b := e.add(anna.Tenant, "b", "pdf_text", duplicates.Bill(7, 5))
	e.look(anna.Tenant)
	e.merge(anna, a)
	e.post(anna, "/documents/"+string(a)+"/move", map[string]any{"tenantId": firm}, nil)
	if d := e.get(anna, b); d.TenantID != firm || d.DuplicateOf != a {
		t.Errorf("%+v", d.Document)
	}
	e.post(anna, "/documents/"+string(b)+"/separate", nil, nil)
	if d := e.get(anna, b); d.TenantID != firm || d.DuplicateOf != "" {
		t.Errorf("%+v", d.Document)
	}

	whole := e.add(anna.Tenant, "Stapel", "pdf_text", duplicates.Contract(3, 2))
	pdf := e.add(anna.Tenant, "PDF", "pdf_text", duplicates.Contract(3, 2))
	for i := range 2 {
		page := e.add(anna.Tenant, "Seite", "pdf_text", duplicates.Contract(3, 2)[i:i+1])
		e.Exec(`update documents set part_from = status, status = 'part', part_of = $2, part_no = $3 where id = $1`, page, whole, i+1)
	}
	e.look(anna.Tenant)
	open := slices.DeleteFunc(e.open(anna), func(q question) bool { return q.Documents[0].ID != whole && q.Documents[1].ID != whole })
	if len(open) != 1 {
		t.Fatalf("%+v", open)
	}
	e.post(anna, "/duplicates/"+string(open[0].ID)+"/merge", map[string]any{"main": whole}, nil)
	if d := e.get(anna, whole); len(d.MadeOf) != 2 || len(d.Duplicates) != 1 {
		t.Errorf("%+v %+v", d.MadeOf, d.Duplicates)
	}
	e.post(anna, "/documents/"+string(whole)+"/apart", nil, nil)
	if d := e.get(anna, pdf); d.Status == model.StatusTrashed || d.Status == model.StatusPart {
		t.Errorf("the copy went with the stack: %s", d.Status)
	}
}
