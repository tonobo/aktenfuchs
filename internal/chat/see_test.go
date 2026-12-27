package chat_test

import (
	"fmt"
	"strings"
	"testing"

	"aktenfuchs/internal/chat/tools"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/search/searchtest"
)

// saw checks what the last request held.
func (w *commanded) saw(when string, want map[string]bool) {
	w.t.Helper()
	for text, is := range want {
		if w.Fake.Saw(text) != is {
			w.t.Errorf("%s: %q seen: %v", when, text, !is)
		}
	}
}

func (w *commanded) link(a, b model.ID) {
	w.Exec(`insert into links (document_id, kind, target_document_id, title) values ($1, 'document', $2, '')`, a, b)
}

func TestListTheInbox(t *testing.T) {
	t.Parallel()
	w := command(t)
	anna, ben := w.User("Anna"), w.User("Ben")
	add := func(p dbtest.Person, status string, d searchtest.Doc) {
		id := w.Add(p.Tenant, d)
		w.Exec(`update documents set status = $2, filed_at = null where id = $1`, id, status)
	}
	add(anna, "inbox", searchtest.Doc{Title: "Stromrechnung", Gross: "10.00", Pages: []string{"Honigmelone"}})
	add(anna, "processing", searchtest.Doc{Title: "Zeugnis", Pages: []string{"Honigmelone"}})
	add(anna, "inbox", searchtest.Doc{Title: "Privat", None: true, Pages: []string{"Honigmelone"}})
	add(ben, "inbox", searchtest.Doc{Title: "Tagebuch"})
	w.Add(anna.Tenant, searchtest.Doc{Title: "Mietvertrag", Gross: "20.00", Pages: []string{"Honigmelone"}})
	c := w.chat(anna, "read")
	inbox := map[string]bool{"Stromrechnung": true, "Zeugnis": true, `\"status\":\"inbox\"`: true, `\"status\":\"processing\"`: true, "Mietvertrag": false, "Privat": false, "Tagebuch": false}
	r := w.call(anna, c, tools.Facts, args{"aggregate": "list", "status": "inbox"})
	w.saw("list", inbox)
	if r.done.ExcludedNoAI != 1 || w.Fake.Saw("Go on with page") {
		t.Errorf("%+v", r.done)
	}
	w.call(anna, w.chat(anna, "read"), tools.Search, args{"query": "Honigmelone", "status": "inbox"})
	w.saw("search", inbox)
	w.call(anna, w.chat(anna, "read"), tools.Facts, args{"aggregate": "list", "status": "filed", "key": "gross"})
	w.saw("filed", map[string]bool{"Mietvertrag": true, `\"status\":\"filed\"`: true, "Stromrechnung": false})
	w.none(anna, w.chat(anna, "read"), tools.Search, args{"query": "", "status": "trashed"}, "status must be")

	for i := range 50 {
		add(anna, "inbox", searchtest.Doc{Title: fmt.Sprintf("Brief %02d", i)})
	}
	c = w.chat(anna, "read")
	w.none(anna, c, tools.Facts, args{"aggregate": "list", "status": "inbox"}, "Page 1 of 2, 52 documents in all. Go on with page 2. If you file these first, ask for page 1 again.")
	w.none(anna, c, tools.Facts, args{"aggregate": "list", "status": "inbox", "page": 2}, "This is the end of the list")
	w.saw("page 2", map[string]bool{"Brief 00": true, "Brief 49": true})
}

func TestSeeWhatBelongsToADocument(t *testing.T) {
	t.Parallel()
	w := command(t)
	anna, ben, cleo := w.User("Anna"), w.User("Ben"), w.User("Cleo")
	w.Exec(`update tenants set name = 'ben.eins@example.org' where id = $1`, ben.Tenant)
	doc := w.Add(anna.Tenant, searchtest.Doc{Title: "Stromrechnung", Pages: []string{"Strom"}})
	contract := w.Add(anna.Tenant, searchtest.Doc{Title: "Stromvertrag"})
	secret := w.Add(anna.Tenant, searchtest.Doc{Title: "Privat", None: true})
	lent := w.Add(ben.Tenant, searchtest.Doc{Title: "Zählerstand"})
	share := w.ShareDocument(ben.Tenant, lent, anna.Tenant, "read")
	hidden := w.Add(ben.Tenant, searchtest.Doc{Title: "Tagebuch"})
	for _, other := range []model.ID{contract, secret, lent, hidden} {
		w.link(doc, other)
	}
	w.Exec(`insert into links (document_id, kind, title, url) values ($1, 'url', 'Konto', 'https://nutzer@example.org/konto?key=geheim')`, doc)
	w.ShareDocument(anna.Tenant, doc, ben.Tenant, "edit")
	w.Exec(`insert into handovers (document_id, title, from_tenant, to_tenant) values ($1, 'Stromrechnung', $2, $3)`, doc, anna.Tenant, cleo.Tenant)
	w.Exec(`insert into tags (tenant_id, name) values ($1, 'Energie')`, anna.Tenant)
	w.Exec(`insert into document_tags (tenant_id, document_id, tag_id, state) select tenant_id, $1, id, 'suggested' from tags where name = 'Energie'`, doc)
	w.Exec(`insert into deadlines (tenant_id, document_id, kind, date, note, done_at) values ($1, $2, 'reminder', '2099-01-01', 'notiz-offen', null), ($1, $2, 'reminder', '2099-01-01', 'notiz-erledigt', now())`, anna.Tenant, doc)

	see := args{"document_id": doc}
	around := []string{"suggested_tags", "Energie", "shared_with", "ben.eins", `\"permission\":\"edit\"`, "offered_to", string(cleo.Tenant), "Stromvertrag", string(contract), "Zählerstand", "example.org/konto", "notiz-offen"}
	want := func(is bool, without ...string) map[string]bool {
		out := map[string]bool{"Privat": false, string(secret): false, "Tagebuch": false, string(hidden): false, "ben.eins@": false, "geheim": false, "nutzer": false, "notiz-erledigt": false}
		for _, s := range around {
			out[s] = is
		}
		for _, s := range without {
			out[s] = false
		}
		return out
	}
	w.call(anna, w.chat(anna, "read"), tools.Get, see)
	w.saw("mode read", want(false))
	w.saw("mode read", map[string]bool{`\"status\":\"filed\"`: true})
	w.call(anna, newChat(t, w.World, anna, args{"mode": "auto", "documentId": doc}), tools.Get, see)
	w.saw("one document", want(true, "Stromvertrag", string(contract), "Zählerstand", `\"related\"`))
	w.call(anna, newChat(t, w.World, anna, args{"mode": "auto", "tenantScope": anna.Tenant}), tools.Get, see)
	w.saw("one owner", want(true, "Zählerstand"))

	c := w.chat(anna, "ask")
	w.call(anna, c, tools.Get, see)
	w.saw("mode ask", want(true))
	if n := dbtest.Get[int](w.Env, `select count(*) from chat_messages where trace::text like '%' || $1 || '%' or trace::text like '%' || $2 || '%'`, string(secret), string(hidden)); n != 0 {
		t.Error("a hidden document is kept with the chat")
	}
	look := func(when string, want map[string]bool) {
		t.Helper()
		w.call(anna, c, tools.ListReminders, args{"done": true}) // the old result goes along
		want["notiz-erledigt"] = true
		w.saw(when, want)
	}
	w.Revoke(share)
	look("the share has ended", want(true, "Zählerstand", string(lent)))
	w.Exec(`update users set disabled_at = now() where id = $1`, ben.ID)
	look("Ben has left", want(true, "Zählerstand", "ben.eins", string(ben.Tenant)))
	w.saw("Ben has left", map[string]bool{"(somebody)": true})
	w.NoAI(contract)
	look("without AI", want(true, "Zählerstand", "ben.eins", "Stromvertrag", string(contract)))

	w.Exec(`update shares set revoked_at = now()`)
	w.call(anna, w.chat(anna, "ask"), tools.Get, see)
	w.saw("not shared any more", map[string]bool{"shared_with": false, "Energie": true})
	// Who got it learns nothing of the others.
	w.ShareDocument(anna.Tenant, doc, cleo.Tenant, "read")
	w.ShareDocument(anna.Tenant, doc, w.User("Dora").Tenant, "read")
	w.call(cleo, w.chat(cleo, "auto"), tools.Get, see)
	w.saw("a recipient", map[string]bool{"Dora": false, "shared_with": false, "offered_to": false, `\"related\"`: false, "notiz-offen": false, `\"shared_by_others\":true`: true})
}

func TestSeePartsAndDuplicates(t *testing.T) {
	t.Parallel()
	w := command(t)
	anna := w.User("Anna")
	add := func(title string) model.ID { return w.Add(anna.Tenant, searchtest.Doc{Title: title}) }
	whole, part, second, single := add("Akte"), add("Seite Eins"), add("Kopie"), add("Notiz")
	behind := func(id model.ID, n int, duplicate bool) {
		w.Exec(`update documents set status = 'part', part_from = 'filed', part_of = $2, part_no = $3, part_copy = $4 where id = $1`, id, whole, n, duplicate)
	}
	behind(part, 1, false)
	behind(second, 2, true)
	see := func(id model.ID, want string, none ...string) {
		t.Helper()
		w.call(anna, w.chat(anna, "ask"), tools.Get, args{"document_id": id})
		if want != "" && !w.Fake.Saw(want) {
			t.Errorf("%s: %s is missing", id, want)
		}
		for _, s := range none {
			if w.Fake.Saw(s) {
				t.Errorf("%s: %s", id, s)
			}
		}
	}
	see(whole, `\"title\":\"Seite Eins\",\"as\":\"part of this one\"`)
	see(whole, `\"title\":\"Kopie\",\"as\":\"duplicate behind this one\"`)
	see(part, `\"title\":\"Akte\",\"as\":\"joined document that contains this one\"`, "Kopie")
	see(second, `\"title\":\"Akte\",\"as\":\"in front, this one is its duplicate\"`, "Seite Eins")
	see(single, "Notiz", strings.Split(`\"related\" suggested_tags\" shared_with\" offered_to\" \"links\" \"reminders\"`, " ")...)

	// The subject of a mail that is closed to the AI is no title.
	w.Exec(`update documents set source = '{"subject":"Seite Eins"}' where id = $1`, part)
	w.Exec(`insert into document_mails (archive, mail, document_id) values ($1, 'key:1', $2), ($1, 'key:1', $3)`, anna.Tenant, part, single)
	c := w.chat(anna, "ask")
	w.call(anna, c, tools.Get, args{"document_id": whole})
	w.saw("open mail", map[string]bool{"Seite Eins": true, "mail_title": false})
	if n := dbtest.Get[int](w.Env, `select count(*) from chat_messages where trace -> 'names' @> jsonb_build_array(jsonb_build_object('kind', 'mail', 'name', $1::text))`, string(part)); n != 1 {
		t.Error("the answer does not know that it comes from a mail")
	}
	w.NoAI(single)
	w.call(anna, c, tools.ListReminders, args{})
	w.saw("closed since", map[string]bool{"Seite Eins": false, "(no title)": true, string(part): true})
	see(whole, "(no title)", "Seite Eins")
}
