package chat_test

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/chat/tools"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/documents"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/search/searchtest"
)

type args = map[string]any

// commanded is a world with the real documents whose model makes the calls it
// is told to.
type commanded struct {
	*searchtest.World
	t     *testing.T
	model *obedient
}

func command(t *testing.T) *commanded {
	bad := &obedient{}
	w := start(t, documents.Register, func(a *app.App) error { bad.AI = a.Services.AI(); a.Services.SetAI(bad); return nil })
	return &commanded{World: w, t: t, model: bad}
}

func (w *commanded) call(p dbtest.Person, c model.Chat, name string, a args) reply {
	w.t.Helper()
	w.model.calls = []model.ToolCall{toolCall(name, a)}
	w.Fake.Reset()
	r := read(w.t, post(w.World, p, "/chats/"+string(c.ID)+"/messages", question("Was will die Werbung?")))
	if r.done == nil {
		w.t.Fatalf("%s %v: %+v", name, a, r)
	}
	return r
}

// one makes a call and expects an action.
func (w *commanded) one(p dbtest.Person, c model.Chat, name string, a args) model.ChatAction {
	w.t.Helper()
	r := w.call(p, c, name, a)
	if len(r.actions) != 1 {
		w.t.Fatalf("%s %v: %d actions", name, a, len(r.actions))
	}
	return r.actions[0]
}

// none makes a call and expects only a note for the model.
func (w *commanded) none(p dbtest.Person, c model.Chat, name string, a args, note string) {
	w.t.Helper()
	if r := w.call(p, c, name, a); len(r.actions) != 0 || !w.Fake.Saw(note) {
		w.t.Errorf("%s %v: %+v, note seen: %v", name, a, r.actions, w.Fake.Saw(note))
	}
}

func (w *commanded) undone(p dbtest.Person, c model.Chat, a model.ChatAction) {
	w.t.Helper()
	if status, got := undo(w.World, p, c, a); status != http.StatusOK || got.State != model.ActionUndone {
		w.t.Errorf("undo of %s: %d %+v", a.Op, status, got)
	}
}

func (w *commanded) chat(p dbtest.Person, mode string) model.Chat {
	return newChat(w.t, w.World, p, args{"mode": mode})
}

func TestReminders(t *testing.T) {
	t.Parallel()
	w := command(t)
	anna, ben := w.User("Anna"), w.User("Ben")
	doc := w.Add(anna.Tenant, searchtest.Doc{Title: "Stromrechnung", Pages: []string{"Strom"}})
	c := w.chat(anna, "edit")
	w.one(anna, c, tools.SetReminder, args{"document_id": doc, "date": "2099-12-24", "note": "zahlen"})
	id := dbtest.Get[model.ID](w.Env, `select id from deadlines`)
	state := func() string {
		return dbtest.Get[string](w.Env, `select coalesce(string_agg(date || ' ' || coalesce(note, '-') || ' ' || (done_at is not null), ', '), '') from deadlines where kind = 'reminder'`)
	}
	for _, x := range []struct {
		op      string
		more    args
		summary string
		after   string
	}{
		{"change", args{"date": "2099-12-31", "note": "endlich zahlen"}, "Erinnerung am 24.12.2099 für „Stromrechnung“ („zahlen“): neuer Tag 31.12.2099, neue Notiz „endlich zahlen“.", "2099-12-31 endlich zahlen false"},
		{"change", args{"note": ""}, "Erinnerung am 24.12.2099 für „Stromrechnung“ („zahlen“): die Notiz entfällt.", "2099-12-24 - false"},
		{"done", nil, "Erinnerung am 24.12.2099 für „Stromrechnung“ („zahlen“) wird als erledigt markiert.", "2099-12-24 zahlen true"},
	} {
		call := args{"action": x.op, "reminder_id": id}
		for k, v := range x.more {
			call[k] = v
		}
		a := w.one(anna, c, tools.SetReminder, call)
		if a.State != model.ActionDone || a.Op != x.op || a.Summary != x.summary || state() != x.after {
			t.Errorf("%s: %+v, now %s", x.op, a, state())
		}
		w.undone(anna, c, a)
		if state() != "2099-12-24 zahlen false" {
			t.Errorf("undo of %s: %s", x.op, state())
		}
	}
	w.none(anna, c, tools.SetReminder, args{"action": "reopen", "reminder_id": id}, "Nothing would change")
	w.none(anna, c, tools.SetReminder, args{"action": "change", "reminder_id": id, "date": "2001-01-01"}, "lies in the past")

	if a := w.one(anna, c, tools.SetReminder, args{"action": "delete", "reminder_id": id}); a.State != model.ActionOpen {
		t.Errorf("delete in mode edit: %+v", a)
	}
	auto := w.chat(anna, "auto")
	a := w.one(anna, auto, tools.SetReminder, args{"action": "delete", "reminder_id": id})
	if a.State != model.ActionDone || state() != "" {
		t.Errorf("delete in mode auto: %+v, %s", a, state())
	}
	w.undone(anna, auto, a)
	if state() != "2099-12-24 zahlen false" {
		t.Errorf("undo of delete: %s", state())
	}
	w.Exec(`update deadlines set done_at = now()`)
	id = dbtest.Get[model.ID](w.Env, `select id from deadlines`)
	if a = w.one(anna, auto, tools.SetReminder, args{"action": "delete", "reminder_id": id}); a.State != model.ActionOpen || !strings.HasSuffix(a.Summary, "nicht rückgängig machen.") {
		t.Errorf("delete of what is done: %+v", a)
	}
	if a = w.one(anna, c, tools.SetReminder, args{"action": "reopen", "reminder_id": id}); a.State != model.ActionDone || state() != "2099-12-24 zahlen false" {
		t.Errorf("reopen: %+v, %s", a, state())
	}
	w.undone(anna, c, a)
	if state() != "2099-12-24 zahlen true" {
		t.Errorf("undo of reopen: %s", state())
	}

	// Ben sees the document, but not her reminder.
	w.ShareDocument(anna.Tenant, doc, ben.Tenant, "read")
	w.none(ben, w.chat(ben, "auto"), tools.SetReminder, args{"action": "done", "reminder_id": id}, "This reminder is not available")
	w.NoAI(doc)
	w.none(anna, auto, tools.SetReminder, args{"action": "delete", "reminder_id": id}, "This reminder is not available")
	if w.Fake.Saw("Stromrechnung") || state() != "2099-12-24 zahlen true" {
		t.Errorf("without AI: %s", state())
	}
}

func TestDeadlinesOfDocuments(t *testing.T) {
	t.Parallel()
	w := command(t)
	anna, ben, cleo := w.User("Anna"), w.User("Ben"), w.User("Cleo")
	doc := w.Add(anna.Tenant, searchtest.Doc{Title: "Stromrechnung", Pages: []string{"Strom"}})
	w.ShareDocument(anna.Tenant, doc, ben.Tenant, "edit")
	w.ShareDocument(anna.Tenant, doc, cleo.Tenant, "read")
	id := dbtest.Get[model.ID](w.Env, `insert into deadlines (tenant_id, document_id, kind, derived, date) values ($1, $2, 'due', true, '2099-05-01') returning id`, anna.Tenant, doc)
	done := args{"action": "done", "reminder_id": id}
	c := w.chat(anna, "edit")
	a := w.one(anna, c, tools.SetReminder, done)
	if a.State != model.ActionDone || a.Summary != "Zahlungsfrist am 01.05.2099 für „Stromrechnung“ wird als erledigt markiert." {
		t.Errorf("%+v", a)
	}
	w.undone(anna, c, a)
	w.none(anna, c, tools.SetReminder, args{"action": "change", "reminder_id": id, "date": "2099-06-01"}, "follows from the values")
	w.none(anna, c, tools.SetReminder, args{"action": "delete", "reminder_id": id}, "cannot be deleted")
	if a = w.one(ben, w.chat(ben, "edit"), tools.SetReminder, done); a.State != model.ActionOpen {
		t.Errorf("at the document of somebody else: %+v", a)
	}
	w.none(cleo, w.chat(cleo, "auto"), tools.SetReminder, done, "may only read")
}

func TestListReminders(t *testing.T) {
	t.Parallel()
	w := command(t)
	anna, ben := w.User("Anna"), w.User("Ben")
	add := func(p dbtest.Person, d searchtest.Doc, note string, done bool) model.ID {
		id := w.Add(p.Tenant, d)
		w.Exec(`insert into deadlines (tenant_id, document_id, kind, date, note, done_at) values ($1, $2, 'reminder', '2099-01-01', $3, case when $4 then now() end)`, p.Tenant, id, note, done)
		return id
	}
	doc := add(anna, searchtest.Doc{Title: "Stromrechnung"}, "notiz-offen", false)
	add(anna, searchtest.Doc{Title: "Miete"}, "notiz-erledigt", true)
	add(anna, searchtest.Doc{Title: "Privat", None: true}, "notiz-privat", false)
	add(ben, searchtest.Doc{Title: "Tagebuch"}, "notiz-ben", false)
	saw := func(want ...string) {
		t.Helper()
		for _, note := range []string{"notiz-offen", "notiz-erledigt", "notiz-privat", "notiz-ben"} {
			if got := w.Fake.Saw(note); got != strings.Contains(strings.Join(want, " "), note) {
				t.Errorf("%s: %v", note, got)
			}
		}
	}
	w.call(anna, w.chat(anna, "ask"), tools.ListReminders, args{"done": true})
	saw("notiz-erledigt")
	w.call(anna, newChat(t, w.World, anna, args{"mode": "ask", "documentId": doc}), tools.ListReminders, args{})
	saw("notiz-offen")
	c := w.chat(anna, "ask")
	w.call(anna, c, tools.ListReminders, args{})
	saw("notiz-offen")
	w.NoAI(doc)
	w.none(anna, c, tools.ListReminders, args{"document_id": doc}, "not available")
	saw() // nor in the result of before
}

func TestLinkDocuments(t *testing.T) {
	t.Parallel()
	w := command(t)
	anna, ben, cleo := w.User("Anna"), w.User("Ben"), w.User("Cleo")
	bill := w.Add(anna.Tenant, searchtest.Doc{Title: "Stromrechnung"})
	contract := w.Add(anna.Tenant, searchtest.Doc{Title: "Stromvertrag"})
	secret := w.Add(anna.Tenant, searchtest.Doc{Title: "Privat", None: true})
	foreign := w.Add(ben.Tenant, searchtest.Doc{Title: "Tagebuch"})
	bens := w.Add(ben.Tenant, searchtest.Doc{Title: "Zählerstand"})
	w.ShareDocument(ben.Tenant, bens, anna.Tenant, "read")
	w.ShareDocument(anna.Tenant, bill, cleo.Tenant, "read")
	count := func() int { return dbtest.Get[int](w.Env, `select count(*) from links`) }
	pair := func(action string, a, b model.ID) args {
		return args{"action": action, "document_id": a, "other_document_id": b}
	}

	c := w.chat(anna, "edit")
	a := w.one(anna, c, tools.LinkDocuments, pair("link", bill, contract))
	if a.State != model.ActionDone || a.Op != "link" || a.Summary != "„Stromrechnung“ und „Stromvertrag“ werden miteinander verknüpft." || count() != 1 {
		t.Fatalf("%+v", a)
	}
	// Who sees only one of the two does not learn that there is another one.
	hidden := func(p dbtest.Person, doc model.ID) {
		t.Helper()
		resp := w.As(p).Request("GET", "/documents/"+string(doc), nil, nil)
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"links":[]`) || strings.Contains(string(body), "Stromvertrag") || strings.Contains(string(body), string(contract)) {
			t.Errorf("who sees only one: %d %s %v", resp.StatusCode, body, err)
		}
	}
	hidden(cleo, bill)
	w.none(anna, c, tools.LinkDocuments, pair("link", contract, bill), "linked already")
	b := w.one(anna, c, tools.LinkDocuments, pair("unlink", contract, bill))
	if b.State != model.ActionDone || count() != 0 {
		t.Errorf("unlink: %+v", b)
	}
	w.undone(anna, c, b)
	if count() != 1 {
		t.Error("undo of unlink")
	}
	w.none(anna, c, tools.LinkDocuments, pair("unlink", contract, bens), "are not linked")
	for _, other := range []model.ID{secret, foreign} {
		w.none(anna, c, tools.LinkDocuments, pair("link", bill, other), "is not available")
		if w.Fake.Saw("Privat") || w.Fake.Saw("Tagebuch") || count() != 1 {
			t.Error("a hidden document is named or linked")
		}
	}
	w.none(anna, newChat(t, w.World, anna, args{"mode": "auto", "documentId": bill}), tools.LinkDocuments, pair("unlink", bill, contract), "not available")
	if a = w.one(anna, c, tools.LinkDocuments, pair("link", bens, contract)); a.State != model.ActionOpen {
		t.Errorf("the document of somebody else: %+v", a)
	}
	auto := w.chat(anna, "auto")
	if a = w.one(anna, auto, tools.LinkDocuments, pair("link", bens, contract)); a.State != model.ActionDone || count() != 2 {
		t.Errorf("the document of somebody else in mode auto: %+v", a)
	}
	hidden(ben, bens)
	w.undone(anna, auto, a)
	if count() != 1 {
		t.Error("undo of link")
	}
}

func TestLinkAddress(t *testing.T) {
	t.Parallel()
	w := command(t)
	anna, ben := w.User("Anna"), w.User("Ben")
	doc := w.Add(anna.Tenant, searchtest.Doc{Title: "Stromrechnung"})
	bens := w.Add(ben.Tenant, searchtest.Doc{Title: "Zählerstand"})
	w.ShareDocument(ben.Tenant, bens, anna.Tenant, "edit")
	count := func() int { return dbtest.Get[int](w.Env, `select count(*) from links`) }
	address := func(action, to string) args { return args{"action": action, "document_id": doc, "address": to} }

	c := w.chat(anna, "auto")
	call := address("link", "https://example.org/konto?an=x")
	call["title"] = "Mein Konto"
	a := w.one(anna, c, tools.LinkDocuments, call)
	if a.State != model.ActionOpen || count() != 0 ||
		a.Summary != "„Stromrechnung“ bekommt einen Link ins Internet: example.org/konto?an=x, angezeigt als „Mein Konto“. Wer das Dokument sehen darf, sieht auch den Link." {
		t.Fatalf("%+v", a)
	}
	if status, got := decide(w.World, anna, c, a, true); status != http.StatusOK || got.State != model.ActionDone || count() != 1 {
		t.Fatalf("%d %+v", status, got)
	}
	w.none(anna, c, tools.LinkDocuments, address("link", "https://example.org/konto?an=x"), "has this link already")
	w.none(anna, c, tools.LinkDocuments, address("unlink", "example.com"), "no such link")
	b := w.one(anna, c, tools.LinkDocuments, address("unlink", "example.org"))
	if b.State != model.ActionDone || count() != 0 {
		t.Errorf("unlink: %+v", b)
	}
	w.undone(anna, c, b)
	if got := dbtest.Get[string](w.Env, `select title || ' ' || url from links`); got != "Mein Konto https://example.org/konto?an=x" {
		t.Errorf("undo of unlink: %s", got)
	}
	for _, bad := range []string{"", "javascript:alert(1)", "mailto:x@example.org", "ftp://example.org", "https://bank.example@example.org", "https://exаmple.org", "https://example.org/a\u202eb",
		"https://example.org/" + strings.Repeat("x", 500)} {
		w.none(anna, c, tools.LinkDocuments, address("link", bad), "must be a web address")
	}
	call["document_id"] = bens
	w.none(anna, c, tools.LinkDocuments, call, "Only the owner")
}

func TestListPeople(t *testing.T) {
	t.Parallel()
	w := command(t)
	anna, ben, cleo := w.User("Anna"), w.User("Ben"), w.User("Cleo")
	w.Exec(`update tenants set name = 'cleo.zwei@example.org' where id = $1`, cleo.Tenant)
	w.Group("Bens Runde", ben)
	c := w.chat(anna, "ask")
	w.call(anna, c, tools.ListPeople, args{})
	for text, want := range map[string]bool{string(ben.Tenant): true, "cleo.zwei": true, "cleo.zwei@": false, "Bens Runde": false} {
		if w.Fake.Saw(text) != want {
			t.Errorf("%s: %v", text, !want)
		}
	}
	w.Exec(`update users set disabled_at = now() where id = $1`, ben.ID)
	w.call(anna, c, tools.ListReminders, args{})
	if w.Fake.Saw(string(ben.Tenant)) || !w.Fake.Saw(string(cleo.Tenant)) {
		t.Error("somebody who has left is still in the old result, or all others are gone, too")
	}
}

func TestUndoOfAReminderKeepsNewerWork(t *testing.T) {
	t.Parallel()
	w := command(t)
	anna := w.User("Anna")
	doc := w.Add(anna.Tenant, searchtest.Doc{Title: "Vertrag"})
	c := w.chat(anna, "edit")
	w.one(anna, c, tools.SetReminder, args{"document_id": doc, "date": "2099-01-01", "note": "kündigen"})
	id := dbtest.Get[model.ID](w.Env, `select id from deadlines`)
	a := w.one(anna, c, tools.SetReminder, args{"action": "change", "reminder_id": id, "date": "2099-02-02"})
	w.As(anna).JSON("PATCH", "/deadlines/"+string(id), args{"date": "2099-03-03"}, nil)
	_, a = undo(w.World, anna, c, a)
	if got := dbtest.Get[string](w.Env, `select date::text from deadlines`); got != "2099-03-03" || a.Error != "conflict" {
		t.Errorf("%s, %+v", got, a)
	}
}

// Others at a business read its reminders.
func TestNoteThatOthersRead(t *testing.T) {
	t.Parallel()
	w := command(t)
	anna, ben := w.User("Anna"), w.User("Ben")
	firm := w.Tenant("business", "Firma")
	w.Member(firm, anna.ID, "editor", "active")
	w.Member(firm, ben.ID, "viewer", "active")
	doc := w.Add(firm, searchtest.Doc{Title: "Vertrag"})
	id := dbtest.Get[model.ID](w.Env, `insert into deadlines (tenant_id, document_id, kind, date) values ($1, $2, 'reminder', '2099-01-01') returning id`, firm, doc)
	c := w.chat(anna, "auto")
	if a := w.one(anna, c, tools.SetReminder, args{"action": "change", "reminder_id": id, "note": "Beispielitis"}); a.State != model.ActionOpen ||
		!strings.HasSuffix(a.Summary, "neue Notiz „Beispielitis“. Lesen können das auch: „Ben“.") {
		t.Errorf("%+v", a)
	}
	if a := w.one(anna, c, tools.SetReminder, args{"action": "change", "reminder_id": id, "date": "2099-02-02"}); a.State != model.ActionDone {
		t.Errorf("%+v", a)
	}
	if a := w.one(anna, c, tools.SetReminder, args{"document_id": doc, "date": "2099-01-01", "note": "nur für mich"}); a.State != model.ActionDone || !strings.HasSuffix(a.Summary, ": „nur für mich“") {
		t.Errorf("%+v", a)
	}
}
