package deadlines_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/deadlines"
	"aktenfuchs/internal/model"
)

type env struct {
	*apptest.Server
	t      *testing.T
	remind func(ctx context.Context) error

	mu   sync.Mutex
	now  time.Time
	sent []model.Notification
}

// Notify records instead of sending.
func (e *env) Notify(_ context.Context, _ pgx.Tx, n model.Notification) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.sent = append(e.sent, n)
	return nil
}

func (e *env) DocumentFiled(context.Context, pgx.Tx, model.ID) error { return nil }

func setup(t *testing.T) *env {
	e := &env{t: t, now: time.Date(2026, 3, 10, 9, 0, 0, 0, time.Local)}
	clock := func() time.Time { e.mu.Lock(); defer e.mu.Unlock(); return e.now }
	e.Server = apptest.New(t, apptest.Options{Jobs: true, Modules: []func(*app.App) error{
		deadlines.RegisterAt(clock, &e.remind),
		func(a *app.App) error { a.Services.SetNotifier(e); return nil },
	}})
	// Reminders run only when a test asks for them.
	e.Exec(`insert into periodic (name, next_run_at) values ('deadlines.remind', 'infinity') on conflict (name) do update set next_run_at = 'infinity'`)
	return e
}

func (e *env) at(day string, hour int) {
	d, err := time.ParseInLocation("2006-01-02", day, time.Local)
	if err != nil {
		e.t.Fatal(err)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.now = d.Add(time.Duration(hour) * time.Hour)
	e.sent = nil
}

// reminders runs the periodic task and tells what was sent to whom.
func (e *env) reminders() string {
	e.t.Helper()
	if err := e.remind(context.Background()); err != nil {
		e.t.Fatal(err)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []string
	for _, n := range e.sent {
		out = append(out, fmt.Sprintf("%s %s", n.Params["kind"], n.Params["title"]))
	}
	e.sent = nil
	return strings.Join(out, ", ")
}

func (e *env) fact(doc model.ID, key, value string) {
	e.t.Helper()
	currency := ""
	if model.FactTypes[key] == model.FactMoney {
		currency = "EUR"
	}
	e.Exec(`insert into facts (document_id, key, type, value, currency, source) values ($1, $2, $3, $4, nullif($5, ''), 'ai')
		on conflict (document_id, key) do update set value = excluded.value`, doc, key, string(model.FactTypes[key]), value, currency)
}

func (e *env) derive(ctx context.Context, doc model.ID) {
	e.t.Helper()
	if err := e.App.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error { return e.App.Services.Deadlines().Derive(ctx, tx, doc) }); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) list(p dbtest.Person, query string) string {
	e.t.Helper()
	var out []string
	for _, d := range apptest.Get[model.Page[model.Deadline]](e.As(p), "/deadlines"+query).Items {
		s := fmt.Sprintf("%s %s", d.Kind, d.Date)
		if d.Amount != "" {
			s += " " + d.Amount + " " + d.Currency
		}
		if d.Done {
			s += " done"
		}
		out = append(out, s)
	}
	return strings.Join(out, "; ")
}

func (e *env) want(name, got, want string) {
	e.t.Helper()
	if got != want {
		e.t.Errorf("%s:\n got %s\nwant %s", name, got, want)
	}
}

func TestDerive(t *testing.T) {
	t.Parallel()
	e := setup(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	doc := e.Document(anna.Tenant, "Vertrag")
	e.derive(e.Context(anna), doc)
	e.want("nothing", e.list(anna, ""), "")

	e.fact(doc, "due_date", "2026-04-01")
	e.fact(doc, "net", "10")
	e.fact(doc, "contract_end", "2026-12-31")
	e.derive(e.Context(anna), doc)
	e.want("no notice period, no date to cancel", e.list(anna, ""), "due 2026-04-01 10.00 EUR")
	e.fact(doc, "gross", "11.9")
	e.fact(doc, "notice_period_days", "30")
	e.fact(doc, "warranty_until", "2028-01-01")
	e.derive(e.Context(anna), doc)
	e.want("all", e.list(anna, ""), "due 2026-04-01 11.90 EUR; cancel_by 2026-12-01; warranty 2028-01-01")
	e.want("range", e.list(anna, "?from=2026-12-01&to=2027-01-01"), "cancel_by 2026-12-01")
	e.fact(doc, "cancel_by", "2026-11-15")
	e.derive(e.Context(anna), doc)
	e.want("the date in the document wins", e.list(anna, "?from=2026-05-01&to=2027-01-01"), "cancel_by 2026-11-15")
	e.want("Ben", e.list(ben, ""), "")

	credit := e.Document(anna.Tenant, "Gutschrift")
	e.fact(credit, "due_date", "2026-04-02")
	e.fact(credit, "gross", "-5")
	e.derive(e.Context(anna), credit)
	e.want("a credit note is not due", e.list(anna, "?to=2026-04-30"), "due 2026-04-01 11.90 EUR")
	e.Exec(`update documents set status = 'trashed' where id = $1`, doc)
	e.want("trash", e.list(anna, ""), "")
	if err := e.App.DB.Tx(e.Context(ben), func(ctx context.Context, tx pgx.Tx) error { return e.App.Services.Deadlines().Derive(ctx, tx, doc) }); err == nil {
		t.Error("Ben can derive for Anna's document")
	}
}

func TestDoneStaysDone(t *testing.T) {
	t.Parallel()
	e := setup(t)
	anna := e.User("Anna")
	doc := e.Document(anna.Tenant, "Rechnung")
	e.fact(doc, "due_date", "2026-04-01")
	e.derive(e.Context(anna), doc)
	d := apptest.Get[model.Page[model.Deadline]](e.As(anna), "/deadlines").Items[0]
	if status, _ := e.As(anna).JSON("PATCH", "/deadlines/"+string(d.ID), map[string]any{"done": true}, &d); status != http.StatusOK || !d.Done {
		t.Fatalf("done: %d %+v", status, d)
	}
	e.derive(e.Context(anna), doc)
	e.want("derived again", e.list(anna, ""), "due 2026-04-01 done")
	e.fact(doc, "due_date", "2026-04-05")
	e.derive(e.Context(anna), doc)
	e.want("other date", e.list(anna, "?done=true"), "due 2026-04-05 done")
	e.Exec(`delete from facts`)
	e.derive(e.Context(anna), doc)
	e.fact(doc, "due_date", "2026-04-05")
	e.derive(e.Context(anna), doc)
	e.want("fact gone and back", e.list(anna, "?done=true"), "due 2026-04-05 done")
	e.want("open", e.list(anna, "?done=false"), "")
	for _, body := range []map[string]any{{"date": "2026-05-01"}, {"note": "x"}} {
		if status, _ := e.As(anna).JSON("PATCH", "/deadlines/"+string(d.ID), body, nil); status != http.StatusConflict {
			t.Errorf("%v: %d", body, status)
		}
	}
	if status, _ := e.As(anna).JSON("DELETE", "/deadlines/"+string(d.ID), nil, nil); status != http.StatusConflict {
		t.Errorf("delete derived: %d", status)
	}
}

func TestImportedPastIsDone(t *testing.T) {
	t.Parallel()
	e := setup(t)
	anna := e.User("Anna")
	old, soon, uploaded := e.Document(anna.Tenant, "alt"), e.Document(anna.Tenant, "bald"), e.Document(anna.Tenant, "hochgeladen")
	e.Exec(`update documents set source_kind = 'import' where id in ($1, $2)`, old, soon)
	e.fact(old, "due_date", "2019-05-01")
	e.fact(old, "warranty_until", "2026-03-20")
	e.fact(soon, "due_date", "2026-03-11")
	e.fact(uploaded, "due_date", "2026-03-08")
	for _, d := range []model.ID{old, soon, uploaded} {
		e.derive(e.AsTenant(anna.Tenant), d)
	}
	e.want("done", e.list(anna, "?done=true"), "due 2019-05-01 done")
	e.want("open", e.list(anna, "?done=false"), "due 2026-03-08; due 2026-03-11; warranty 2026-03-20")
	e.want("reminders", e.reminders(), "due hochgeladen, due bald, warranty alt")
	// The date was read wrong; the right one is still to come.
	e.fact(old, "due_date", "2026-05-01")
	e.derive(e.Context(anna), old)
	e.want("corrected", e.list(anna, "?done=true"), "")
}

// The same for an old mailbox and for old paper. What comes a bit late, or is read
// only later, stays open.
func TestWhatWasOverWhenItCameIsDone(t *testing.T) {
	t.Parallel()
	e := setup(t)
	anna := e.User("Anna")
	for _, source := range []string{"mail", "smtp", "upload", "watch"} {
		old, late, waited := e.Document(anna.Tenant, source+" alt"), e.Document(anna.Tenant, source+" knapp"), e.Document(anna.Tenant, source+" gewartet")
		e.Exec(`update documents set source_kind = $4, added_at = case when id = $3 then date '2026-01-05' else date '2026-03-10' end where id in ($1, $2, $3)`, old, late, waited, source)
		e.fact(old, "due_date", "2019-05-01")
		e.fact(late, "due_date", "2026-02-20")
		e.fact(waited, "due_date", "2026-01-20") // the AI came to it only today
		for _, d := range []model.ID{old, late, waited} {
			e.derive(e.AsTenant(anna.Tenant), d)
		}
		e.want(source+" done", e.list(anna, "?done=true"), "due 2019-05-01 done")
		e.want(source+" open", e.list(anna, "?done=false"), "due 2026-01-20; due 2026-02-20")
		// The date was read wrong.
		e.fact(old, "due_date", "2026-03-01")
		e.derive(e.Context(anna), old)
		e.want(source+" corrected", e.list(anna, "?done=true"), "")
		e.Exec(`delete from documents where id in ($1, $2, $3)`, old, late, waited)
	}
}

func TestSharedDeadlines(t *testing.T) {
	t.Parallel()
	e := setup(t)
	anna, ben, eve := e.User("Anna"), e.User("Ben"), e.User("Eve")
	doc := e.Document(anna.Tenant, "Strom")
	e.fact(doc, "due_date", "2026-04-01")
	e.derive(e.Context(anna), doc)
	share := e.ShareDocument(anna.Tenant, doc, ben.Tenant, "read")
	id := apptest.Get[model.Page[model.Deadline]](e.As(ben), "/deadlines?tenant="+string(anna.Tenant)).Items[0].ID
	path := "/deadlines/" + string(id)
	done := map[string]any{"done": true}
	if status, _ := e.As(ben).JSON("PATCH", path, done, nil); status != http.StatusForbidden {
		t.Errorf("reader: %d", status)
	}
	if status, _ := e.As(eve).JSON("PATCH", path, done, nil); status != http.StatusNotFound {
		t.Errorf("stranger: %d", status)
	}
	e.Exec(`update shares set permission = 'edit' where id = $1`, share)
	if status, code := e.As(ben).JSON("PATCH", path, done, nil); status != http.StatusOK {
		t.Errorf("editor: %d %s", status, code)
	}

	// An editor changes a fact: the deadline of the owner follows through a job.
	e.fact(doc, "warranty_until", "2027-01-01")
	e.derive(e.Context(ben), doc)
	e.WaitForJobs()
	e.want("owner", e.list(anna, ""), "due 2026-04-01 done; warranty 2027-01-01")

	// Ben's own reminder is his alone, also on Anna's document.
	var r model.Deadline
	body := map[string]any{"documentId": doc, "date": "2026-03-12", "note": " anrufen "}
	if status, code := e.As(ben).JSON("POST", "/deadlines", body, &r); status != http.StatusCreated || r.Note != "anrufen" || r.TenantID != ben.Tenant {
		t.Fatalf("create: %d %s %+v", status, code, r)
	}
	if status, _ := e.As(eve).JSON("POST", "/deadlines", body, nil); status != http.StatusNotFound {
		t.Errorf("stranger creates: %d", status)
	}
	e.want("Anna does not see it", e.list(anna, "?to=2026-03-31"), "")
	if status, _ := e.As(anna).JSON("DELETE", "/deadlines/"+string(r.ID), nil, nil); status != http.StatusNotFound {
		t.Errorf("Anna deletes it: %d", status)
	}
	if status, _ := e.As(ben).JSON("PATCH", "/deadlines/"+string(r.ID), map[string]any{"date": "2026-03-13", "note": ""}, &r); status != http.StatusOK || r.Date != "2026-03-13" {
		t.Errorf("change: %d %+v", status, r)
	}
	e.Exec(`update shares set revoked_at = now()`)
	e.want("revoked", e.list(ben, ""), "")
	e.at("2026-03-13", 9)
	e.want("no reminder about what is gone", e.reminders(), "")
	e.ShareDocument(anna.Tenant, doc, ben.Tenant, "read")
	if status, _ := e.As(ben).JSON("DELETE", "/deadlines/"+string(r.ID), nil, nil); status != http.StatusNoContent {
		t.Errorf("delete: %d", status)
	}
	for _, bad := range []map[string]any{{"documentId": doc}, {"date": "2026-01-01"}, {"documentId": doc, "date": "2026-01-01", "note": strings.Repeat("x", 1001)}} {
		if status, _ := e.As(ben).JSON("POST", "/deadlines", bad, nil); status != http.StatusUnprocessableEntity {
			t.Errorf("%v: %d", bad, status)
		}
	}
}

func TestSameFileCountsOnce(t *testing.T) {
	t.Parallel()
	e := setup(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	for _, p := range []dbtest.Person{anna, ben} {
		doc := e.Document(p.Tenant, "Strom")
		e.Exec(`update documents set original_sha256 = repeat('ab', 32) where id = $1`, doc)
		e.fact(doc, "due_date", "2026-04-01")
		e.derive(e.Context(p), doc)
		if p == anna {
			e.ShareDocument(anna.Tenant, doc, ben.Tenant, "read")
		}
	}
	e.want("Ben", e.list(ben, ""), "due 2026-04-01")
}

func TestReminders(t *testing.T) {
	t.Parallel()
	e := setup(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	parents := e.Tenant("virtual", "Eltern")
	e.Member(parents, anna.ID, "admin", "active")
	e.Member(parents, ben.ID, "editor", "active")
	bill := e.Document(anna.Tenant, "Strom")
	e.ShareDocument(anna.Tenant, bill, parents, "read")
	e.fact(bill, "due_date", "2026-04-10")
	e.fact(bill, "warranty_until", "2027-01-31")
	e.derive(e.Context(anna), bill)
	// Ben sees the document only through the group.
	if status, code := e.As(ben).JSON("POST", "/deadlines", map[string]any{"documentId": bill, "date": "2026-04-06", "note": ""}, nil); status != http.StatusCreated {
		t.Fatal(status, code)
	}

	e.at("2026-04-06", 7)
	e.want("too early in the morning", e.reminders(), "")
	e.at("2026-04-06", 21)
	e.want("too late in the evening", e.reminders(), "")
	e.at("2026-04-06", 8)
	if err := e.remind(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(e.sent) != 1 || e.sent[0].User != ben.ID || e.sent[0].Href != "/documents/"+string(bill) {
		t.Errorf("Ben's reminder: %+v", e.sent)
	}
	e.at("2026-04-07", 8)
	if err := e.remind(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(e.sent) != 1 || e.sent[0].Tenant != anna.Tenant || e.sent[0].Params["kind"] != "due" {
		t.Errorf("Anna's bill: %+v", e.sent)
	}
	e.at("2026-04-08", 9)
	e.want("only once", e.reminders(), "")
	e.fact(bill, "due_date", "2026-05-10")
	e.derive(e.Context(anna), bill)
	e.at("2026-05-08", 9)
	e.want("again after a new date", e.reminders(), "due Strom")
	e.Exec(`update deadlines set done_at = now()`)
	e.at("2027-01-20", 9)
	e.want("done", e.reminders(), "")
}

func TestCalendar(t *testing.T) {
	t.Parallel()
	e := setup(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	if status, _ := e.As(anna).JSON("GET", "/calendar-token", nil, nil); status != http.StatusNotFound {
		t.Errorf("without token: %d", status)
	}
	doc := e.Document(ben.Tenant, "Überweisung, Teil 1; mit einem \\ und einem sehr, sehr langen Titel über Größenänderungen")
	share := e.ShareDocument(ben.Tenant, doc, anna.Tenant, "read")
	e.fact(doc, "due_date", "2026-04-30")
	e.fact(doc, "gross", "1234.5")
	e.derive(e.Context(ben), doc)
	e.Document(ben.Tenant, "geheim")

	var token struct{ URL string }
	if status, code := e.As(anna).JSON("POST", "/calendar-token", nil, &token); status != http.StatusOK {
		t.Fatal(status, code)
	}
	first := token.URL
	if got := apptest.Get[struct{ URL string }](e.As(anna), "/calendar-token"); got != token {
		t.Errorf("GET shows %q, not %q", got, token)
	}
	get := func(url string) (int, string) {
		resp := e.Anonymous().Raw("GET", strings.TrimPrefix(url, "http://localhost"), nil, nil)
		defer func() { _ = resp.Body.Close() }()
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode == http.StatusOK && resp.Header.Get("Content-Type") != "text/calendar; charset=utf-8" {
			t.Errorf("type %q", resp.Header.Get("Content-Type"))
		}
		return resp.StatusCode, string(b)
	}
	status, body := get(first)
	if status != http.StatusOK || !strings.HasPrefix(body, "BEGIN:VCALENDAR\r\nVERSION:2.0\r\n") || !strings.HasSuffix(body, "END:VCALENDAR\r\n") {
		t.Fatalf("%d %q", status, body)
	}
	for l := range strings.SplitSeq(strings.TrimSuffix(body, "\r\n"), "\r\n") {
		if len(l) > 75 || !utf8.ValidString(l) || strings.ContainsAny(l, "\r\n") {
			t.Errorf("line %q has %d octets", l, len(l))
		}
	}
	plain := strings.ReplaceAll(body, "\r\n ", "")
	for _, want := range []string{
		"UID:" + string(doc) + "-due@aktenfuchs\r\n", "DTSTART;VALUE=DATE:20260430\r\n", "DTEND;VALUE=DATE:20260501\r\n",
		`SUMMARY:Fällig: Überweisung\, Teil 1\; mit einem \\ und einem sehr\, sehr langen Titel über Größenänderungen (1234\,50 EUR)` + "\r\n",
		"URL:http://localhost/documents/" + string(doc) + "\r\n",
	} {
		if !strings.Contains(plain, want) {
			t.Errorf("no %q in\n%s", want, plain)
		}
	}

	e.Exec(`update shares set revoked_at = now() where id = $1`, share)
	if _, body := get(first); strings.Contains(body, "VEVENT") {
		t.Error("a revoked document is still in the calendar")
	}
	if status, _ := e.As(anna).JSON("POST", "/calendar-token", nil, &token); status != http.StatusOK || token.URL == first {
		t.Errorf("renew: %d %s", status, token.URL)
	}
	if status, _ := get(first); status != http.StatusNotFound {
		t.Errorf("old address: %d", status)
	}
	if status, _ := get(strings.TrimSuffix(token.URL, ".ics")); status != http.StatusNotFound {
		t.Errorf("without .ics: %d", status)
	}
	// Off since a restore, until she switches it on.
	e.Exec(`update calendar_tokens set off = true`)
	if status, _ := get(token.URL); status != http.StatusNotFound {
		t.Errorf("off: %d", status)
	}
	if status, _ := e.As(ben).JSON("POST", "/calendar-token/enable", nil, nil); status != http.StatusNotFound {
		t.Errorf("Ben has none: %d", status)
	}
	var on struct {
		URL string
		Off bool
	}
	if on = apptest.Get[struct {
		URL string
		Off bool
	}](e.As(anna), "/calendar-token"); !on.Off || on.URL != token.URL {
		t.Errorf("off: %+v", on)
	}
	if status, _ := e.As(anna).JSON("POST", "/calendar-token/enable", nil, &on); status != http.StatusOK || on.Off || on.URL != token.URL {
		t.Errorf("on again: %d %+v", status, on)
	}
	if status, _ := get(token.URL); status != http.StatusOK {
		t.Errorf("on again: %d", status)
	}
	e.Exec(`update users set disabled_at = now() where id = $1`, anna.ID)
	if status, _ := get(token.URL); status != http.StatusNotFound {
		t.Errorf("disabled user: %d", status)
	}
}

func TestFold(t *testing.T) {
	t.Parallel()
	for _, s := range []string{"", strings.Repeat("a", 75), strings.Repeat("a", 76), strings.Repeat("ü", 200), "x" + strings.Repeat("🦊", 60)} {
		got := string(deadlines.Fold(nil, s))
		if strings.ReplaceAll(strings.TrimSuffix(got, "\r\n"), "\r\n ", "") != s {
			t.Errorf("%q does not unfold: %q", s, got)
		}
		for l := range strings.SplitSeq(got, "\r\n") {
			if len(l) > 75 || !utf8.ValidString(l) {
				t.Errorf("bad line %q", l)
			}
		}
	}
	if got := deadlines.Escape("a\r\nEND:VEVENT\x00\rb"); got != `a\nEND:VEVENT\nb` {
		t.Errorf("escape: %q", got)
	}
}

func TestChangeOfWhatWasSeen(t *testing.T) {
	t.Parallel()
	e := setup(t)
	anna := e.User("Anna")
	doc := e.Document(anna.Tenant, "Vertrag")
	var d model.Deadline
	if status, code := e.As(anna).JSON("POST", "/deadlines", map[string]any{"documentId": doc, "date": "2099-01-01", "note": "a"}, &d); status != http.StatusCreated {
		t.Fatal(status, code)
	}
	for _, x := range []struct {
		body   map[string]any
		status int
	}{
		{map[string]any{"date": "2099-02-02", "note": "b", "was": map[string]any{"date": "2099-01-01", "note": "a"}}, http.StatusOK},
		{map[string]any{"date": "2099-02-02", "was": map[string]any{"date": "2099-01-01"}}, http.StatusOK}, // sent twice
		{map[string]any{"date": "2099-03-03", "was": map[string]any{"date": "2099-01-01"}}, http.StatusConflict},
		{map[string]any{"note": "c", "was": map[string]any{"note": "a"}}, http.StatusConflict},
		{map[string]any{"done": true, "was": map[string]any{"done": false}}, http.StatusOK},
		{map[string]any{"done": false, "was": map[string]any{"done": true}}, http.StatusOK},
	} {
		if status, code := e.As(anna).JSON("PATCH", "/deadlines/"+string(d.ID), x.body, nil); status != x.status {
			t.Errorf("%v: %d %s", x.body, status, code)
		}
	}
	e.want("in the end", e.list(anna, ""), "reminder 2099-02-02")
}
