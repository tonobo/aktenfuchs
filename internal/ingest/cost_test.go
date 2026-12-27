package ingest_test

import (
	"testing"

	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/fakeai"
	"aktenfuchs/internal/model"
)

// rounds lets the job of a document run until it is dead, as time would.
func (e *env) rounds(doc model.ID, most int) (n int) {
	e.t.Helper()
	e.WaitForJobs()
	for ; n < most && e.count(`select count(*) from jobs where document_id = $1 and state = 'queued'`, doc) > 0; n++ {
		e.Exec(`update jobs set run_at = now() where state = 'queued' and document_id = $1`, doc)
		e.WaitForJobs()
	}
	return n
}

func (e *env) laterSweep(doc model.ID) {
	e.Exec(`update document_ingest set tried_at = now() - interval '2 days' where document_id = $1`, doc)
	e.sweep()
	e.WaitForJobs()
}

// Whatever is wrong with one document, it is paid for a few times and not for
// ever. After an outage of days it still goes on by itself.
func TestADocumentThatTheAICannotDo(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		failure     fakeai.Failure
		least, most int // requests
	}{
		"useless": {fakeai.Failure{Path: "chat", Garbage: true, Times: -1}, 4, 4},
		"cut":     {fakeai.Failure{Path: "chat", Cut: true, Times: -1}, 3 * 19, 3 * 20},
		"500":     {fakeai.Failure{Path: "chat", Status: 500, Times: -1}, 3 * 19, 3 * 20},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := start(t)
			anna := e.User("Anna")
			e.fake.Fail(tt.failure)
			d := e.add(anna, "Stromrechnung Musterhausen.pdf", textPDF(letter))
			for range 14 { // days
				e.rounds(d.ID, 40)
				e.laterSweep(d.ID)
			}
			sent := len(e.fake.Requests("chat"))
			e.laterSweep(d.ID)
			if n := len(e.fake.Requests("chat")); n != sent || sent > tt.most || sent < tt.least {
				t.Errorf("%d requests, then %d", sent, n)
			}
			if got := e.get(anna, d.ID); got.Status == model.StatusProcessing {
				t.Errorf("the document is stuck: %+v", got)
			}
			// A person may always try again.
			e.fake.Reset()
			if status, code := e.As(anna).JSON("POST", "/documents/"+string(d.ID)+"/reprocess", nil, nil); status >= 300 {
				t.Fatal(status, code)
			}
			e.rounds(d.ID, 40)
			if n := e.count(`select count(*) from document_ingest where document_id = $1 and classified_at is not null`, d.ID); n != 1 {
				t.Errorf("it does not work afterwards: %s", dbtest.Get[string](e.Env, `select (select string_agg(concat_ws(' ', kind, state, attempts, outages, last_error), '; ' order by created_at) from jobs) || (select concat_ws(' ', ' tries', tries, classify, classified_at, waits_for) from document_ingest where document_id = $1)`, d.ID))
			}
		})
	}
}

// Reading again costs whoever pays for the archive.
func TestWhoMayHaveItReadAgain(t *testing.T) {
	t.Parallel()
	e := start(t, configure(withMistral))
	e.fake.Know(letter)
	anna, ben := e.User("Anna"), e.User("Ben")
	shop := e.Tenant("business", "Laden")
	e.Member(shop, anna.ID, "admin", "active")
	e.Member(shop, ben.ID, "editor", "active")
	e.allow(ben, false)
	d := e.add(anna, "scan.pdf", scanned(t, letter, letter), "tenantId", string(shop))
	e.WaitForJobs()
	before := len(e.fake.Requests("ocr"))
	again := func(p dbtest.Person) string {
		_, code := e.As(p).JSON("POST", "/documents/"+string(d.ID)+"/reprocess", nil, nil)
		e.WaitForJobs()
		return code
	}
	if code := again(ben); code != "ai_not_allowed" || len(e.fake.Requests("ocr")) != before {
		t.Errorf("Ben: %q", code)
	}
	e.allow(ben, true)
	if code := again(ben); code != "" || len(e.fake.Requests("ocr")) != before+1 {
		t.Errorf("Ben with AI: %q", code)
	}
	e.allow(ben, false)
	e.allow(anna, false) // she administrates the archive
	if code := again(anna); code != "" {
		t.Errorf("Anna: %q", code)
	}
	e.policy(d.ID, model.AINone) // costs nothing
	if code := again(ben); code != "" {
		t.Errorf("without AI: %q", code)
	}
}
