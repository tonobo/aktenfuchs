package chat_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"slices"
	"strings"
	"testing"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/chat/tools"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/fakeai"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/modules"
	"aktenfuchs/internal/search/searchtest"
)

// desk is the whole application with a model that does what the test says.
type desk struct {
	*searchtest.World
	t         *testing.T
	ai        *obedient
	anna, ben dbtest.Person
}

func newDesk(t *testing.T) *desk {
	t.Helper()
	t.Parallel()
	fake, err := fakeai.Start("127.0.0.1:0", fakeai.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(fake.Close)
	d := &desk{t: t, ai: &obedient{}}
	d.World = &searchtest.World{Fake: fake, T: t, Server: apptest.New(t, apptest.Options{Jobs: true, Config: fake.Configure, Modules: []func(*app.App) error{
		modules.Register, func(a *app.App) error { d.ai.AI = a.Services.AI(); a.Services.SetAI(d.ai); return nil }}})}
	d.anna, d.ben = d.User("Anna"), d.User("Ben")
	return d
}

// upload brings a real file, which the pages are taken from.
func (d *desk) upload(p dbtest.Person, title string, pages ...string) model.ID {
	d.t.Helper()
	for i := range pages {
		pages[i] = title + "\n" + pages[i]
	}
	data, err := fakeai.ScanPDF(pages...)
	if err != nil {
		d.t.Fatal(err)
	}
	var b bytes.Buffer
	form := multipart.NewWriter(&b)
	_ = form.WriteField("tenantId", string(p.Tenant))
	part, _ := form.CreateFormFile("file", title+".pdf")
	_, _ = part.Write(data)
	_ = form.Close()
	resp := d.As(p).Request("POST", "/documents", &b, http.Header{"Content-Type": {form.FormDataContentType()}})
	defer func() { _ = resp.Body.Close() }()
	var out model.IngestResult
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || len(out.Items) != 1 || out.Items[0].DocumentID == "" {
		d.t.Fatalf("upload: %d %v %+v", resp.StatusCode, err, out)
	}
	d.WaitForJobs()
	d.Exec(`update documents set title = $2 where id = $1`, out.Items[0].DocumentID, title)
	return out.Items[0].DocumentID
}

func (d *desk) get(p dbtest.Person, id model.ID) model.DocumentDetail {
	d.t.Helper()
	return apptest.Get[model.DocumentDetail](d.As(p), "/documents/"+string(id))
}

func (d *desk) status(id model.ID) string {
	return dbtest.Get[string](d.Env, `select status from documents where id = $1`, id)
}

// chat makes one for Anna.
func (d *desk) chat(mode string, more ...any) model.Chat {
	d.t.Helper()
	in := map[string]any{"mode": mode}
	for i := 0; i < len(more); i += 2 {
		in[more[i].(string)] = more[i+1]
	}
	return newChat(d.t, d.World, d.anna, in)
}

func (d *desk) call(c model.Chat, tool string, args map[string]any) []model.ChatAction {
	d.t.Helper()
	d.ai.calls = []model.ToolCall{toolCall(tool, args)}
	r := read(d.t, post(d.World, d.anna, "/chats/"+string(c.ID)+"/messages", question("Mach das bitte")))
	d.WaitForJobs()
	if r.done == nil {
		d.t.Fatalf("%v: %+v", args, r)
	}
	return r.actions
}

// does expects one action in this state.
func (d *desk) does(c model.Chat, tool string, args map[string]any, state model.ActionState, summary string) model.ChatAction {
	d.t.Helper()
	got := d.call(c, tool, args)
	if len(got) != 1 || got[0].State != state || !strings.Contains(got[0].Summary, summary) {
		d.t.Fatalf("%v: %+v", args, got)
	}
	return got[0]
}

func (d *desk) undo(c model.Chat, a model.ChatAction) {
	d.t.Helper()
	if status, got := undo(d.World, d.anna, c, a); !a.CanUndo || status != http.StatusOK || got.State != model.ActionUndone {
		d.t.Fatalf("undo of %s: %d %+v", a.Summary, status, got)
	}
	d.WaitForJobs()
}

func (d *desk) confirm(c model.Chat, a model.ChatAction) model.ChatAction {
	d.t.Helper()
	status, got := decide(d.World, d.anna, c, a, true)
	if status != http.StatusOK || got.State != model.ActionDone {
		d.t.Fatalf("%s: %d %+v", a.Summary, status, got)
	}
	d.WaitForJobs()
	return got
}

func ids(list ...model.ID) []model.ID { return list }

func TestPagesThroughTheChat(t *testing.T) {
	d := newDesk(t)
	bill, garden := d.upload(d.anna, "Stromrechnung", "eins", "zwei", "drei"), d.upload(d.anna, "Gartenplan", "Beete")
	c := d.chat("auto")
	arrange := func(action string, args map[string]any) map[string]any {
		args["action"] = action
		return args
	}
	live := func() int {
		return dbtest.Get[int](d.Env, `select count(*) from documents where status in ('inbox', 'filed')`)
	}

	join := arrange("merge", map[string]any{"document_ids": ids(garden, bill)})
	a := d.does(c, tools.ArrangePages, join, model.ActionDone, "„Gartenplan“ und „Stromrechnung“ werden in dieser Reihenfolge")
	whole := d.get(d.anna, garden).PartOf
	if whole == nil || a.Op != "merge" || a.Count != 2 {
		t.Fatalf("not joined: %+v", a)
	}
	if got := d.get(d.anna, whole.ID); got.PageCount != 4 || got.MadeOf[0].ID != garden {
		t.Errorf("joined: %+v", got.MadeOf)
	}
	d.undo(c, a)
	if d.status(bill) != "inbox" || d.status(garden) != "inbox" || d.status(whole.ID) != "trashed" {
		t.Error("the join was not undone")
	}
	d.does(c, tools.ArrangePages, join, model.ActionDone, "")
	whole = d.get(d.anna, garden).PartOf
	if a = d.does(c, tools.ArrangePages, arrange("apart", map[string]any{"document_ids": ids(whole.ID)}), model.ActionDone, "wird wieder getrennt: „Gartenplan“, „Stromrechnung“"); a.CanUndo || d.status(bill) != "inbox" {
		t.Errorf("apart: %+v", a)
	}

	// The second time the same pages come back out of the trash.
	split := arrange("split", map[string]any{"document_ids": ids(bill), "ranges": []any{map[string]int{"from": 1, "to": 2}}})
	for range 2 {
		a = d.does(c, tools.ArrangePages, split, model.ActionDone, "ein neues Dokument: Seiten 1–2. Nicht dabei: Seite 3.")
		if live() != 3 || d.get(d.anna, bill).PageCount != 3 {
			t.Errorf("split: %d documents", live())
		}
		d.undo(c, a)
		if live() != 2 {
			t.Errorf("split undone: %d documents", live())
		}
	}

	versions := func() int {
		return dbtest.Get[int](d.Env, `select max(version) from document_files where document_id = $1 and role = 'archive'`, bill)
	}
	before := versions()
	turn := []any{map[string]int{"page": 3, "degrees": 270}, map[string]int{"page": 1, "degrees": 90}}
	a = d.does(c, tools.ArrangePages, arrange("pages", map[string]any{"document_ids": ids(bill), "turn": turn}), model.ActionDone, "Seite 1 wird um 90° nach rechts gedreht und Seite 3 wird um 90° nach links gedreht")
	d.undo(c, a)
	if calls := dbtest.Get[string](d.Env, `select payload #>> '{plan,calls,0,body}' from chat_actions where id = $1`, a.ID); versions() < before+2 || !strings.Contains(calls, `"rotate": 270`) {
		t.Errorf("turned: version %d after %d, %s", versions(), before, calls)
	}
	a = d.does(c, tools.ArrangePages, arrange("pages", map[string]any{"document_ids": ids(bill), "remove": []int{3, 2}}), model.ActionOpen, "Seiten 2–3 werden gelöscht. Das lässt sich nicht rückgängig machen")
	_, a = decide(d.World, d.anna, c, a, true)
	if got := d.get(d.anna, bill).PageCount; got != 1 || a.CanUndo {
		t.Errorf("removed: %d pages, %+v", got, a)
	}

	// Smaller modes ask, and what makes no sense is not even proposed.
	d.does(d.chat("edit"), tools.ArrangePages, join, model.ActionOpen, "")
	for _, args := range []map[string]any{
		arrange("merge", map[string]any{"document_ids": ids(bill)}), arrange("split", map[string]any{"document_ids": ids(bill), "ranges": []any{map[string]int{"from": 1, "to": 9}}}),
		arrange("pages", map[string]any{"document_ids": ids(bill), "remove": []int{1}}), arrange("pages", map[string]any{"document_ids": ids(bill), "remove": []int{0}}),
		arrange("apart", map[string]any{"document_ids": ids(bill)}), arrange("burn", map[string]any{"document_ids": ids(bill)}),
	} {
		if got := d.call(c, tools.ArrangePages, args); len(got) != 0 {
			t.Errorf("%v: %+v", args, got)
		}
	}
}

// An offer that a join ends does not come back with an undo.
func TestAJoinThatEndsAnOffer(t *testing.T) {
	d := newDesk(t)
	list := ids(d.upload(d.anna, "Eins", "a"), d.upload(d.anna, "Zwei", "b"))
	if status, code := d.As(d.anna).JSON("POST", "/documents/"+string(list[0])+"/handover", map[string]any{"tenantId": d.ben.Tenant}, nil); status != http.StatusCreated {
		t.Fatal(status, code)
	}
	if a := d.does(d.chat("auto"), tools.ArrangePages, map[string]any{"action": "merge", "document_ids": list}, model.ActionDone, "„Eins“ angeboten ist, endet damit"); a.CanUndo {
		t.Errorf("%+v", a)
	}
}

func TestPapersOutOfReach(t *testing.T) {
	d := newDesk(t)
	add := func(p dbtest.Person, title string, none bool) model.ID {
		return d.Add(p.Tenant, searchtest.Doc{Title: title, None: none, Pages: []string{title, "Ende"}})
	}
	mine, other := add(d.anna, "Brief", false), add(d.anna, "Rechnung", false)
	secret, foreign, lent := add(d.anna, "Tagebuch", true), add(d.ben, "Bens Akte", false), add(d.ben, "Bens Plan", false)
	d.ShareDocument(d.ben.Tenant, lent, d.anna.Tenant, "edit")
	cut := []any{map[string]int{"from": 1, "to": 1}}
	c, one := d.chat("auto"), d.chat("auto", "documentId", mine)
	d.Fake.Reset()
	for _, id := range ids(secret, foreign, lent) {
		for _, args := range []map[string]any{
			{"action": "merge", "document_ids": ids(mine, id)}, {"action": "split", "document_ids": ids(id), "ranges": cut},
			{"action": "pages", "document_ids": ids(id), "remove": []int{1}}, {"action": "apart", "document_ids": ids(id)},
		} {
			if got := d.call(c, tools.ArrangePages, args); len(got) != 0 {
				t.Errorf("%v: %+v", args, got)
			}
		}
	}
	for _, args := range []map[string]any{{"action": "merge", "document_ids": ids(mine, other)}, {"action": "split", "document_ids": ids(other), "ranges": cut}} {
		if got := d.call(one, tools.ArrangePages, args); len(got) != 0 {
			t.Errorf("a chat about another document, %v: %+v", args, got)
		}
	}
	if d.Fake.Saw("Tagebuch") || d.Fake.Saw("Bens Akte") {
		t.Error("the model learns of a hidden document")
	}
	if n := dbtest.Get[int](d.Env, `select count(*) from documents where page_count = 2 and status = 'filed'`); n != 5 {
		t.Errorf("%d of 5 documents are as they were", n)
	}
}

func (d *desk) proposes(table string, list ...model.ID) (id model.ID) {
	if table == "duplicate_proposals" {
		slices.Sort(list)
	}
	return dbtest.Get[model.ID](d.Env, `insert into `+table+` (tenant_id, documents) select tenant_id, $1::uuid[] from documents where id = $2 returning id`, list, list[0])
}

func answer(action string, id model.ID) map[string]any {
	return map[string]any{"action": action, "id": id}
}

func TestDuplicatesThroughTheChat(t *testing.T) {
	d := newDesk(t)
	var text strings.Builder
	for i := range 80 {
		fmt.Fprintf(&text, "Posten%d kostet %d,50 Euro im Monat. ", i, i+10)
	}
	add := func(title string, none bool) model.ID {
		return d.Add(d.anna.Tenant, searchtest.Doc{Title: title, None: none, Pages: []string{text.String()}})
	}
	front, second := add("Stromrechnung", false), add("Stromscan", false)
	hidden := d.proposes("duplicate_proposals", add("Tagebuch", true), add("Tagebuchkopie", true))
	pair := d.proposes("duplicate_proposals", front, second)
	c := d.chat("auto")
	d.Fake.Reset()
	d.call(c, tools.ListProposals, map[string]any{})
	if !d.Fake.Saw(string(pair)) || !d.Fake.Saw("Stromscan") || d.Fake.Saw(string(hidden)) || d.Fake.Saw("Tagebuch") {
		t.Error("the list is not what the model may see")
	}
	if got := d.call(c, tools.AnswerProposal, answer("duplicate_refuse", hidden)); len(got) != 0 {
		t.Errorf("hidden: %+v", got)
	}
	if got := d.call(d.chat("auto", "documentId", front), tools.AnswerProposal, answer("duplicate_merge", pair)); len(got) != 0 {
		t.Errorf("a chat about one document: %+v", got)
	}

	merge := answer("duplicate_merge", pair)
	merge["main"] = second
	d.does(d.chat("edit"), tools.AnswerProposal, merge, model.ActionOpen, "")
	a := d.does(c, tools.AnswerProposal, merge, model.ActionDone, "„Stromscan“ bleibt, und „Stromrechnung“ kommt als Duplikat dahinter")
	if got := d.get(d.anna, front); got.DuplicateOf != second {
		t.Errorf("merged: %+v", got.Document)
	}
	d.undo(c, a)
	if d.status(front) != "filed" {
		t.Error("the undo has not brought it back")
	}

	// Ben sees the main document only, and would see what it gets.
	open := func() model.ID { // it was asked anew
		return dbtest.Get[model.ID](d.Env, `select id from duplicate_proposals where $1 = any (documents)`, front)
	}
	share := d.ShareDocument(d.anna.Tenant, second, d.ben.Tenant, "read")
	merge["id"] = open()
	a = d.does(c, tools.AnswerProposal, merge, model.ActionOpen, "wer das Duplikat bisher nicht sieht: „Ben“")
	d.confirm(c, a)
	d.Revoke(share)
	for _, id := range ids(second, front) { // by the one in front, or by itself
		a = d.does(c, tools.AnswerProposal, answer("duplicate_separate", id), model.ActionDone, "„Stromrechnung“ steht nicht mehr als Duplikat hinter „Stromscan“")
		if a.CanUndo || d.status(front) != "filed" {
			t.Errorf("separate: %+v", a)
		}
		if id == second {
			merge["id"] = open()
			d.does(c, tools.AnswerProposal, merge, model.ActionDone, "")
		}
	}
	if a = d.does(c, tools.AnswerProposal, answer("duplicate_refuse", open()), model.ActionDone, "bleiben beide"); a.CanUndo {
		t.Errorf("refuse: %+v", a)
	}
	if n := dbtest.Get[int](d.Env, `select count(*) from duplicate_proposals`); n != 1 {
		t.Errorf("%d questions are left, not the hidden one", n)
	}
}

func TestStacksThroughTheChat(t *testing.T) {
	d := newDesk(t)
	one, two, three := d.upload(d.anna, "Eins", "a"), d.upload(d.anna, "Zwei", "b"), d.upload(d.anna, "Drei", "c")
	secret := d.Add(d.anna.Tenant, searchtest.Doc{Title: "Tagebuch", None: true, Pages: []string{"x"}})
	hidden, stack := d.proposes("stack_proposals", three, secret), d.proposes("stack_proposals", one, two, three)
	c := d.chat("auto")
	d.Fake.Reset()
	d.call(c, tools.ListProposals, map[string]any{})
	if !d.Fake.Saw(string(stack)) || d.Fake.Saw(string(hidden)) || d.Fake.Saw("Tagebuch") {
		t.Error("the list is not what the model may see")
	}
	if got := d.call(c, tools.AnswerProposal, answer("stack_join", hidden)); len(got) != 0 {
		t.Errorf("hidden: %+v", got)
	}

	d.does(d.chat("edit"), tools.AnswerProposal, answer("stack_join", stack), model.ActionOpen, "")
	a := d.does(c, tools.AnswerProposal, answer("stack_join", stack), model.ActionDone, "„Eins“, „Zwei“ und „Drei“ werden in dieser Reihenfolge")
	d.undo(c, a)
	isOpen := func() bool {
		return dbtest.Get[bool](d.Env, `select state = 'open' from stack_proposals where id = $1`, stack)
	}
	if d.status(one) != "inbox" || !isOpen() {
		t.Error("the join was not undone")
	}
	d.does(c, tools.AnswerProposal, answer("stack_join", stack), model.ActionDone, "")
	if a = d.does(c, tools.AnswerProposal, answer("stack_undo", stack), model.ActionDone, "ist dann wieder offen"); a.CanUndo || d.status(two) != "inbox" || !isOpen() {
		t.Errorf("stack_undo: %+v", a)
	}

	some := answer("stack_join", stack)
	some["document_ids"] = ids(two, one)
	a = d.does(c, tools.AnswerProposal, some, model.ActionDone, "Nicht dabei: „Drei“")
	if whole := d.get(d.anna, one).PartOf; whole == nil || d.get(d.anna, whole.ID).MadeOf[0].ID != two {
		t.Error("another order was not kept")
	}
	d.undo(c, a)
	if d.status(one) != "inbox" || d.status(two) != "inbox" {
		t.Error("the join of some was not undone")
	}

	again := d.proposes("stack_proposals", two, three)
	if a = d.does(c, tools.AnswerProposal, answer("stack_refuse", again), model.ActionDone, "gehören nicht zusammen"); a.CanUndo {
		t.Errorf("refuse: %+v", a)
	}
	if n := dbtest.Get[int](d.Env, `select count(*) from stack_proposals where id = $1`, again); n != 0 {
		t.Error("the question is still there")
	}
}

func TestHandoversThroughTheChat(t *testing.T) {
	d := newDesk(t)
	cleo := d.User("Cleo")
	offer := func(title string, to dbtest.Person) (h model.Handover) {
		doc := d.Add(d.ben.Tenant, searchtest.Doc{Title: title, Pages: []string{"x"}})
		if status, code := d.As(d.ben).JSON("POST", "/documents/"+string(doc)+"/handover", map[string]any{"tenantId": to.Tenant}, &h); status != http.StatusCreated {
			t.Fatal(status, code)
		}
		return h
	}
	first, second, other := offer("Kaufvertrag", d.anna), offer("Garantie", d.anna), offer("Nur Cleo", cleo)
	c := d.chat("auto")
	d.Fake.Reset()
	d.call(c, tools.ListProposals, map[string]any{})
	if !d.Fake.Saw(string(first.ID)) || !d.Fake.Saw("Ben") || d.Fake.Saw("Kaufvertrag") || d.Fake.Saw(string(first.DocumentID)) || d.Fake.Saw(string(other.ID)) {
		t.Error("the list is not what the model may see")
	}
	a := d.does(c, tools.AnswerProposal, answer("handover_accept", first.ID), model.ActionOpen, "Du nimmst „Kaufvertrag“ von „Ben“ an")
	owner := func(h model.Handover) model.ID {
		return dbtest.Get[model.ID](d.Env, `select tenant_id from documents where id = $1`, h.DocumentID)
	}
	if owner(first) != d.ben.Tenant {
		t.Error("accepted without the button")
	}
	if a = d.confirm(c, a); a.CanUndo || owner(first) != d.anna.Tenant {
		t.Errorf("accept: %+v", a)
	}
	a = d.does(c, tools.AnswerProposal, answer("handover_decline", second.ID), model.ActionOpen, "Du lehnst „Garantie“ von „Ben“ ab")
	if a = d.confirm(c, a); a.CanUndo || owner(second) != d.ben.Tenant {
		t.Errorf("decline: %+v", a)
	}
	for _, got := range [][]model.ChatAction{
		d.call(c, tools.AnswerProposal, answer("handover_accept", other.ID)), d.call(c, tools.AnswerProposal, answer("handover_accept", second.ID)),
		d.call(d.chat("auto", "documentId", first.DocumentID), tools.AnswerProposal, answer("handover_accept", other.ID)),
	} {
		if len(got) != 0 {
			t.Errorf("%+v", got)
		}
	}
	if d.Fake.Saw("Garantie") || d.Fake.Saw("Nur Cleo") {
		t.Error("the model learns what is offered")
	}
}

// Page numbers mean other pages once somebody has removed one.
func TestPagesOfAnotherVersion(t *testing.T) {
	d := newDesk(t)
	bill := d.upload(d.anna, "Stromrechnung", "eins", "zwei", "drei", "vier")
	turn := map[string]any{"action": "pages", "document_ids": ids(bill), "turn": []any{map[string]any{"page": "2", "degrees": "90"}}}
	remove := func() {
		t.Helper()
		if status, code := d.As(d.anna).JSON("POST", "/documents/"+string(bill)+"/pages", map[string]any{"ops": []any{map[string]any{"page": 1, "delete": true}}}, nil); status != http.StatusOK {
			t.Fatal(status, code)
		}
		d.WaitForJobs()
	}
	auto, asks := d.chat("auto"), d.chat("ask")
	a := d.does(auto, tools.ArrangePages, turn, model.ActionDone, "")
	late := d.does(asks, tools.ArrangePages, turn, model.ActionOpen, "")
	cut := d.does(asks, tools.ArrangePages, map[string]any{"action": "split", "document_ids": ids(bill), "ranges": []any{map[string]int{"from": 1, "to": 1}}}, model.ActionOpen, "Nicht dabei: Seiten 2–4.")
	remove()
	if _, a = undo(d.World, d.anna, auto, a); a.State == model.ActionUndone || a.Error != "conflict" {
		t.Errorf("undo: %+v", a)
	}
	for _, x := range []model.ChatAction{late, cut} {
		if _, got := decide(d.World, d.anna, asks, x, true); got.Error != "changed" {
			t.Errorf("late: %+v", got)
		}
	}
}

func TestSplitThatBringsBackAPiece(t *testing.T) {
	d := newDesk(t)
	doc := d.upload(d.anna, "Vertrag", "eins", "zwei")
	c := d.chat("auto")
	split := map[string]any{"action": "split", "document_ids": ids(doc), "ranges": []any{map[string]any{"from": 2, "to": 2}}}
	if a := d.does(c, tools.ArrangePages, split, model.ActionDone, "neues Dokument"); strings.Contains(a.Summary, "Papierkorb") {
		t.Errorf("%s", a.Summary)
	}
	piece := dbtest.Get[model.ID](d.Env, `select id from documents where id <> $1`, doc)
	trash := map[string]any{"action": "trash", "document_ids": ids(piece)}
	d.does(c, tools.RemoveDocuments, trash, model.ActionDone, "")
	d.does(c, tools.ArrangePages, split, model.ActionDone, "kommt zurück, wie es war: Seite 2.")
	d.ShareDocument(d.anna.Tenant, piece, d.ben.Tenant, "read")
	d.does(c, tools.RemoveDocuments, trash, model.ActionDone, "")
	a := d.does(c, tools.ArrangePages, split, model.ActionOpen, "Danach sehen das auch wieder: „Ben“.")
	if d.status(piece) != "trashed" {
		t.Error("it is back without the button")
	}
	d.confirm(c, a)
	if d.status(piece) == "trashed" {
		t.Error("it is not back")
	}
}

// Whoever puts documents together goes on with what came out.
func TestPlansTellWhatTheyMake(t *testing.T) {
	d := newDesk(t)
	one, two := d.upload(d.anna, "Eins", "eins", "mehr"), d.upload(d.anna, "Zwei", "zwei")
	ctx := d.Context(d.anna)
	made := func(tool string, args map[string]any) []model.ID {
		t.Helper()
		raw, _ := json.Marshal(args)
		p, note, err := (&tools.Box{App: d.App}).Plan(ctx, tools.Call{Name: tool, Arguments: raw})
		if err != nil || note != "" {
			t.Fatal(note, err)
		}
		if len(p.Made(nil)) != 0 {
			t.Error("made something before anything was done")
		}
		answer, err := d.App.Call(ctx, p.Calls[0])
		if err != nil {
			t.Fatal(err)
		}
		d.WaitForJobs()
		return p.Made([][]byte{answer})
	}
	split := made(tools.ArrangePages, map[string]any{"action": "split", "document_ids": ids(one), "ranges": []any{map[string]int{"from": 1, "to": 1}, map[string]int{"from": 2, "to": 2}}})
	if len(split) != 2 {
		t.Fatalf("split: %v", split)
	}
	whole := func(id model.ID) model.ID {
		return dbtest.Get[model.ID](d.Env, `select part_of from documents where id = $1`, id)
	}
	if got := made(tools.ArrangePages, map[string]any{"action": "merge", "document_ids": ids(one, two)}); !slices.Equal(got, ids(whole(one))) {
		t.Errorf("merge: %v", got)
	}
	stack := d.proposes("stack_proposals", split...)
	if got := made(tools.AnswerProposal, answer("stack_join", stack)); !slices.Equal(got, ids(whole(split[0]))) {
		t.Errorf("stack_join: %v", got)
	}
}
