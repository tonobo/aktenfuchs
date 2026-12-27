package ingest_test

import (
	"fmt"
	"io/fs"
	"strings"
	"sync"
	"testing"

	"aktenfuchs/internal/fakeai"
	"aktenfuchs/internal/model"
	"aktenfuchs/migrations"
)

// Documents that wait at the same time share a request. One that may not go out
// any more keeps back only itself.
func TestVectorsOfManyInOneRequest(t *testing.T) {
	t.Parallel()
	e := start(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	ids := []model.ID{}
	for i := range 6 {
		ids = append(ids, e.add(anna, fmt.Sprintf("Rechnung %d.pdf", i), textPDF(fmt.Sprintf("Rechnung Nummer %d ueber 12 EUR", i))).ID)
	}
	other := e.add(ben, "Brief.pdf", textPDF("Brief an Ben")).ID
	again := func(first func()) []fakeai.Request {
		t.Helper()
		e.fake.Reset()
		var once sync.Once
		e.fake.OnRequest(func(r fakeai.Request) {
			if strings.Contains(r.Path, "embeddings") {
				once.Do(first)
			}
		})
		e.Exec(`update chunks set embedding = null`)
		e.Exec(`insert into jobs (kind, tenant_id, document_id, payload) select 'embed', tenant_id, id, '{}' from documents where id = any ($1::uuid[])`, append(ids, other))
		e.WaitForJobs()
		if n := e.count(`select count(*) from jobs where kind = 'embed' and (state <> 'done' or last_error is not null)`); n != 0 {
			t.Errorf("%d jobs failed", n)
		}
		return e.fake.Requests("embeddings")
	}
	if n := len(again(func() {})); n != 2 { // one for each archive
		t.Errorf("%d requests", n)
	}
	if n := e.count(`select count(*) from chunks where embedding is null`); n != 0 {
		t.Errorf("%d passages without a vector", n)
	}
	// Closed while it is on its way.
	again(func() { e.policy(ids[3], model.AINone) })
	if n := e.count(`select count(*) from chunks where (embedding is null) <> (document_id = $1)`, ids[3]); n != 0 {
		t.Errorf("%d passages are wrong", n)
	}
}

// 0043 has documents read again whose amount is missing, and only those. What
// a person has written stays.
func TestAmountsAreReadAgain(t *testing.T) {
	t.Parallel()
	e := start(t)
	e.fake.Know(letter)
	anna := e.User("Anna")
	lost, plain := e.add(anna, "Rechnung.pdf", textPDF(letter)).ID, e.add(anna, "Brief.pdf", textPDF("Liebe Anna, bis bald.")).ID
	had := facts(e.get(anna, lost))["gross"]
	if had == "" {
		t.Fatal("the letter has no amount")
	}
	if status, code := e.As(anna).JSON("PATCH", "/documents/"+string(lost), map[string]any{"title": "Mein Titel"}, nil); status != 200 {
		t.Fatal(status, code)
	}
	e.Exec(`delete from facts where document_id = $1`, lost)
	e.Exec(`update document_ingest set auto = auto - 'facts' where document_id = $1`, lost)
	before := e.count(`select count(*) from jobs where kind = 'classify'`)
	sql, err := fs.ReadFile(migrations.Files, "0043_amounts.sql")
	if err != nil {
		t.Fatal(err)
	}
	for range 2 { // the second time there is nothing left to do
		e.Exec(string(sql))
		e.WaitForJobs()
	}
	if n := e.count(`select count(*) from jobs where kind = 'classify'`) - before; n != 1 {
		t.Errorf("%d documents are read again", n)
	}
	if d := e.get(anna, lost); facts(d)["gross"] != had || d.Title != "Mein Titel" {
		t.Errorf("%q %v", d.Title, facts(d))
	}
	if d := e.get(anna, plain); d.Processing != nil {
		t.Errorf("%+v", d.Processing)
	}
}

// 0049 has documents with an amount read again, to learn what it is. What people
// have said about it stays.
func TestAmountKinds(t *testing.T) {
	t.Parallel()
	e := start(t)
	anna := e.User("Anna")
	add := func(name, text string) model.ID { return e.add(anna, name+".pdf", textPDF(text)).ID }
	bill, offer, said, plain := add("rechnung", letter), add("angebot", "Angebot Nr. 7\n"+letter), add("auto", "Angebot Nr. 8\n"+letter), add("brief", "Liebe Anna, bis bald.")
	kinds := func() string {
		return facts(e.get(anna, bill))["amount_kind"] + " " + facts(e.get(anna, offer))["amount_kind"] + " " + facts(e.get(anna, said))["amount_kind"] + " " + facts(e.get(anna, plain))["amount_kind"]
	}
	if got := kinds(); got != "cost offer offer " {
		t.Errorf("new ones: %q", got)
	}
	e.Exec(`delete from facts where key = 'amount_kind' and document_id <> $1`, said)
	e.Exec(`update facts set value = 'financed', source = 'user' where key = 'amount_kind'`)
	e.Exec(`update document_ingest set auto = jsonb_set(auto, '{facts}', (auto->'facts') - 'amount_kind') where auto ? 'facts'`)
	before := e.count(`select count(*) from jobs where kind = 'classify'`)
	sql, err := fs.ReadFile(migrations.Files, "0049_amount_kinds.sql")
	if err != nil {
		t.Fatal(err)
	}
	for range 2 { // the second time there is nothing left to do
		e.Exec(string(sql))
		e.WaitForJobs()
	}
	if n := e.count(`select count(*) from jobs where kind = 'classify'`) - before; n != 2 {
		t.Errorf("%d documents are read again", n)
	}
	if got := kinds(); got != "cost offer financed " {
		t.Errorf("old ones: %q", got)
	}
}

// 0045 takes the warning from mails with an appointment, and only from these.
func TestAppointmentsAreNoProblem(t *testing.T) {
	t.Parallel()
	e := start(t)
	anna := e.User("Anna")
	const body = "Content-Type: text/plain; charset=utf-8\r\n\r\nIhre Buchung ist bestätigt.\r\n"
	e.mail(anna.Tenant, mixed(body, part("text/calendar", "Content-Disposition: attachment; filename=Termin.ics\r\n", []byte("BEGIN:VCALENDAR"))))
	id := e.named("Post.eml")
	if d := e.get(anna, id); problem(d) != "" {
		t.Errorf("a new one: %+v", d.Processing)
	}
	sql, err := fs.ReadFile(migrations.Files, "0045_appointments.sql")
	if err != nil {
		t.Fatal(err)
	}
	old := func(left string) {
		e.Exec(`update documents set processing_error = 'left_unsupported' where id = $1`, id)
		e.Exec(`update document_ingest set left_out = $2::jsonb where document_id = $1`, id, left)
		e.Exec(string(sql))
		e.WaitForJobs()
	}
	old(`[{"name": "Termin.ics", "reason": "unsupported"}, {"name": "Plan.dwg", "reason": "unsupported"}]`)
	if d := e.get(anna, id); problem(d) != "left_unsupported" {
		t.Errorf("with a plan: %+v", d.Processing)
	}
	old(`[{"name": "a.png", "reason": "picture"}, {"name": "Termin.ics", "reason": "unsupported"}]`)
	if d := e.get(anna, id); problem(d) != "" || e.count(`select count(*) from document_ingest where classified_at is not null and arrived_at is not null and left_out @> '[{"name": "Termin.ics", "reason": "calendar"}]'`) != 1 {
		t.Errorf("only an appointment: %s %+v", d.Status, d.Processing)
	}
}
