package ingest_test

import (
	"net/http"
	"strings"
	"sync"
	"testing"

	"aktenfuchs/internal/fakeai"
	"aktenfuchs/internal/model"
)

const mailText = "Quastenflosser"

func (e *env) policy(id model.ID, p model.AIPolicy) {
	e.t.Helper()
	e.Exec(`update documents set ai_policy = $2 where id = $1`, id, string(p))
}

// vectors counts the passages with the text of the mail, and those with a vector.
func (e *env) vectors() (all, with int) {
	return e.count(`select count(*) from chunks where text like '%' || $1 || '%'`, mailText), e.count(`select count(*) from chunks where text like '%' || $1 || '%' and embedding is not null`, mailText)
}

// The text of a mail is on each of its attachments. If one of them is without
// AI, that text goes to nobody, whichever way the documents came.
func TestOneAttachmentWithoutAIClosesTheMail(t *testing.T) {
	t.Parallel()
	bill, report := textPDF("Rechnung ueber 12 EUR"), textPDF("Befund vom Arzt, vertraulich")
	for name, arrive := range map[string]func(t *testing.T, e *env, tenant model.ID){
		"switched while they wait": func(t *testing.T, e *env, tenant model.ID) {
			e.mail(tenant, letterWith("m1", "Diagnose "+mailText+".", attached(t, "Rechnung.pdf", bill), attached(t, "Befund.pdf", report)))
			e.policy(e.named("Befund.pdf"), model.AINone)
		},
		"known before": func(t *testing.T, e *env, tenant model.ID) {
			e.mail(tenant, letterWith("m0", "Vorab.", attached(t, "Befund.pdf", report)))
			e.policy(e.named("Befund.pdf"), model.AINone)
			e.mail(tenant, letterWith("m1", "Diagnose "+mailText+".", attached(t, "Rechnung.pdf", bill), attached(t, "Befund.pdf", report)))
		},
		"without a Message-ID": func(t *testing.T, e *env, tenant model.ID) {
			raw := mixed("Content-Type: text/plain\r\n\r\nDiagnose "+mailText+".\r\n", attached(t, "Rechnung.pdf", bill), attached(t, "Befund.pdf", report))
			e.mail(tenant, raw)
			e.policy(e.named("Befund.pdf"), model.AINone)
		},
		"a mail in a mail": func(t *testing.T, e *env, tenant model.ID) {
			inner := letterWith("m2", "Anbei.", attached(t, "Befund.pdf", report))
			e.mail(tenant, letterWith("m1", "Diagnose "+mailText+".", attached(t, "Rechnung.pdf", bill), attached(t, "Innen.eml", inner)))
			e.policy(e.named("Befund.pdf"), model.AINone)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := start(t)
			anna := e.User("Anna")
			e.allow(anna, false) // so that nothing goes out before
			arrive(t, e, anna.Tenant)
			if all, _ := e.vectors(); all == 0 || e.fake.Saw(mailText) {
				t.Fatalf("setup: %d passages", all)
			}
			e.allow(anna, true)
			e.resume()
			e.sweep()
			e.WaitForJobs()
			if !e.fake.Saw("ueber 12") {
				t.Error("the other attachment may still go")
			}
			for _, secret := range []string{mailText, "Betrifft", "vertraulich"} {
				if e.fake.Saw(secret) {
					t.Errorf("%q went out", secret)
				}
			}
			if _, with := e.vectors(); with != 0 {
				t.Errorf("%d vectors of the mail", with)
			}
			if n := e.count(`select count(*) from documents where processing_error is not null`); n != 0 {
				t.Errorf("%d documents have a problem", n)
			}
			// Nothing is left to do, however often one looks.
			e.fake.Reset()
			e.Exec(`update document_ingest set tried_at = null`)
			e.sweep()
			e.WaitForJobs()
			if n := len(e.fake.Requests("")); n != 0 {
				t.Errorf("%d requests for what is closed", n)
			}
		})
	}
}

func TestClosingAMailLaterAndOpeningItAgain(t *testing.T) {
	t.Parallel()
	e := start(t)
	anna := e.User("Anna")
	e.mail(anna.Tenant, letterWith("m1", "Diagnose "+mailText+".", attached(t, "Rechnung.pdf", textPDF("Rechnung ueber 12 EUR")), attached(t, "Befund.pdf", textPDF("Befund vom Arzt"))))
	bill, report := e.named("Rechnung.pdf"), e.named("Befund.pdf")
	if all, with := e.vectors(); all != 2 || with != 2 {
		t.Fatalf("setup: %d of %d vectors", with, all)
	}
	change := func(id model.ID, path string, body map[string]any) {
		t.Helper()
		method := "PATCH"
		if path != "" {
			method = "POST"
		}
		if status, code := e.As(anna).JSON(method, "/documents/"+string(id)+path, body, nil); status != http.StatusOK {
			t.Fatal(status, code)
		}
		e.WaitForJobs()
	}
	change(report, "", map[string]any{"aiPolicy": "none"})
	if _, with := e.vectors(); with != 0 {
		t.Errorf("%d vectors of the mail are left", with)
	}
	if n := e.count(`select count(*) from chunks where document_id = $1 and embedding is not null`, bill); n == 0 {
		t.Error("the bill has lost its own vectors")
	}
	e.fake.Reset()
	change(bill, "/reprocess", map[string]any{"ocr": true})
	if !e.fake.Saw("ueber 12") || e.fake.Saw(mailText) || e.fake.Saw("Betrifft") {
		t.Error("read again: the bill has to go, the mail and its subject not")
	}
	// Parts of the bill came with that mail, too.
	var parts ids
	if status, code := e.As(anna).JSON("POST", "/documents/merge", ids{[]model.ID{bill, e.add(anna, "x.pdf", textPDF("Noch ein Blatt")).ID}}, &parts); status != http.StatusOK {
		t.Fatal(status, code)
	}
	e.WaitForJobs()
	if e.fake.Saw(mailText) || e.fake.Saw("Betrifft") {
		t.Error("the mail went out with a document made of the bill")
	}
	change(report, "", map[string]any{"aiPolicy": "standard"})
	// The bill is a part now: the search finds the stack. It gets its own back
	// when it stands alone again.
	for _, want := range []int{2, 3} {
		e.Exec(`update document_ingest set tried_at = null, tries = 0`)
		e.sweep()
		e.WaitForJobs()
		if all, with := e.vectors(); all != 3 || with != want {
			t.Errorf("open again: %d of %d vectors, want %d", with, all, want)
		}
		if want == 2 {
			change(parts.IDs[0], "/apart", nil)
		}
	}
}

// The mail is kept, because a part of it is locked. What is found in it later
// closes the mail as well.
func TestAPartThatIsUnlockedClosesTheMail(t *testing.T) {
	t.Parallel()
	e := start(t)
	anna := e.User("Anna")
	raw := packed(t, "zipcrypt", "geheim", map[string][]byte{"Lohn.pdf": textPDF("Lohn fuer Maerz")})
	e.mail(anna.Tenant, letterWith("m1", "Diagnose "+mailText+".", attached(t, "Januar.zip", raw)))
	mail := e.named("Post.eml")
	if _, with := e.vectors(); with == 0 {
		t.Fatal("setup: no vectors")
	}
	if _, status, code := e.unlock(anna, mail, "geheim", false); status != http.StatusOK {
		t.Fatal(status, code)
	}
	e.WaitForJobs()
	pay := e.named("Lohn.pdf")
	if status, code := e.As(anna).JSON("PATCH", "/documents/"+string(pay), map[string]any{"aiPolicy": "none"}, nil); status != http.StatusOK {
		t.Fatal(status, code)
	}
	if _, with := e.vectors(); with != 0 {
		t.Errorf("%d vectors of the mail are left", with)
	}
	e.fake.Reset()
	if status, code := e.As(anna).JSON("POST", "/documents/"+string(mail)+"/reprocess", map[string]any{"ocr": true}, nil); status != http.StatusOK {
		t.Fatal(status, code)
	}
	e.WaitForJobs()
	if n := len(e.fake.Requests("")); n != 0 {
		t.Errorf("%d requests about the mail", n)
	}
	if got := e.get(anna, mail); got.AIPolicy != model.AIStandard {
		t.Error("nobody has switched the mail itself")
	}
}

// The mail is closed while its text is on the way to the AI. The job stores what
// may have a vector, does not fail, and asks only once.
func TestClosingAMailDuringItsVectors(t *testing.T) {
	t.Parallel()
	e := start(t)
	anna := e.User("Anna")
	e.mail(anna.Tenant, letterWith("m1", "Diagnose "+mailText+".", attached(t, "Rechnung.pdf", textPDF("Rechnung ueber 12 EUR")), attached(t, "Befund.pdf", textPDF("Befund vom Arzt"))))
	bill, report := e.named("Rechnung.pdf"), e.named("Befund.pdf")
	e.Exec(`update chunks set embedding = null where document_id = $1`, bill)
	e.fake.Reset()
	var once sync.Once
	e.fake.OnRequest(func(r fakeai.Request) {
		if strings.Contains(r.Path, "embeddings") {
			once.Do(func() { e.policy(report, model.AINone) })
		}
	})
	e.Exec(`insert into jobs (kind, tenant_id, document_id, payload) values ('embed', $1, $2, '{}')`, anna.Tenant, bill)
	e.WaitForJobs()
	if n := len(e.fake.Requests("embeddings")); n != 1 {
		t.Errorf("%d requests", n)
	}
	if n := e.count(`select count(*) from chunks where document_id = $1 and (embedding is null) <> owner_only`, bill); n != 0 {
		t.Errorf("%d passages are wrong", n)
	}
	if n := e.count(`select count(*) from jobs where document_id = $1 and (last_error is not null or attempts > 1)`, bill); n != 0 {
		t.Error("the job has failed")
	}
}
