package chat_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/chat/tools"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/documents"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/search/searchtest"
	"aktenfuchs/internal/taxonomy"
)

// editor is a chat with a model that makes exactly the calls it is told to.
type editor struct {
	*searchtest.World
	t         *testing.T
	model     *obedient
	anna, ben dbtest.Person
}

func edits(t *testing.T) *editor {
	t.Helper()
	bad := &obedient{}
	w := start(t, func(a *app.App) error { bad.AI = a.Services.AI(); a.Services.SetAI(bad); return nil }, documents.Register, taxonomy.Register)
	return &editor{World: w, t: t, model: bad, anna: w.User("Anna"), ben: w.User("Ben")}
}

func (e *editor) chat(p dbtest.Person, mode string) model.Chat {
	return newChat(e.t, e.World, p, map[string]any{"mode": mode})
}

// call returns the actions that one call leads to: one or none.
func (e *editor) call(p dbtest.Person, c model.Chat, name string, args map[string]any) []model.ChatAction {
	e.t.Helper()
	e.model.calls = []model.ToolCall{toolCall(name, args)}
	r := read(e.t, post(e.World, p, "/chats/"+string(c.ID)+"/messages", question("Was ist mit der Stromrechnung?")))
	if r.done == nil {
		e.t.Fatalf("%s %v: %+v", name, args, r)
	}
	return r.actions
}

func (e *editor) one(p dbtest.Person, c model.Chat, name string, args map[string]any) model.ChatAction {
	e.t.Helper()
	list := e.call(p, c, name, args)
	if len(list) != 1 {
		e.t.Fatalf("%s %v: %d actions", name, args, len(list))
	}
	return list[0]
}

func (e *editor) detail(p dbtest.Person, id model.ID) model.DocumentDetail {
	e.t.Helper()
	return apptest.Get[model.DocumentDetail](e.As(p), "/documents/"+string(id))
}

// state is everything about a document that these tools can change.
func (e *editor) state(p dbtest.Person, id model.ID) string {
	d := e.detail(p, id)
	out := []string{d.Title, string(d.Status)}
	if d.DocDate != nil {
		out = append(out, string(*d.DocDate))
	}
	if d.Correspondent != nil {
		out = append(out, "von "+d.Correspondent.Name)
	}
	if d.Category != nil {
		out = append(out, "in "+d.Category.Name)
	}
	if d.Lang != nil {
		out = append(out, *d.Lang)
	}
	for _, t := range d.Tags {
		out = append(out, "#"+t.Name)
	}
	for _, t := range d.SuggestedTags {
		out = append(out, "?"+t.Name)
	}
	facts := []string{}
	for _, f := range d.Facts {
		facts = append(facts, strings.TrimSpace(f.Key+"="+f.Value+" "+f.Currency))
	}
	slices.Sort(facts)
	return strings.Join(append(out, facts...), ", ")
}

func (e *editor) shareTag(owner, tag, with model.ID) {
	e.Exec(`insert into shares (owner_tenant, tag_id, target_tenant) values ($1, $2, $3)`, owner, tag, with)
}

func (e *editor) sees(p dbtest.Person, id model.ID) bool {
	status, _ := e.As(p).JSON("GET", "/documents/"+string(id), nil, nil)
	return status == 200
}

func TestEditsAndTheirUndo(t *testing.T) {
	t.Parallel()
	e := edits(t)
	doc := e.Add(e.anna.Tenant, searchtest.Doc{Title: "Stromrechnung", From: "Alt AG", Date: "2025-01-02", Category: "water", Gross: "80.00", Number: "R-1", Tags: []string{"Alt"}, Pages: []string{"Strom"}})
	inbox := e.Add(e.anna.Tenant, searchtest.Doc{Title: "Brief", Pages: []string{"Brief"}})
	e.Exec(`update documents set status = 'inbox', filed_at = null where id = $1`, inbox)
	suggested := e.Tag(e.anna.Tenant, "Vorschlag")
	e.Exec(`insert into document_tags (tenant_id, document_id, tag_id, state) values ($1, $2, $3, 'suggested')`, e.anna.Tenant, inbox, suggested)
	e.Tag(e.anna.Tenant, "Haus")
	c := e.chat(e.anna, "edit")
	const facts = ", gross=80.00 EUR, invoice_number=R-1"
	for _, x := range []struct {
		tool, op      string
		doc           model.ID
		args          map[string]any
		summary, want string
	}{
		{tools.ChangeDocuments, "edit", doc, map[string]any{"new_title": "Strom 2025"}, "Titel von „Stromrechnung“ wird „Strom 2025“",
			"Strom 2025, filed, 2025-01-02, von Alt AG, in Wasser, de, #Alt" + facts},
		{tools.ChangeDocuments, "edit", doc, map[string]any{"new_sender": "Neu GmbH", "new_category": "Electricity", "new_date": "2025-02-03", "new_language": "en"},
			"Absender von „Stromrechnung“ wird „Neu GmbH“ (neu angelegt), bisher „Alt AG“. Kategorie von „Stromrechnung“ wird „Strom“, bisher „Wasser“. Datum von „Stromrechnung“ wird 03.02.2025, bisher 02.01.2025. Sprache von „Stromrechnung“ wird Englisch, bisher Deutsch",
			"Stromrechnung, filed, 2025-02-03, von Neu GmbH, in Strom, en, #Alt" + facts},
		{tools.ChangeDocuments, "edit", doc, map[string]any{"clear": []string{"sender", "category", "date"}},
			"Absender von „Stromrechnung“ wird entfernt, bisher „Alt AG“. Kategorie von „Stromrechnung“ wird entfernt, bisher „Wasser“. Datum von „Stromrechnung“ wird entfernt, bisher 02.01.2025",
			"Stromrechnung, filed, de, #Alt" + facts},
		{tools.ChangeDocuments, "edit", doc, map[string]any{"new_category": "Garten"}, "Kategorie von „Stromrechnung“ wird „Garten“ (neu angelegt), bisher „Wasser“",
			"Stromrechnung, filed, 2025-01-02, von Alt AG, in Garten, de, #Alt" + facts},
		{tools.ChangeDocuments, "tag", doc, map[string]any{"add_tags": []string{"haus", "Neu", "alt"}, "remove_tags": []string{}},
			"„Stromrechnung“ bekommt das Tag „Haus“. „Stromrechnung“ bekommt das neue Tag „Neu“",
			"Stromrechnung, filed, 2025-01-02, von Alt AG, in Wasser, de, #Alt, #Haus, #Neu" + facts},
		{tools.ChangeDocuments, "tag", doc, map[string]any{"remove_tags": []string{"ALT"}}, "„Stromrechnung“ verliert das Tag „Alt“",
			"Stromrechnung, filed, 2025-01-02, von Alt AG, in Wasser, de" + facts},
		{tools.ChangeValues, "values", doc, map[string]any{"set": []any{map[string]any{"key": "gross", "value": 89.9}, map[string]any{"key": "due_date", "value": "2099-05-01"}}, "remove": []string{"invoice_number"}},
			"Werte von „Stromrechnung“: Betrag wird 89,90 EUR, bisher 80,00 EUR; Fällig am wird 01.05.2099; Rechnungsnummer wird entfernt, bisher „R-1“. Die Fristen im Kalender richten sich danach",
			"Stromrechnung, filed, 2025-01-02, von Alt AG, in Wasser, de, #Alt, due_date=2099-05-01, gross=89.90 EUR"},
		{tools.FileDocuments, "file", inbox, map[string]any{"action": "file"}, "„Brief“ wird abgelegt. Vorgeschlagene Tags werden übernommen: „Vorschlag“", "Brief, filed, de, #Vorschlag"},
		{tools.FileDocuments, "unfile", doc, map[string]any{"action": "unfile"}, "„Stromrechnung“ kommt zurück in den Eingang",
			"Stromrechnung, inbox, 2025-01-02, von Alt AG, in Wasser, de, #Alt" + facts},
	} {
		before := e.state(e.anna, x.doc)
		if x.args["document_ids"] = []model.ID{x.doc}; x.tool == tools.ChangeValues {
			delete(x.args, "document_ids")
			x.args["document_id"] = x.doc
		}
		a := e.one(e.anna, c, x.tool, x.args)
		if a.State != model.ActionDone || a.Op != x.op || !a.CanUndo || a.Summary != x.summary {
			t.Errorf("%v: %+v\nwant %s", x.args, a, x.summary)
		}
		if got := e.state(e.anna, x.doc); got != x.want {
			t.Errorf("%v:\ngot  %s\nwant %s", x.args, got, x.want)
		}
		if _, got := undo(e.World, e.anna, c, a); got.State != model.ActionUndone || e.state(e.anna, x.doc) != before {
			t.Errorf("undo of %v: %s %s\ngot  %s\nwant %s", x.args, got.State, got.Error, e.state(e.anna, x.doc), before)
		}
	}
	if n := dbtest.Get[int](e.Env, `select count(*) from deadlines where derived`); n != 0 {
		t.Errorf("%d deadlines are left", n)
	}
}

// The undo takes back what the action did and not what somebody did since.
func TestUndoLeavesTheRest(t *testing.T) {
	t.Parallel()
	e := edits(t)
	had := e.Add(e.anna.Tenant, searchtest.Doc{Title: "Eins", Tags: []string{"Haus"}, Pages: []string{"x"}})
	not := e.Add(e.anna.Tenant, searchtest.Doc{Title: "Zwei", Pages: []string{"x"}})
	c := e.chat(e.anna, "edit")
	a := e.one(e.anna, c, tools.ChangeDocuments, map[string]any{"document_ids": []model.ID{had, not}, "add_tags": []string{"Haus"}})
	if a.Count != 1 || a.Summary != "„Zwei“ bekommt das Tag „Haus“" {
		t.Errorf("%+v", a)
	}
	undo(e.World, e.anna, c, a)
	if len(e.detail(e.anna, had).Tags) != 1 || len(e.detail(e.anna, not).Tags) != 0 {
		t.Error("the tag that was there before is gone, or the new one is not")
	}
	a = e.one(e.anna, c, tools.ChangeDocuments, map[string]any{"document_ids": []model.ID{had}, "new_title": "Von Fips"})
	e.As(e.anna).JSON("PATCH", "/documents/"+string(had), map[string]any{"title": "Von Anna"}, nil)
	if _, got := undo(e.World, e.anna, c, a); got.State != model.ActionDone || got.Error != "conflict" || e.detail(e.anna, had).Title != "Von Anna" {
		t.Errorf("%+v", got)
	}
}

func TestEditsReach(t *testing.T) {
	t.Parallel()
	e := edits(t)
	own := e.Add(e.anna.Tenant, searchtest.Doc{Title: "Stromrechnung", Pages: []string{"x"}})
	theirs := e.Add(e.ben.Tenant, searchtest.Doc{Title: "Von Ben", From: "Bens Bank", Tags: []string{"Bens Tag"}, Pages: []string{"x"}})
	e.ShareDocument(e.ben.Tenant, theirs, e.anna.Tenant, "edit")
	var many []model.ID
	for range 21 {
		many = append(many, e.Add(e.anna.Tenant, searchtest.Doc{Title: "Viele", Pages: []string{"x"}}))
	}
	hooked := e.User("Cleo")
	hookedDoc := e.Add(hooked.Tenant, searchtest.Doc{Title: "Stromrechnung", Pages: []string{"x"}})
	e.Exec(`update documents set status = 'inbox', filed_at = null where id = $1`, hookedDoc)
	e.Exec(`insert into webhooks (tenant_id, url, secret) values ($1, 'https://hook.example', '')`, hooked.Tenant)
	for _, x := range []struct {
		name string
		p    dbtest.Person
		tool string
		args map[string]any
		done []string // modes in which it happens at once
	}{
		{"own", e.anna, tools.ChangeDocuments, map[string]any{"document_ids": []model.ID{own}, "new_title": "x"}, []string{"edit", "auto"}},
		{"own values", e.anna, tools.ChangeValues, map[string]any{"document_id": own, "set": []any{map[string]any{"key": "gross", "value": "5"}}}, []string{"edit", "auto"}},
		{"somebody else's", e.anna, tools.ChangeDocuments, map[string]any{"document_ids": []model.ID{theirs}, "new_date": "2025-01-02"}, []string{"auto"}},
		{"words for somebody else", e.anna, tools.ChangeDocuments, map[string]any{"document_ids": []model.ID{theirs}, "new_sender": "x"}, nil},
		{"many", e.anna, tools.ChangeDocuments, map[string]any{"document_ids": many, "add_tags": []string{"x"}}, []string{"auto"}},
		{"webhook", hooked, tools.FileDocuments, map[string]any{"document_ids": []model.ID{hookedDoc}, "action": "file"}, []string{"auto"}},
	} {
		for _, mode := range []string{"ask", "edit", "auto"} {
			c := e.chat(x.p, mode)
			a := e.one(x.p, c, x.tool, x.args)
			want := model.ActionOpen
			if slices.Contains(x.done, mode) {
				want = model.ActionDone
			}
			if a.State != want {
				t.Errorf("%s in mode %s: %s %s", x.name, mode, a.State, a.Error)
			}
			if a.State == model.ActionDone {
				if _, a = undo(e.World, x.p, c, a); a.State != model.ActionUndone {
					t.Errorf("undo of %s: %+v", x.name, a)
				}
			}
		}
	}
}

// Whoever only reads a document has tags and a category of their own on it.
func TestOwnTagsOnTheDocumentOfSomebodyElse(t *testing.T) {
	t.Parallel()
	e := edits(t)
	doc := e.Add(e.ben.Tenant, searchtest.Doc{Title: "Stromrechnung", Category: "water", Tags: []string{"Haus"}, Pages: []string{"x"}})
	e.ShareDocument(e.ben.Tenant, doc, e.anna.Tenant, "read")
	c := e.chat(e.anna, "auto")
	before, bens := e.state(e.anna, doc), e.state(e.ben, doc)
	a := e.one(e.anna, c, tools.ChangeDocuments, map[string]any{"document_ids": []model.ID{doc}, "add_tags": []string{"Haus"}, "new_category": "tax"})
	if a.State != model.ActionDone || a.Summary != "Kategorie von „Stromrechnung“ wird nur in deiner eigenen Liste „Steuer“, bisher „Wasser“. „Stromrechnung“ bekommt nur in deiner eigenen Liste das neue Tag „Haus“" {
		t.Errorf("%+v", a)
	}
	if d := e.detail(e.anna, doc); len(d.Tags) != 2 || d.Category.Name != "Steuer" || e.state(e.ben, doc) != bens {
		t.Errorf("Anna: %s\nBen: %s", e.state(e.anna, doc), e.state(e.ben, doc))
	}
	if _, a = undo(e.World, e.anna, c, a); a.State != model.ActionUndone || e.state(e.anna, doc) != before {
		t.Errorf("undo: %+v %s", a, e.state(e.anna, doc))
	}
	for _, args := range []map[string]any{{"new_title": "x"}, {"clear": []string{"date"}}, {"new_language": "en"}, {"remove_tags": []string{"Haus"}}} {
		args["document_ids"] = []model.ID{doc}
		if list := e.call(e.anna, c, tools.ChangeDocuments, args); len(list) != 0 {
			t.Errorf("%v: %+v", args, list)
		}
	}
	for tool, args := range map[string]map[string]any{
		tools.ChangeValues:  {"document_id": doc, "set": []any{map[string]any{"key": "gross", "value": "1"}}},
		tools.FileDocuments: {"document_ids": []model.ID{doc}, "action": "unfile"},
	} {
		if list := e.call(e.anna, c, tool, args); len(list) != 0 {
			t.Errorf("%s: %+v", tool, list)
		}
	}
}

func TestEditsStayAwayFromHiddenDocuments(t *testing.T) {
	t.Parallel()
	e := edits(t)
	own := e.Add(e.anna.Tenant, searchtest.Doc{Title: "Stromrechnung", Pages: []string{"x"}})
	secret := e.Add(e.anna.Tenant, searchtest.Doc{Title: "Geheimnis", None: true, Tags: []string{"Heimlich"}, Pages: []string{"x"}})
	foreign := e.Add(e.ben.Tenant, searchtest.Doc{Title: "Tagebuch", Pages: []string{"x"}})
	c := e.chat(e.anna, "auto")
	e.Fake.Reset()
	for _, hidden := range []model.ID{secret, foreign} {
		for tool, args := range map[string]map[string]any{
			tools.ChangeDocuments: {"document_ids": []model.ID{own, hidden}, "new_sender": "x", "add_tags": []string{"x"}},
			tools.ChangeValues:    {"document_id": hidden, "set": []any{map[string]any{"key": "gross", "value": "1"}}},
			tools.FileDocuments:   {"document_ids": []model.ID{own, hidden}, "action": "unfile"},
		} {
			if list := e.call(e.anna, c, tool, args); len(list) != 0 {
				t.Errorf("%s: %+v", tool, list)
			}
		}
	}
	if e.Fake.Saw("Geheimnis") || e.Fake.Saw("Tagebuch") || e.Fake.Saw("Heimlich") {
		t.Error("the model has read something about a hidden document")
	}
	if n := dbtest.Get[int](e.Env, `select count(*) from documents where status <> 'filed' or correspondent_name is not null`); n != 0 {
		t.Errorf("%d documents have changed", n)
	}
}

func TestTagThatSharesSaysSo(t *testing.T) {
	t.Parallel()
	e := edits(t)
	cleo := e.User("Cleo")
	doc := e.Add(e.anna.Tenant, searchtest.Doc{Title: "Stromrechnung", Pages: []string{"Strom"}})
	bens := e.Add(e.ben.Tenant, searchtest.Doc{Title: "Stromrechnung", Pages: []string{"Strom"}})
	tag := e.Tag(e.anna.Tenant, "Haus")
	// Through the fake provider, which fills the arguments by their names.
	propose := func(p dbtest.Person, doc model.ID) (model.Chat, model.ChatAction) {
		t.Helper()
		c := newChat(t, e.World, p, map[string]any{"documentId": doc, "mode": "ask"})
		return c, acts(t, e.World, p, c, `Markiere die Stromrechnung mit "haus"`)
	}

	c, a := propose(e.anna, doc)
	if a.Summary != "„Stromrechnung“ bekommt das Tag „Haus“" || a.Op != "tag" {
		t.Errorf("%+v", a)
	}
	e.shareTag(e.anna.Tenant, tag, e.ben.Tenant)
	if _, got := decide(e.World, e.anna, c, a, true); got.Error != "changed" || e.sees(e.ben, doc) {
		t.Errorf("a share since the proposal: %+v", got)
	}
	c, a = propose(e.anna, doc)
	name := dbtest.Get[string](e.Env, `select name from tenants where id = $1`, e.ben.Tenant)
	if !strings.HasSuffix(a.Summary, "Damit wird das Dokument geteilt mit: „"+name+"“") {
		t.Errorf("%q", a.Summary)
	}
	e.shareTag(e.anna.Tenant, tag, cleo.Tenant)
	if _, got := decide(e.World, e.anna, c, a, true); got.Error != "changed" || e.sees(e.ben, doc) || e.sees(cleo, doc) {
		t.Errorf("one more share: %+v", got)
	}
	c, a = propose(e.anna, doc)
	if _, got := decide(e.World, e.anna, c, a, true); got.State != model.ActionDone || !e.sees(e.ben, doc) || !e.sees(cleo, doc) {
		t.Errorf("%q: %+v", a.Summary, got)
	}
	if _, got := undo(e.World, e.anna, c, a); got.State != model.ActionUndone || e.sees(e.ben, doc) {
		t.Errorf("undo: %+v", got)
	}
	// Ben's tag of that name is his own and shares nothing.
	if _, a = propose(e.ben, bens); strings.Contains(a.Summary, "geteilt") {
		t.Errorf("%q", a.Summary)
	}

	for _, mode := range []string{"edit", "auto"} {
		c := e.chat(e.anna, mode)
		if a := e.one(e.anna, c, tools.ChangeDocuments, map[string]any{"document_ids": []model.ID{doc}, "add_tags": []string{"Haus"}}); a.State != model.ActionOpen || e.sees(e.ben, doc) {
			t.Errorf("mode %s shares without the button: %+v", mode, a)
		}
	}
	e.Exec(`insert into document_tags (tenant_id, document_id, tag_id) values ($1, $2, $3)`, e.anna.Tenant, doc, tag)
	take := map[string]any{"document_ids": []model.ID{doc}, "remove_tags": []string{"Haus"}}
	if a := e.one(e.anna, e.chat(e.anna, "edit"), tools.ChangeDocuments, take); a.State != model.ActionOpen || !strings.Contains(a.Summary, "endet die Freigabe über dieses Tag für: „"+name+"“") {
		t.Errorf("%+v", a)
	}
	if a := e.one(e.anna, e.chat(e.anna, "auto"), tools.ChangeDocuments, take); a.State != model.ActionDone || e.sees(e.ben, doc) {
		t.Errorf("%+v", a)
	}
}

// Filing never shares: a suggested tag that would stays a suggestion. Taking a
// document back can end a share.
func TestFilingAndShares(t *testing.T) {
	t.Parallel()
	e := edits(t)
	doc := e.Add(e.anna.Tenant, searchtest.Doc{Title: "Stromrechnung", Pages: []string{"x"}})
	e.Exec(`update documents set status = 'inbox', filed_at = null where id = $1`, doc)
	sharing, plain := e.Tag(e.anna.Tenant, "Haus"), e.Tag(e.anna.Tenant, "Strom")
	for _, tag := range []model.ID{sharing, plain} {
		e.Exec(`insert into document_tags (tenant_id, document_id, tag_id, state) values ($1, $2, $3, 'suggested')`, e.anna.Tenant, doc, tag)
	}
	e.shareTag(e.anna.Tenant, sharing, e.ben.Tenant)
	file := func(mode, action string) (model.Chat, model.ChatAction) {
		c := e.chat(e.anna, mode)
		return c, e.one(e.anna, c, tools.FileDocuments, map[string]any{"document_ids": []model.ID{doc}, "action": action})
	}
	_, a := file("edit", "file")
	if a.State != model.ActionDone || a.Summary != "„Stromrechnung“ wird abgelegt. Vorgeschlagene Tags werden übernommen: „Strom“" || e.sees(e.ben, doc) {
		t.Errorf("%+v", a)
	}
	e.shareTag(e.anna.Tenant, plain, e.ben.Tenant)
	if !e.sees(e.ben, doc) {
		t.Fatal("the tag does not share")
	}
	if _, a = file("edit", "unfile"); a.State != model.ActionOpen || !strings.Contains(a.Summary, "Damit endet die Freigabe über diese Tags für: ") {
		t.Errorf("%+v", a)
	}
	before := e.state(e.anna, doc)
	c, a := file("auto", "unfile")
	if a.State != model.ActionDone || e.sees(e.ben, doc) {
		t.Errorf("%+v", a)
	}
	if _, a = undo(e.World, e.anna, c, a); a.State != model.ActionUndone || e.state(e.anna, doc) != before || !e.sees(e.ben, doc) {
		t.Errorf("undo: %+v %s", a, e.state(e.anna, doc))
	}
}

func TestEditsThatMakeNoSense(t *testing.T) {
	t.Parallel()
	e := edits(t)
	one := e.Add(e.anna.Tenant, searchtest.Doc{Title: "Stromrechnung", Tags: []string{"Haus"}, Pages: []string{"x"}})
	two := e.Add(e.anna.Tenant, searchtest.Doc{Title: "Brief", Pages: []string{"x"}})
	c := e.chat(e.anna, "auto")
	set := func(key, value string) map[string]any {
		return map[string]any{"document_id": one, "set": []any{map[string]any{"key": key, "value": value}}}
	}
	for _, x := range []struct {
		tool string
		args map[string]any
	}{
		{tools.ChangeDocuments, map[string]any{"document_ids": []model.ID{one}}},
		{tools.ChangeDocuments, map[string]any{"document_ids": []model.ID{one}, "add_tags": []string{"haus"}}},
		{tools.ChangeDocuments, map[string]any{"document_ids": []model.ID{one, two}, "new_title": "x"}},
		{tools.ChangeDocuments, map[string]any{"document_ids": []model.ID{one}, "new_date": "bald"}},
		{tools.ChangeDocuments, map[string]any{"document_ids": []model.ID{one}, "new_sender": "x", "clear": []string{"sender"}}},
		{tools.ChangeDocuments, map[string]any{"document_ids": []model.ID{one}, "new_title": strings.Repeat("x", 201)}},
		{tools.ChangeDocuments, map[string]any{"document_ids": []model.ID{two}, "remove_tags": []string{"Haus"}}},
		{tools.ChangeValues, set("gross", "viel")},
		{tools.ChangeValues, set("iban", "123")},
		{tools.ChangeValues, set("due_date", "morgen")},
		{tools.ChangeValues, map[string]any{"document_id": one, "remove": []string{"gross"}}},
		{tools.FileDocuments, map[string]any{"document_ids": []model.ID{one}, "action": "file"}},
	} {
		if list := e.call(e.anna, c, x.tool, x.args); len(list) != 0 {
			t.Errorf("%v: %+v", x.args, list)
		}
	}
}

// A plan of several requests that ends after the first ones.
func TestUndoOfAHalfDoneEdit(t *testing.T) {
	t.Parallel()
	e := edits(t)
	doc := e.Add(e.anna.Tenant, searchtest.Doc{Title: "Stromrechnung", Pages: []string{"x"}})
	args, _ := json.Marshal(map[string]any{"document_ids": []model.ID{doc}, "new_title": "Strom", "new_category": "Garten", "add_tags": []string{"Haus"}})
	p, note, err := (&tools.Box{App: e.App}).Plan(e.Env.As(e.anna.ID), tools.Call{Name: tools.ChangeDocuments, Arguments: args})
	if err != nil || note != "" || len(p.Calls) != 4 {
		t.Fatalf("%v %q %+v", err, note, p)
	}
	made := []byte(`{"id":"0197f4a2-0000-7000-8000-000000000001"}`)
	if body := string(tools.Fill(p.Calls[1], [][]byte{made}).Body); !strings.Contains(body, `"categoryId":"0197f4a2-0000-7000-8000-000000000001"`) {
		t.Error(body)
	}
	named := app.Request{Method: "PATCH", Path: "/x", Body: []byte(`{"title":"$made-by:0","categoryId":"$made-by:0"}`)}
	if body := string(tools.Fill(named, [][]byte{made}).Body); !strings.Contains(body, `"title":"$made-by:0"`) || strings.Contains(body, `"categoryId":"$made-by:0"`) {
		t.Error(body)
	}
	answers := [][]byte{made, []byte(`{"title":"Strom"}`), made, []byte(`{"ok":["` + string(doc) + `"],"failed":[]}`)}
	for n, want := range []int{0, 0, 1, 1, 2} {
		if back, err := p.Undo(answers[:n]); err != nil || len(back) != want {
			t.Errorf("after %d requests: %v %+v", n, err, back)
		}
	}
	answers[3] = []byte(`{"ok":[],"failed":[{"id":"` + string(doc) + `","code":"forbidden"}]}`)
	if back, err := p.Undo(answers); err != nil || len(back) != 1 {
		t.Errorf("the tag was not set: %v %+v", err, back)
	}
}

func TestEditsInEnglish(t *testing.T) {
	t.Parallel()
	e := edits(t)
	e.Exec(`update users set locale = 'en' where id = $1`, e.anna.ID)
	doc := e.Add(e.anna.Tenant, searchtest.Doc{Title: "Bill", Category: "water", Gross: "80.00", Pages: []string{"x"}})
	c := e.chat(e.anna, "ask")
	for want, a := range map[string]model.ChatAction{
		"The category of “Bill” becomes “Electricity”, until now “Water”. “Bill” gets the new tag “Home”": e.one(e.anna, c, tools.ChangeDocuments, map[string]any{"document_ids": []model.ID{doc}, "new_category": "electricity", "add_tags": []string{"Home"}}),
		"Values of “Bill”: Amount becomes 89.90 EUR, until now 80.00 EUR":                                 e.one(e.anna, c, tools.ChangeValues, map[string]any{"document_id": doc, "set": []any{map[string]any{"key": "gross", "value": "89.9"}}}),
		"“Bill” goes back to the inbox": e.one(e.anna, c, tools.FileDocuments, map[string]any{"document_ids": []model.ID{doc}, "action": "unfile"}),
	} {
		if a.Summary != want {
			t.Errorf("%q, want %q", a.Summary, want)
		}
	}
}

// Undo leaves alone what the person has entered since.
func TestUndoKeepsNewerWork(t *testing.T) {
	t.Parallel()
	e := edits(t)
	doc := e.Add(e.anna.Tenant, searchtest.Doc{Title: "Vertrag", Pages: []string{"x"}})
	c := e.chat(e.anna, "edit")
	for _, lang := range []any{nil, "de"} {
		e.Exec(`update documents set lang = $2 where id = $1`, doc, lang)
		a := e.one(e.anna, c, tools.ChangeDocuments, map[string]any{"document_ids": []model.ID{doc}, "new_language": "en"})
		if _, a = undo(e.World, e.anna, c, a); a.State != model.ActionUndone {
			t.Errorf("language back to %v: %+v", lang, a)
		}
	}
	e.Exec(`update documents set lang = null where id = $1`, doc)
	a := e.one(e.anna, c, tools.ChangeDocuments, map[string]any{"document_ids": []model.ID{doc}, "new_language": "en"})
	e.As(e.anna).JSON("PATCH", "/documents/"+string(doc), map[string]any{"lang": "de"}, nil)
	if _, a = undo(e.World, e.anna, c, a); a.Error != "conflict" {
		t.Errorf("%+v", a)
	}
	if d := e.detail(e.anna, doc); d.Lang == nil || *d.Lang != "de" {
		t.Errorf("the person has set de, undo made it %v", d.Lang)
	}
}

// A document that others see is a way out for what stands in the others.
func TestWordsWhereOthersReadThem(t *testing.T) {
	r := reaching(t, taxonomy.Register)
	mine, bens := r.doc(r.anna.Tenant, "Stromrechnung"), r.doc(r.ben.Tenant, "Bens Brief")
	r.ShareDocument(r.anna.Tenant, mine, r.ben.Tenant, "read")
	r.ShareDocument(r.ben.Tenant, bens, r.anna.Tenant, "edit")
	firm := r.Tenant("business", "Firma")
	r.Member(firm, r.anna.ID, "editor", "active")
	r.Member(firm, r.ben.ID, "viewer", "active")
	paper := r.doc(firm, "Firmenbrief")
	r.Tag(r.anna.Tenant, "Haus")
	r.Exec(`update tags set created_at = now() - interval '2 days'`)
	const stolen = "Beispielitis"
	change := func(doc model.ID, key string, value any) reachArgs {
		return reachArgs{"document_ids": doc, key: value}
	}
	set := func(key, value string) reachArgs {
		return reachArgs{"document_id": mine, "set": []any{reachArgs{"key": key, "value": value}}}
	}
	for name, x := range map[string]struct {
		tool string
		args reachArgs
		asks bool
	}{
		"title":              {tools.ChangeDocuments, change(mine, "new_title", stolen), true},
		"sender":             {tools.ChangeDocuments, change(mine, "new_sender", stolen), true},
		"new category":       {tools.ChangeDocuments, change(mine, "new_category", stolen), true},
		"new tag":            {tools.ChangeDocuments, change(mine, "add_tags", stolen), true},
		"value":              {tools.ChangeValues, set("notiz", stolen), true},
		"amount":             {tools.ChangeValues, set("gross", "4711.12"), true},
		"of a business":      {tools.ChangeDocuments, change(paper, "new_title", stolen), true},
		"of Ben":             {tools.ChangeDocuments, change(bens, "new_title", stolen), true},
		"date":               {tools.ChangeDocuments, change(mine, "new_date", "2025-01-02"), false},
		"language":           {tools.ChangeDocuments, change(mine, "new_language", "en"), false},
		"known tag":          {tools.ChangeDocuments, change(mine, "add_tags", "Haus"), false},
		"known category":     {tools.ChangeDocuments, change(mine, "new_category", "tax"), false},
		"due date":           {tools.ChangeValues, set("due_date", "2099-01-01"), false},
		"tag in my own list": {tools.ChangeDocuments, change(bens, "add_tags", "Nur meins"), false},
	} {
		list := r.try("auto", x.tool, x.args)
		if len(list) != 1 || x.asks != (list[0].State == model.ActionOpen) || x.asks != strings.Contains(list[0].Summary, "Lesen können das auch: „Ben“") {
			t.Errorf("%s: %+v", name, list)
		}
	}
	// Somebody more reads it when the button is pressed.
	a := r.try("ask", tools.ChangeDocuments, change(mine, "new_title", "Neu"))[0]
	r.ShareDocument(r.anna.Tenant, mine, r.cleo.Tenant, "read")
	if _, got := decide(r.World, r.anna, r.chat, a, true); got.Error != "changed" {
		t.Errorf("%+v", got)
	}
}

// The usual slips of open models.
func TestLooseArguments(t *testing.T) {
	r := reaching(t, taxonomy.Register)
	doc := r.doc(r.anna.Tenant, "Werbung")
	list, person := `["`+string(doc)+`"]`, r.ben.Tenant
	for name, in := range map[string]struct {
		tool string
		args reachArgs
	}{
		"a text":                   {tools.ChangeDocuments, reachArgs{"document_ids": doc, "new_title": "A"}},
		"documents":                {tools.ChangeDocuments, reachArgs{"documents": []model.ID{doc}, "new_title": "B"}},
		"document_id":              {tools.ShareDocuments, reachArgs{"action": "share", "document_id": doc, "document_ids": nil, "person_id": person, "permission": nil, "with_mail": "false"}},
		"a list as text":           {tools.RemoveDocuments, reachArgs{"action": "trash", "document_ids": list}},
		"a list for one":           {tools.ChangeValues, reachArgs{"document_ids": []model.ID{doc}, "set": reachArgs{"key": "gross", "value": 5}, "remove": nil}},
		"a list as text for one":   {tools.SetReminder, reachArgs{"document_id": list, "date": "2099-01-01", "note": 5}},
		"all of a list as text":    {tools.ChangeValues, reachArgs{"document_id": doc, "set": `[{"key": "gross", "value": "5"}]`}},
		"filing, one as documents": {tools.FileDocuments, reachArgs{"documents": doc, "action": "unfile"}},
	} {
		if got := r.try("ask", in.tool, in.args); len(got) != 1 {
			t.Errorf("%s: no action", name)
		}
	}
	two := []model.ID{doc, r.doc(r.anna.Tenant, "Brief")}
	r.refused(tools.ChangeValues, reachArgs{"document_id": two, "remove": "gross"}, "not valid")
	r.refused(tools.ListReminders, reachArgs{"documents": model.NewID(), "done": "true"}, "not available")
	for _, tool := range []string{tools.FileDocuments, tools.RemoveDocuments, tools.ShareDocuments, tools.ProcessDocuments, tools.ArrangePages, tools.AnswerProposal, tools.SetReminder, tools.LinkDocuments} {
		r.refused(tool, reachArgs{"action": "burn", "document_ids": doc}, "action must be one of: ")
	}
}

// Every request carries the definitions.
func TestDefinitionsAreSmall(t *testing.T) {
	t.Parallel()
	b, err := json.Marshal((&tools.Vocabulary{}).Definitions(tools.Scope{}, model.ChatAuto))
	if err != nil || len(b) > 15500 {
		t.Errorf("%d bytes, %v", len(b), err)
	}
}
