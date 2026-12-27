package ingest_test

import (
	"net/http"
	"strings"
	"testing"

	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
)

type found struct {
	Open []struct {
		ID        model.ID
		Documents []struct{ ID model.ID }
		Missing   []int
	}
	Joined []struct{ Document struct{ ID model.ID } }
}

// look lets the time pass that new documents get, and the job run.
func (e *env) look() {
	e.t.Helper()
	e.WaitForJobs()
	e.Exec(`update jobs set run_at = now() where kind = 'stacks.find' and state = 'queued'`)
	e.WaitForJobs()
}

func TestLoosePagesAreJoined(t *testing.T) {
	e := start(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	add := func(name, text string) model.ID { return e.add(anna, name, textPDF(text)).ID }
	second := add("scan1.pdf", "Vertrag V-2210-771 Fortsetzung. Seite 2 von 2")
	first := add("scan2.pdf", "Vertrag V-2210-771 Anfang. Seite 1 von 2")
	c, d := add("foto3.pdf", "Vertrag V-9900-123 Anfang. Seite 1 von 3"), add("foto4.pdf", "Vertrag V-9900-123 weiter. Seite 2 von 3")
	add("allein.pdf", "Ein einzelnes Blatt")
	list := func(who dbtest.Person) (f found) {
		t.Helper()
		if status, code := e.As(who).JSON("GET", "/stacks", nil, &f); status != http.StatusOK {
			t.Fatal(status, code)
		}
		return f
	}
	if f := list(anna); len(f.Open)+len(f.Joined) != 0 {
		t.Errorf("joined before the scanner was done: %+v", f)
	}
	e.look()
	f := list(anna)
	if len(f.Joined) != 1 || len(f.Open) != 1 {
		t.Fatalf("%+v", f)
	}
	whole := e.get(anna, f.Joined[0].Document.ID)
	if len(whole.MadeOf) != 2 || whole.MadeOf[0].ID != first || whole.MadeOf[1].ID != second {
		t.Errorf("made of %+v", whole.MadeOf)
	}
	if o := f.Open[0]; len(o.Documents) != 2 || o.Documents[0].ID != c || o.Documents[1].ID != d || len(o.Missing) != 1 || o.Missing[0] != 3 {
		t.Errorf("to ask about: %+v", o)
	}
	path := "/stacks/" + string(f.Open[0].ID)
	if g := list(ben); len(g.Open)+len(g.Joined) != 0 {
		t.Errorf("ben sees %+v", g)
	}
	if status, _ := e.As(ben).JSON("POST", path+"/refuse", nil, nil); status != http.StatusNotFound {
		t.Errorf("ben refuses: %d", status)
	}

	// What was taken apart or refused is not joined again.
	if status, code := e.As(anna).JSON("POST", "/documents/"+string(whole.ID)+"/apart", nil, nil); status != http.StatusOK {
		t.Fatal(status, code)
	}
	if status, code := e.As(anna).JSON("POST", path+"/refuse", nil, nil); status != http.StatusNoContent {
		t.Fatal(status, code)
	}
	add("noch eins.pdf", "Noch ein Blatt")
	e.look()
	if f := list(anna); len(f.Open)+len(f.Joined) != 0 {
		t.Errorf("again: %+v", f)
	}
	dbtest.CheckIsolation(e.Env)
}

// A page is left out, and does not come back as a question.
func TestAProposalIsChanged(t *testing.T) {
	e := start(t)
	anna := e.User("Anna")
	var docs []model.ID
	for i, text := range []string{"Vertrag V-9900-123 Seite 1 von 4", "Vertrag V-9900-123 Seite 2 von 4", "Vertrag V-9900-123 Seite 3 von 4"} {
		docs = append(docs, e.add(anna, []string{"a.pdf", "b.pdf", "c.pdf"}[i], textPDF(text)).ID)
	}
	e.look()
	var f found
	e.As(anna).JSON("GET", "/stacks", nil, &f)
	if len(f.Open) != 1 || len(f.Open[0].Documents) != 3 {
		t.Fatalf("%+v", f)
	}
	path := "/stacks/" + string(f.Open[0].ID) + "/join"
	other := e.add(anna, "x.pdf", textPDF("Etwas anderes")).ID
	if status, _ := e.As(anna).JSON("POST", path, ids{[]model.ID{docs[0], other}}, nil); status != http.StatusUnprocessableEntity {
		t.Errorf("with something else: %d", status)
	}
	var out struct{ ID model.ID }
	if status, code := e.As(anna).JSON("POST", path, ids{[]model.ID{docs[1], docs[0]}}, &out); status != http.StatusOK {
		t.Fatal(status, code)
	}
	if d := e.get(anna, out.ID); len(d.MadeOf) != 2 || d.MadeOf[0].ID != docs[1] {
		t.Errorf("made of %+v", d.MadeOf)
	}
	e.look()
	f = found{}
	e.As(anna).JSON("GET", "/stacks", nil, &f)
	if len(f.Open)+len(f.Joined) != 0 {
		t.Errorf("asked again: %+v", f)
	}
}

// Joining closes all parts to the AI if one is. That is not done without asking.
func TestClosedAndOpenPagesAreOnlyProposed(t *testing.T) {
	e := start(t)
	anna := e.User("Anna")
	a := e.add(anna, "a.pdf", textPDF("Vertrag V-9900-123 Seite 1 von 2")).ID
	e.add(anna, "b.pdf", textPDF("Vertrag V-9900-123 Seite 2 von 2"))
	e.As(anna).JSON("PATCH", "/documents/"+string(a), map[string]any{"aiPolicy": "none"}, nil)
	e.look()
	if got := dbtest.Get[string](e.Env, `select coalesce(string_agg(state, ' '), '') from stack_proposals`); strings.TrimSpace(got) != "open" {
		t.Errorf("%q", got)
	}
}

func (e *env) stacks(who dbtest.Person) (f found) {
	e.t.Helper()
	if status, code := e.As(who).JSON("GET", "/stacks", nil, &f); status != http.StatusOK {
		e.t.Fatal(status, code)
	}
	return f
}

// two is a clear stack of two pages.
func (e *env) two(who dbtest.Person) []model.ID {
	e.t.Helper()
	return []model.ID{
		e.add(who, "a.pdf", textPDF("Vertrag V-9900-123 Seite 1 von 2")).ID,
		e.add(who, "b.pdf", textPDF("Vertrag V-9900-123 Seite 2 von 2")).ID,
	}
}

func TestARefusalStaysWithTheDocuments(t *testing.T) {
	e := start(t)
	anna := e.User("Anna")
	firm := e.Tenant("business", "Firma")
	e.Member(firm, anna.ID, "admin", "active")
	docs := e.two(anna)
	e.look()
	f := e.stacks(anna)
	if len(f.Joined) != 1 {
		t.Fatalf("%+v", f)
	}
	if status, code := e.As(anna).JSON("POST", "/documents/"+string(f.Joined[0].Document.ID)+"/apart", nil, nil); status != http.StatusOK {
		t.Fatal(status, code)
	}
	for _, id := range docs {
		if status, code := e.As(anna).JSON("POST", "/documents/"+string(id)+"/move", map[string]any{"tenantId": firm}, nil); status != http.StatusOK {
			t.Fatal(status, code)
		}
	}
	e.Exec(`insert into jobs (kind, tenant_id, dedupe_key) values ('stacks.find', $1, 'all') on conflict do nothing`, firm)
	e.look()
	if f := e.stacks(anna); len(f.Open)+len(f.Joined) != 0 {
		t.Errorf("after the move: %+v", f)
	}
}

func TestFiledPagesStayFiled(t *testing.T) {
	e := start(t)
	anna := e.User("Anna")
	for _, id := range e.two(anna) {
		if status, code := e.As(anna).JSON("POST", "/documents/"+string(id)+"/file", nil, nil); status != http.StatusOK {
			t.Fatal(status, code)
		}
	}
	e.look()
	f := e.stacks(anna)
	if len(f.Joined) != 1 {
		t.Fatalf("%+v", f)
	}
	if d := e.get(anna, f.Joined[0].Document.ID); d.Status != model.StatusFiled {
		t.Errorf("the stack is %s", d.Status)
	}
}

// Who may change one page only would lose that. A person has to say so.
func TestPagesSharedDifferentlyAreOnlyProposed(t *testing.T) {
	e := start(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	docs := e.two(anna)
	if status, code := e.As(anna).JSON("POST", "/shares", map[string]any{"subject": "document", "subjectId": docs[0], "targetTenantId": ben.Tenant, "permission": "edit"}, nil); status >= 300 {
		t.Fatal(status, code)
	}
	e.look()
	if f := e.stacks(anna); len(f.Open) != 1 || len(f.Joined) != 0 {
		t.Errorf("%+v", f)
	}
}

// One damaged file does not stop the search for the others.
func TestADamagedPageStopsNoOthers(t *testing.T) {
	e := start(t)
	anna := e.User("Anna")
	broken := e.two(anna)
	e.add(anna, "x.pdf", textPDF("Vertrag V-1111-555 Seite 1 von 2"))
	e.add(anna, "y.pdf", textPDF("Vertrag V-1111-555 Seite 2 von 2"))
	e.add(anna, "z.pdf", textPDF("Vertrag V-2222-777 Seite 1 von 3"))
	e.add(anna, "q.pdf", textPDF("Vertrag V-2222-777 Seite 2 von 3"))
	e.Exec(`delete from blob_chunks where sha256 in (select sha256 from document_files where document_id = $1)`, broken[1])
	e.look()
	if f := e.stacks(anna); len(f.Joined) != 1 || len(f.Open) != 1 {
		t.Errorf("%+v", f)
	}
}

func TestSplitPagesStaySplit(t *testing.T) {
	e := start(t)
	anna := e.User("Anna")
	docs := e.two(anna)
	var made ids
	if status, code := e.As(anna).JSON("POST", "/documents/merge", ids{docs}, &made); status != http.StatusOK {
		t.Fatal(status, code)
	}
	e.WaitForJobs()
	if status, code := e.As(anna).JSON("POST", "/documents/"+string(made.IDs[0])+"/split", map[string]any{"ranges": [][2]int{{1, 1}, {2, 2}}}, nil); status != http.StatusOK {
		t.Fatal(status, code)
	}
	e.look()
	if f := e.stacks(anna); len(f.Open)+len(f.Joined) != 0 {
		t.Errorf("%+v", f)
	}
}

// What comes back page by page is not yet put into its stack.
func TestPartsOfARestoreAreLeftAlone(t *testing.T) {
	e := start(t)
	anna := e.User("Anna")
	docs := e.two(anna)
	e.WaitForJobs()
	e.Exec(`insert into audit_log (tenant_id, document_id, action) select tenant_id, id, 'joined' from documents where id = any ($1::uuid[])`, docs)
	e.look()
	if f := e.stacks(anna); len(f.Open)+len(f.Joined) != 0 {
		t.Errorf("%+v", f)
	}
}

// With one document less, the same refusal does not forbid what is left.
func TestARefusalDoesNotShrink(t *testing.T) {
	e := start(t)
	anna := e.User("Anna")
	docs := e.two(anna)
	recipe := e.add(anna, "rezept.pdf", textPDF("Ein Rezept")).ID
	var made ids
	if status, code := e.As(anna).JSON("POST", "/documents/merge", ids{append(docs, recipe)}, &made); status != http.StatusOK {
		t.Fatal(status, code)
	}
	e.WaitForJobs()
	if status, code := e.As(anna).JSON("POST", "/documents/"+string(made.IDs[0])+"/apart", nil, nil); status != http.StatusOK {
		t.Fatal(status, code)
	}
	e.WaitForJobs()
	e.Exec(`delete from documents where id = $1`, recipe)
	e.look()
	if f := e.stacks(anna); len(f.Open) != 1 || len(f.Joined) != 0 {
		t.Errorf("the right pair is not asked about: %+v", f)
	}
}

// Whoever leaves a page out and takes the rest apart is not asked the same again.
func TestALeftOutPageIsNotAskedAboutAgain(t *testing.T) {
	e := start(t)
	anna := e.User("Anna")
	for i, name := range []string{"a.pdf", "b.pdf", "c.pdf"} {
		e.add(anna, name, textPDF("Vertrag V-9900-123 Seite "+string(rune('1'+i))+" von 4"))
	}
	e.look()
	f := e.stacks(anna)
	if len(f.Open) != 1 || len(f.Open[0].Documents) != 3 {
		t.Fatalf("%+v", f)
	}
	var out struct{ ID model.ID }
	d := f.Open[0].Documents
	if status, code := e.As(anna).JSON("POST", "/stacks/"+string(f.Open[0].ID)+"/join", ids{[]model.ID{d[0].ID, d[1].ID}}, &out); status != http.StatusOK {
		t.Fatal(status, code)
	}
	e.WaitForJobs()
	if status, code := e.As(anna).JSON("POST", "/documents/"+string(out.ID)+"/apart", nil, nil); status != http.StatusOK {
		t.Fatal(status, code)
	}
	e.look()
	if f := e.stacks(anna); len(f.Open)+len(f.Joined) != 0 {
		t.Errorf("%+v", f)
	}
}

func TestTheSamePageTwiceInASplit(t *testing.T) {
	e := start(t)
	anna := e.User("Anna")
	var made ids
	if status, code := e.As(anna).JSON("POST", "/documents/merge", ids{e.two(anna)}, &made); status != http.StatusOK {
		t.Fatal(status, code)
	}
	e.WaitForJobs()
	if status, code := e.As(anna).JSON("POST", "/documents/"+string(made.IDs[0])+"/split", map[string]any{"ranges": [][2]int{{1, 1}, {1, 1}}}, nil); status != http.StatusOK {
		t.Error(status, code)
	}
}

// Filed is filed, whatever becomes of the question to the AI, but only once.
func TestFiledPagesStayFiledWithoutAnAnswer(t *testing.T) {
	e := start(t)
	anna := e.User("Anna")
	for _, id := range e.two(anna) {
		e.As(anna).JSON("POST", "/documents/"+string(id)+"/file", nil, nil)
	}
	e.Exec(`update ai_settings set total_cap = 0`)
	e.look()
	f := e.stacks(anna)
	if len(f.Joined) != 1 {
		t.Fatalf("%+v", f)
	}
	if got := dbtest.Get[string](e.Env, `select concat_ws(' ', d.status, i.file_after, d.processing_error) from documents d join document_ingest i on i.document_id = d.id where d.id = $1`,
		f.Joined[0].Document.ID); got != "filed f ai_cap" {
		t.Error(got)
	}
}
