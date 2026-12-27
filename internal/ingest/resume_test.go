package ingest_test

import (
	"bytes"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"aktenfuchs/internal/channels/feed"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/fakeai"
	"aktenfuchs/internal/ingest"
	"aktenfuchs/internal/model"
)

func (e *env) resume() {
	e.t.Helper()
	if err := ingest.Resume(e.t.Context(), e.App); err != nil {
		e.t.Fatal(err)
	}
	e.WaitForJobs()
}

func (e *env) allow(p dbtest.Person, allowed bool) {
	e.Exec(`update users set ai_allowed = $2 where id = $1`, p.ID, allowed)
}

func withMistral(c *config.Config) { c.OCRProvider = config.OCRMistral }

// aiUntil is for somebody who may use AI because of a group, for some days more.
func (e *env) aiUntil(p dbtest.Person, days int) {
	e.t.Helper()
	e.Exec(`insert into user_identities (issuer, subject, user_id) values ('test', 'x', $1) on conflict do nothing`, p.ID)
	e.Exec(`update users set ai_until = now() + make_interval(days => $2) where id = $1`, p.ID, days)
}

// waits checks a document that was taken in while AI may not be used.
func (e *env) waits(p dbtest.Person, id model.ID, problem string) {
	e.t.Helper()
	d := e.get(p, id)
	if d.Status != model.StatusInbox || d.Processing == nil || d.Processing.Error != problem || d.Title == "" {
		e.t.Errorf("status %s, %+v, %q, want %s", d.Status, d.Processing, d.Title, problem)
	}
	if n := e.count(`select count(*) from jobs where document_id = $1 and state in ('queued', 'running', 'dead')`, id); n != 0 {
		e.t.Errorf("%d jobs", n)
	}
}

func (e *env) finished(p dbtest.Person, id model.ID) {
	e.t.Helper()
	d := e.get(p, id)
	if d.Processing != nil || facts(d)["gross"] != "119.00" {
		e.t.Errorf("not finished: %+v %v", d.Processing, facts(d))
	}
	if n := e.count(`select count(*) from chunks where document_id = $1 and embedding is null`, id); n != 0 {
		e.t.Errorf("%d chunks without a vector", n)
	}
	if n := e.count(`select count(*) from document_ingest where document_id = $1 and (waits_since is not null or local_pages <> '{}' or reread <> '{}')`, id); n != 0 {
		e.t.Error("it still waits")
	}
}

// The approval comes from a group and the last login is too long ago: the person
// is out, but their mail and scans are not lost.
func TestMailGoesOnWithoutARecentLogin(t *testing.T) {
	t.Parallel()
	e := start(t, configure(func(c *config.Config) { c.OIDCApprovedGroup = "friends" }))
	e.fake.Know(letter)
	anna := e.User("Anna")
	const address = "anna-abc234@in.example.org"
	e.Exec(`insert into channels (tenant_id, kind, name, address) values ($1, 'smtp', 'Mail', $2)`, anna.Tenant, address)
	e.ByGroup(anna, true)
	if status, _ := e.As(anna).JSON("GET", "/me", nil, nil); status != 401 {
		t.Fatalf("Anna is not out: %d", status)
	}
	c, err := feed.ByAddress(t.Context(), e.App, address)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Take(t.Context(), e.App, model.Source{Kind: model.SourceSMTP, From: "a@example.org", MessageID: "<1@example.org>"},
		"Rechnung.pdf", "application/pdf", bytes.NewReader(textPDF(letter))); err != nil {
		t.Fatal(err)
	}
	e.WaitForJobs()
	e.resume()
	id := dbtest.Get[model.ID](e.Env, `select id from documents where tenant_id = $1 and status = 'inbox'`, anna.Tenant)
	if n := len(e.fake.Requests("")); n != 0 || !strings.Contains(e.text(id), "4711") {
		t.Errorf("%d requests went out, text %q", n, e.text(id))
	}
	e.ByGroup(anna, false)
	e.waits(anna, id, model.ProblemAINotAllowed)
	e.resume()
	e.finished(anna, id)
}

func TestDocumentsWaitForThePermissionAndTheCap(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		problem    string
		stop, open func(e *env, p dbtest.Person)
	}{
		"permission": {model.ProblemAINotAllowed, func(e *env, p dbtest.Person) { e.allow(p, false) }, func(e *env, p dbtest.Person) { e.allow(p, true) }},
		// Mail and scans go on, only AI has to wait for the login.
		"last login too old": {model.ProblemAINotAllowed, func(e *env, p dbtest.Person) { e.aiUntil(p, 0) },
			func(e *env, p dbtest.Person) { e.aiUntil(p, 20) }},
		"cap raised": {model.ProblemAICap, func(e *env, _ dbtest.Person) { e.Exec(`update ai_settings set user_cap = 0`) },
			func(e *env, _ dbtest.Person) { e.Exec(`update ai_settings set user_cap = 5`) }},
		"new month": {model.ProblemAICap, func(e *env, p dbtest.Person) {
			e.Exec(`update ai_settings set total_cap = 1`)
			e.Exec(`insert into ai_usage (tenant_id, provider, model, operation, payer_id, cost_eur) values ($1, 'p', 'm', 'ocr', $2, 1)`, p.Tenant, p.ID)
		}, func(e *env, _ dbtest.Person) {
			e.Exec(`update ai_usage set at = date_trunc('month', now()) - interval '2 days'`)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := start(t, configure(withMistral), configure(func(c *config.Config) { c.OIDCAIGroup = "ai" }))
			e.fake.Know(letter)
			anna := e.User("Anna")
			c.stop(e, anna)
			text := e.add(anna, "Rechnung.pdf", textPDF(letter))
			scan := e.add(anna, "scan.pdf", scanned(t, letter))
			for _, d := range []model.DocumentDetail{text, scan} {
				e.waits(anna, d.ID, c.problem)
				if !strings.Contains(e.text(d.ID), "4711") {
					t.Errorf("no text of our own: %q", e.text(d.ID))
				}
			}
			if n := len(e.fake.Requests("")); n != 0 {
				t.Errorf("%d requests went out", n)
			}
			e.sweep()
			e.resume()
			e.waits(anna, scan.ID, c.problem)

			c.open(e, anna)
			e.resume()
			e.finished(anna, text.ID)
			e.finished(anna, scan.ID)
			if got := dbtest.Get[string](e.Env, `select source from pages where document_id = $1`, scan.ID); got != "mistral_ocr" {
				t.Errorf("the scan was read by %s in the end", got)
			}
		})
	}
}

func TestWithoutAIStaysWithoutAI(t *testing.T) {
	t.Parallel()
	e := start(t)
	anna := e.User("Anna")
	e.allow(anna, false)
	never := e.add(anna, "a.pdf", textPDF(letter), "aiPolicy", "none")
	if never.Processing != nil {
		t.Errorf("%+v", never.Processing)
	}
	later := e.add(anna, "b.pdf", textPDF(letter+"\nZweite Seite"))
	e.waits(anna, later.ID, model.ProblemAINotAllowed)
	if status, _ := e.As(anna).JSON("PATCH", "/documents/"+string(later.ID), map[string]any{"aiPolicy": "none"}, nil); status != 200 {
		t.Fatal(status)
	}
	e.allow(anna, true)
	e.resume()
	if d := e.get(anna, later.ID); d.Processing != nil || len(e.fake.Requests("")) != 0 {
		t.Errorf("%+v, %d requests", d.Processing, len(e.fake.Requests("")))
	}
}

// A document that is read again keeps its good text while it waits.
func TestReadingAgainKeepsTheText(t *testing.T) {
	t.Parallel()
	e := start(t, configure(withMistral))
	e.fake.Know(letter)
	anna := e.User("Anna")
	d := e.add(anna, "scan.pdf", scanned(t, letter))
	before := e.text(d.ID)
	e.allow(anna, false)
	if status, code := e.As(anna).JSON("POST", "/documents/"+string(d.ID)+"/reprocess", map[string]any{"ocr": true}, nil); status >= 300 {
		t.Fatal(status, code)
	}
	e.WaitForJobs()
	e.waits(anna, d.ID, model.ProblemAINotAllowed)
	if e.text(d.ID) != before || facts(e.get(anna, d.ID))["gross"] != "119.00" {
		t.Error("the text or the facts are gone")
	}
	e.allow(anna, true)
	e.resume()
	e.finished(anna, d.ID)
}

func TestAChannelFilesWhenItIsFinished(t *testing.T) {
	t.Parallel()
	e := start(t)
	anna := e.User("Anna")
	channel := model.NewID()
	e.Exec(`insert into channels (id, tenant_id, kind, name, auto_file) values ($1, $2, 'watch', 'Scanner', 'confident')`, channel, anna.Tenant)
	add := func(text string) model.ID {
		r := e.ingest(anna.Tenant, model.IngestRequest{Channel: channel, Files: []model.IngestFile{{Name: "Rechnung.pdf", Data: strings.NewReader(string(textPDF(text)))}}})
		e.WaitForJobs()
		return r.Items[0].DocumentID
	}
	e.Exec(`update ai_settings set user_cap = 0`)
	id := add(letter)
	e.waits(anna, id, model.ProblemAICap)
	e.Exec(`update ai_settings set user_cap = null`)
	e.resume()
	if d := e.get(anna, id); d.Status != model.StatusFiled {
		t.Errorf("status %s %+v", d.Status, d.Processing)
	}
	// "Always" does not need the AI. Without the permission nothing is held up.
	e.Exec(`update channels set auto_file = 'always' where id = $1`, channel)
	e.allow(anna, false)
	id = add(letter + "\nNummer 2")
	if d := e.get(anna, id); d.Status != model.StatusFiled {
		t.Errorf("status %s %+v", d.Status, d.Processing)
	}
	e.allow(anna, true)
	e.resume()
	e.finished(anna, id)
}

func TestTheOldestGoOnFirst(t *testing.T) {
	t.Parallel()
	e := start(t)
	anna := e.User("Anna")
	e.allow(anna, false)
	for i := range 13 {
		e.add(anna, fmt.Sprintf("%d.txt", i), []byte(fmt.Sprintf("Brief Nummer %d über den Garten und die Hecke.", i)))
	}
	e.allow(anna, true)
	e.resume()
	left := dbtest.Get[string](e.Env, `select string_agg(d.source ->> 'filename', ' ' order by d.added_at) from documents d
		join document_ingest i on i.document_id = d.id where i.waits_since is not null`)
	if left != "10.txt 11.txt 12.txt" {
		t.Errorf("left: %s", left)
	}
	e.resume()
	if n := e.count(`select count(*) from document_ingest where waits_since is not null`); n != 0 {
		t.Errorf("%d still wait", n)
	}
}

// The cap is reached between two steps of the same document.
func TestTheCapIsReachedOnTheWay(t *testing.T) {
	t.Parallel()
	e := start(t)
	anna := e.User("Anna")
	e.Exec(`update ai_settings set user_cap = 1`)
	e.fake.OnRequest(func(fakeai.Request) {
		e.Exec(`insert into ai_usage (tenant_id, provider, model, operation, payer_id, cost_eur) values ($1, 'p', 'm', 'ocr', $2, 1)`, anna.Tenant, anna.ID)
	})
	d := e.add(anna, "Rechnung.pdf", textPDF(letter))
	if n := len(e.fake.Requests("")); n == 0 || n > 2 {
		t.Errorf("%d requests", n)
	}
	e.fake.OnRequest(nil)
	e.Exec(`update ai_settings set user_cap = null`)
	e.resume()
	e.finished(anna, d.ID)
}

// own gives the archive of p to the provider of another account, one that has
// no vectors that fit.
func (e *env) own(p dbtest.Person) *fakeai.Server {
	e.t.Helper()
	f, err := fakeai.Start("127.0.0.1:0", fakeai.Options{Key: "own-key", Strict: true})
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(f.Close)
	if status, code := e.As(p).JSON("PUT", "/me/ai/own", map[string]any{"kind": "other", "baseUrl": f.URL + "/v1", "key": "own-key", "modelChat": "chat"}, nil); status != http.StatusOK {
		e.t.Fatalf("save: %d %s", status, code)
	}
	f.Reset()
	return f
}

func TestDocumentsOfAnOwnAccount(t *testing.T) {
	t.Parallel()
	e := start(t, configure(func(c *config.Config) { withMistral(c); c.AllowPrivateHooks = true }))
	e.fake.Know(letter)
	anna := e.User("Anna")
	e.allow(anna, false)
	own := e.own(anna)
	missing := func() int { return e.count(`select count(*) from chunks where embedding is null`) }

	// Everything but the vectors is there, and nothing waits for them.
	text, scan := e.add(anna, "Rechnung.pdf", textPDF(letter)), e.add(anna, "scan.pdf", scanned(t, letter))
	for _, id := range []model.ID{text.ID, scan.ID} {
		if d := e.get(anna, id); d.Processing != nil || facts(d)["gross"] == "" { // the scan is read here, not without mistakes
			t.Errorf("%+v %v", d.Processing, facts(d))
		}
	}
	jobs := e.count(`select count(*) from jobs`)
	e.sweep()
	e.WaitForJobs()
	e.sweep()
	if n := e.count(`select count(*) from jobs where kind = 'embed'`); n != 0 || e.count(`select count(*) from jobs`) != jobs {
		t.Errorf("%d jobs for vectors that nobody makes", n)
	}
	if missing() == 0 {
		t.Error("where do the vectors come from?")
	}

	// The account is gone: documents wait.
	e.Exec(`update ai_tenants set account_id = null`)
	late := e.add(anna, "spaet.pdf", textPDF(strings.ReplaceAll(letter, "4711", "4712")))
	e.waits(anna, late.ID, model.ProblemAIOwn)
	e.resume()
	e.waits(anna, late.ID, model.ProblemAIOwn)
	if n := len(e.fake.Requests("")); n != 0 {
		t.Errorf("%d requests went to the installation", n)
	}
	seen := len(own.Requests(""))

	// Back to the installation, which makes the vectors of all of them.
	e.allow(anna, true)
	if status, _ := e.As(anna).JSON("DELETE", "/me/ai/own", nil, nil); status != http.StatusOK {
		t.Fatal(status)
	}
	e.resume()
	e.sweep()
	e.WaitForJobs()
	e.finished(anna, late.ID)
	e.finished(anna, text.ID)
	if missing() != 0 {
		t.Errorf("%d chunks have no vector", missing())
	}
	if len(own.Requests("")) != seen {
		t.Error("the removed account was used")
	}
}

func TestAnOwnAccountThatFails(t *testing.T) {
	t.Parallel()
	e := start(t, configure(func(c *config.Config) { c.AllowPrivateHooks = true }))
	anna := e.User("Anna")
	own := e.own(anna)
	own.Fail(fakeai.Failure{Path: "chat", Status: 401, Times: -1})
	d := e.add(anna, "Rechnung.pdf", textPDF(letter))
	if d = e.get(anna, d.ID); d.Title == "" || d.Status == model.StatusTrashed {
		t.Errorf("%+v", d)
	}
	if n := e.count(`select count(*) from jobs where state = 'queued' and run_at > now() + interval '5 minutes' and attempts <= 1`); n != 1 {
		t.Errorf("%d jobs wait", n)
	}
	own.Reset()
	e.Exec(`update jobs set run_at = now() where state = 'queued'`)
	e.WaitForJobs()
	if d = e.get(anna, d.ID); d.Processing != nil || facts(d)["gross"] != "119.00" {
		t.Errorf("%+v %v", d.Processing, facts(d))
	}
	if n := len(e.fake.Requests("")); n != 0 {
		t.Errorf("%d requests went to the installation", n)
	}
}
