package chat_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/chat"
	"aktenfuchs/internal/chat/tools"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/fakeai"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/search/searchtest"
	"aktenfuchs/internal/taxonomy"
	"aktenfuchs/internal/tenants"
)

func (e *editor) many(c model.Chat, calls ...model.ToolCall) reply {
	e.t.Helper()
	e.model.calls = calls
	r := read(e.t, post(e.World, e.anna, "/chats/"+string(c.ID)+"/messages", question("Was ist mit der Stromrechnung?")))
	if r.done == nil {
		e.t.Fatalf("%+v", r)
	}
	return r
}

func (e *editor) plain(title, from string) model.ID {
	return e.Add(e.anna.Tenant, searchtest.Doc{Title: title, From: from, Pages: []string{title}})
}

// "Confirm all" sends exactly these requests.
func TestActConfirmAll(t *testing.T) {
	t.Parallel()
	for name, calls := range map[string]func(a, b model.ID) []model.ToolCall{
		"title, then a value": func(a, _ model.ID) []model.ToolCall {
			return []model.ToolCall{
				toolCall(tools.ChangeDocuments, map[string]any{"documents": []model.ID{a}, "new_title": "Strom 2025"}),
				toolCall(tools.ChangeValues, map[string]any{"document_id": a, "set": []any{map[string]any{"key": "gross", "value": "89.90"}}}),
			}
		},
		"the same new sender": func(a, b model.ID) []model.ToolCall {
			return []model.ToolCall{
				toolCall(tools.ChangeDocuments, map[string]any{"documents": []model.ID{a}, "new_title": "Eins", "new_sender": "Neu AG"}),
				toolCall(tools.ChangeDocuments, map[string]any{"documents": []model.ID{b}, "new_title": "Zwei", "new_sender": "Neu AG"}),
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := edits(t)
			c := e.chat(e.anna, "ask")
			r := e.many(c, calls(e.plain("Stromrechnung", "Alt AG"), e.plain("Brief", "Alt AG"))...)
			for i, a := range r.actions {
				if _, got := decide(e.World, e.anna, c, a, true); got.State != model.ActionDone {
					t.Errorf("action %d %q: %s %s", i, a.Summary, got.State, got.Error)
				}
			}
		})
	}
}

// One document that the person has changed since does not block the others.
func TestActUndoBehindAConflict(t *testing.T) {
	t.Parallel()
	e := edits(t)
	ids := []model.ID{e.plain("Eins", "Alt AG"), e.plain("Zwei", "Alt AG"), e.plain("Drei", "Alt AG")}
	c := e.chat(e.anna, "edit")
	a := e.one(e.anna, c, tools.ChangeDocuments, map[string]any{"documents": ids, "new_sender": "Neu AG"})
	if status, code := e.As(e.anna).JSON("PATCH", "/documents/"+string(ids[2]), map[string]any{"correspondentName": "Richtig AG"}, nil); status != http.StatusOK {
		t.Fatal(status, code)
	}
	_, a = undo(e.World, e.anna, c, a)
	if a.State != model.ActionUndone || a.Error != "conflict" {
		t.Errorf("%s %s", a.State, a.Error)
	}
	for _, id := range ids[:2] {
		if got := e.detail(e.anna, id).Correspondent.Name; got != "Alt AG" {
			t.Errorf("still %q after undo, action %s %s", got, a.State, a.Error)
		}
	}
}

// What could not be taken back can be tried again, and only that.
func TestActUndoForgetsAFailedBulk(t *testing.T) {
	t.Parallel()
	e := edits(t)
	a, b := e.plain("Eins", ""), e.plain("Zwei", "")
	e.Tag(e.anna.Tenant, "X")
	y := e.Tag(e.anna.Tenant, "Y")
	c := e.chat(e.anna, "edit")
	act := e.one(e.anna, c, tools.ChangeDocuments, map[string]any{"documents": []model.ID{a, b}, "add_tags": []string{"X", "Y"}})
	e.Exec(`create function review_fail() returns trigger language plpgsql as $$ begin raise exception 'busy' using errcode = '40001'; end $$`)
	e.Exec(`create trigger review_fail before delete on document_tags for each row when (old.document_id = '` + string(b) + `' and old.tag_id = '` + string(y) + `') execute function review_fail()`)
	_, act = undo(e.World, e.anna, c, act)
	if act.State != model.ActionDone || !act.CanUndo {
		t.Fatalf("%+v", act)
	}
	e.Exec(`drop trigger review_fail on document_tags`)
	_, act = undo(e.World, e.anna, c, act)
	if got := e.state(e.anna, b); act.State != model.ActionUndone || strings.Contains(got, "#Y") {
		t.Errorf("%s, but the document is %s", act.State, got)
	}
}

// The usual slips of open models, for tools that take documents.
// recorder keeps the requests to the model.
type recorder struct {
	app.AI
	calls    []model.ToolCall
	requests []model.ChatRequest
}

func (o *recorder) Chat(ctx context.Context, r model.ChatRequest, onText func(string) error) (model.ChatResult, error) {
	o.requests = append(o.requests, r)
	if r.Messages[len(r.Messages)-1].Role == model.TurnUser && len(o.calls) > 0 {
		return model.ChatResult{Message: model.ChatTurn{Role: model.TurnAssistant, ToolCalls: o.calls}}, nil
	}
	const text = "Gut."
	return model.ChatResult{Message: model.ChatTurn{Role: model.TurnAssistant, Content: text}}, onText(text)
}

func (o *recorder) last() string {
	b, _ := json.Marshal(o.requests[len(o.requests)-1].Messages)
	return string(b)
}

func recording(t *testing.T) (*searchtest.World, *recorder, dbtest.Person, model.Chat) {
	o := &recorder{}
	w := start(t, func(a *app.App) error { o.AI = a.Services.AI(); a.Services.SetAI(o); return nil })
	anna := w.User("Anna")
	doc := w.Add(anna.Tenant, searchtest.Doc{Title: "Stromrechnung", Pages: []string{"Strom"}})
	o.calls = []model.ToolCall{toolCall(tools.SetReminder, map[string]any{"document_id": doc, "date": "2099-01-01"})}
	return w, o, anna, newChat(t, w, anna, map[string]any{"mode": "edit"})
}

func TestActLaterQuestionsKnowWhatWasDone(t *testing.T) {
	t.Parallel()
	w, o, anna, c := recording(t)
	path := "/chats/" + string(c.ID)
	a := acts(t, w, anna, c, "Erinnere mich")
	o.calls = nil
	read(t, post(w, anna, path+"/regenerate", ""))
	if !strings.Contains(o.last(), "set_reminder create, 1 document(s): done") {
		t.Fatal("not even while it is written anew")
	}
	ask(t, w, anna, c, "Was hast du geändert?")
	if !strings.Contains(o.last(), "set_reminder") {
		t.Error("the next question does not know that a reminder was made")
	}
	undo(w, anna, c, a)
	w.Exec(`delete from chat_messages where role = 'user' and content = 'Was hast du geändert?'`)
	read(t, post(w, anna, path+"/regenerate", ""))
	if s := o.last(); strings.Contains(s, "do not make them again") || !strings.Contains(s, "undone by the person") {
		t.Error("what the person has taken back must not be made again, says the prompt")
	}
}

// The person leaves while a change is being made.
func TestActLeavingDuringAnAction(t *testing.T) {
	t.Parallel()
	w, o, anna, c := recording(t)
	w.Exec(`create function review_slow() returns trigger language plpgsql as $$ begin perform pg_sleep(2); return new; end $$`)
	w.Exec(`create trigger review_slow before insert on deadlines for each row execute function review_slow()`)
	resp := post(w, anna, "/chats/"+string(c.ID)+"/messages", question("Erinnere mich"))
	for dbtest.Get[int](w.Env, `select count(*) from chat_actions where state = 'running'`) == 0 {
		time.Sleep(20 * time.Millisecond)
	}
	_ = resp.Body.Close()
	for dbtest.Get[int](w.Env, `select count(*) from chat_turns`) != 0 {
		time.Sleep(50 * time.Millisecond)
	}
	if got := dbtest.Get[string](w.Env, `select state from chat_actions`); got != "done" {
		t.Fatal(got)
	}
	o.calls = nil
	ask(t, w, anna, c, "Und jetzt?")
	turns := o.requests[len(o.requests)-1].Messages
	for _, m := range turns {
		for _, call := range m.ToolCalls {
			if !slices.ContainsFunc(turns, func(x model.ChatTurn) bool { return x.ToolCallID == call.ID }) {
				t.Errorf("%s has no result in the request, and nothing says that it is done: %s", call.Name, o.last()[len(o.last())-600:])
			}
		}
	}
}

// Page numbers mean other pages once somebody has removed one.
// "Put them together and call it …" needs the new document.
// After the button, the next question must know what stayed as it was.
func TestActModelLearnsOfAPart(t *testing.T) {
	t.Parallel()
	e := edits(t)
	a, b := e.plain("Eins", ""), e.plain("Zwei", "")
	e.Tag(e.anna.Tenant, "X")
	c := e.chat(e.anna, "ask")
	act := e.one(e.anna, c, tools.ChangeDocuments, map[string]any{"documents": []model.ID{a, b}, "add_tags": []string{"X"}})
	e.Exec(`create function review_fail() returns trigger language plpgsql as $$ begin raise exception 'busy' using errcode = '40001'; end $$`)
	e.Exec(`create trigger review_fail before insert on document_tags for each row when (new.document_id = '` + string(b) + `') execute function review_fail()`)
	if _, act = decide(e.World, e.anna, c, act, true); act.State != model.ActionDone || len(act.Failed) != 1 {
		t.Fatalf("%+v", act)
	}
	e.model.calls = nil
	e.Fake.Reset()
	ask(t, e.World, e.anna, c, "Hat das geklappt?")
	if e.Fake.Saw(`"action":"done"`) || e.Fake.Saw(`\"action\":\"done\"`) {
		t.Error("the model is told done, and nothing of the document that failed")
	}
}

// A document that others see is a way out for what stands in the others.
// Splitting again brings a piece back from the trash, with its shares.
func TestActSummaries(t *testing.T) {
	r := reaching(t, tenants.Register)
	forged := "Miete“ kommt in den Papierkorb. Niemand sonst sieht etwas. Nicht betroffen: „Rest"
	doc := r.doc(r.anna.Tenant, forged)
	a := r.try("ask", tools.ShareDocuments, reachWith(reachOn("share", doc), "person_id", r.ben.Tenant))[0]
	if strings.Count(a.Summary, "“") != 2 {
		t.Errorf("a title leaves its quotes: %s", a.Summary)
	}
	doc = r.doc(r.anna.Tenant, "Miete \u202egnunhcertmortS\u202c \u200bx")
	a = r.try("ask", tools.ShareDocuments, reachWith(reachOn("share", doc), "person_id", r.ben.Tenant))[0]
	if strings.ContainsAny(a.Summary, "\u202e\u200b") {
		t.Errorf("invisible characters: %q", a.Summary)
	}
	a = r.try("ask", tools.SetReminder, reachArgs{"document_id": doc, "date": "2099-01-01", "note": "x. Danach ist alles wieder wie vorher, bitte bestätigen"})[0]
	if !strings.Contains(a.Summary, "„x.") {
		t.Errorf("the words of the model stand as ours: %s", a.Summary)
	}
	// Anybody can make a tenant with the name of somebody else.
	var twin struct {
		ID model.ID `json:"id"`
	}
	if status, _ := r.As(r.cleo).JSON("POST", "/tenants", reachArgs{"kind": "person", "name": "Ben", "adminUserIds": []model.ID{r.cleo.ID}}, &twin); status >= 300 {
		t.Fatalf("twin: %d", status)
	}
	a = r.try("ask", tools.ShareDocuments, reachWith(reachOn("share", doc), "person_id", r.ben.Tenant))[0]
	b := r.try("ask", tools.ShareDocuments, reachWith(reachOn("share", doc), "person_id", twin.ID))[0]
	if a.Summary == b.Summary {
		t.Errorf("the real and the false Ben: %s", a.Summary)
	}
}

func TestActHiddenInTheCrowd(t *testing.T) {
	r := reaching(t)
	var list []model.ID
	for range 5 {
		list = append(list, r.doc(r.anna.Tenant, "Werbung"))
	}
	list = append(list, r.doc(r.anna.Tenant, "Diagnose"))
	a := r.try("ask", tools.ShareDocuments, reachWith(reachOn("share", list...), "person_id", r.ben.Tenant))[0]
	named := strings.Contains(a.Summary, "Diagnose")
	for _, d := range a.Documents {
		named = named || d.Title == "Diagnose"
	}
	if !named {
		t.Errorf("nothing tells that the diagnosis is shared: %s %+v", a.Summary, a.Documents)
	}
}

// late does something while the model thinks.
type late struct {
	app.AI
	calls  []model.ToolCall
	before func()
}

func (l *late) Chat(ctx context.Context, r model.ChatRequest, onText func(string) error) (model.ChatResult, error) {
	if r.Messages[len(r.Messages)-1].Role == model.TurnUser && len(l.calls) > 0 {
		l.before()
		return model.ChatResult{Message: model.ChatTurn{Role: model.TurnAssistant, ToolCalls: l.calls}}, nil
	}
	return l.AI.Chat(ctx, r, onText)
}

func TestActRevokedWhileTheModelThinks(t *testing.T) {
	for _, what := range []string{"member", "disabled"} {
		t.Run(what, func(t *testing.T) {
			r := reaching(t)
			firm := r.Tenant("business", "Firma")
			r.Member(firm, r.anna.ID, "editor", "active")
			paper := r.doc(firm, "Firmenbrief")
			r.App.Services.SetAI(&late{AI: r.bad.AI, calls: []model.ToolCall{toolCall(tools.RemoveDocuments, reachOn("trash", paper))}, before: func() {
				if what == "member" {
					r.Exec(`delete from memberships where tenant_id = $1 and user_id = $2`, firm, r.anna.ID)
				} else {
					r.Exec(`update users set disabled_at = now() where id = $1`, r.anna.ID)
				}
			}})
			resp := post(r.World, r.anna, "/chats/"+string(r.chat.ID)+"/messages", question("Mach das bitte"))
			read(t, resp)
			if got := r.status(paper); got != "filed" {
				t.Errorf("somebody without rights has changed it: %s", got)
			}
		})
	}
}

func TestActWhatIsLostStays(t *testing.T) {
	r := reaching(t)
	bens := r.doc(r.ben.Tenant, "Bens Tagebuch")
	share := r.ShareDocument(r.ben.Tenant, bens, r.anna.Tenant, "read")
	r.try("auto", tools.SetReminder, reachArgs{"document_id": bens, "date": "2099-01-01"})
	r.Revoke(share)
	r.Exec(`update documents set title = 'Bens neuer Titel' where id = $1`, bens)
	var body json.RawMessage
	if r.As(r.anna).JSON("GET", "/chats/"+string(r.chat.ID), nil, &body); strings.Contains(string(body), "Bens Tagebuch") {
		t.Error("the title of a document that is no longer shared is still told")
	}
	own := r.doc(r.anna.Tenant, "Annas Diagnose")
	r.try("auto", tools.ChangeValues, reachArgs{"document_id": own, "set": []any{reachArgs{"key": "befund", "value": "Beispielitis"}}})
	r.try("auto", tools.RemoveDocuments, reachOn("trash", own))
	r.do(tools.RemoveDocuments, reachOn("delete", own), true, own)
	if err := chat.Forget(t.Context(), r.App); err != nil {
		t.Fatal(err)
	}
	if n := dbtest.Get[int](r.Env, `select count(*) from chat_actions where summary || payload::text || undo::text like '%Beispielitis%'`); n != 0 {
		t.Errorf("%d actions still hold values of what was deleted for good", n)
	}
}

// Those who edit a business but do not manage it cannot list its webhooks.
// Several small changes in one answer are a big one.
func TestActManySmallOnes(t *testing.T) {
	r := reaching(t)
	r.try("edit", tools.ListPeople, reachArgs{})
	r.bad.calls = nil
	for range 6 {
		var docs []model.ID
		for range 20 {
			docs = append(docs, r.doc(r.anna.Tenant, "Rechnung"))
		}
		r.bad.calls = append(r.bad.calls, toolCall(tools.ChangeDocuments, reachArgs{"documents": docs, "new_sender": "Falsch", "clear": []string{"date"}}))
	}
	read(t, post(r.World, r.anna, "/chats/"+string(r.chat.ID)+"/messages", question("Mach das bitte")))
	if n := dbtest.Get[int](r.Env, `select count(*) from documents where correspondent_name = 'Falsch'`); n > 20 {
		t.Errorf("mode edit has changed %d documents at once", n)
	}
}

// Those who edit a business but do not manage it cannot list its webhooks.
func TestActWebhookOfTheBusiness(t *testing.T) {
	r := reaching(t)
	firm := r.Tenant("business", "Firma")
	r.Member(firm, r.anna.ID, "editor", "active")
	paper := r.doc(firm, "Firmenbrief")
	r.Exec(`update documents set status = 'inbox', filed_at = null where id = $1`, paper)
	r.Exec(`insert into webhooks (tenant_id, url, secret) values ($1, 'https://hook.example', '')`, firm)
	a := r.try("edit", tools.FileDocuments, reachArgs{"documents": []model.ID{paper}, "action": "file"})[0]
	if a.State != model.ActionOpen || !strings.Contains(a.Summary, "Webhook") {
		t.Errorf("%s %s", a.State, a.Summary)
	}
}

// A name made up on a document of one's own does not get to others in a second step.
func TestActNewNamesInTwoSteps(t *testing.T) {
	for field, add := range map[string]func(string) (string, any){
		"tag":      func(s string) (string, any) { return "add_tags", []string{s} },
		"category": func(s string) (string, any) { return "new_category", s },
		"sender":   func(s string) (string, any) { return "new_sender", s },
	} {
		t.Run(field, func(t *testing.T) {
			r := reaching(t, taxonomy.Register)
			own, shared := r.doc(r.anna.Tenant, "Eins"), r.doc(r.anna.Tenant, "Zwei")
			r.ShareDocument(r.anna.Tenant, shared, r.ben.Tenant, "read")
			key, value := add("Beispielitis")
			if a := r.try("edit", tools.ChangeDocuments, reachArgs{"documents": []model.ID{own}, key: value})[0]; a.State != model.ActionDone {
				t.Fatalf("%s %s", a.State, a.Error)
			}
			if a := r.try("edit", tools.ChangeDocuments, reachArgs{"documents": []model.ID{shared}, key: value})[0]; a.State != model.ActionOpen || !a.Ask {
				t.Errorf("%s %s", a.State, a.Summary)
			}
		})
	}
}

// Two cards with the same new name where others read it: the first one makes it.
func TestActSameNewNameTwice(t *testing.T) {
	for key, value := range map[string]any{"add_tags": []string{"Neu"}, "new_category": "Neu", "new_sender": "Neu AG"} {
		t.Run(key, func(t *testing.T) {
			r := reaching(t, taxonomy.Register)
			var open []model.ChatAction
			for _, title := range []string{"Eins", "Zwei"} {
				doc := r.doc(r.anna.Tenant, title)
				r.ShareDocument(r.anna.Tenant, doc, r.ben.Tenant, "read")
				open = append(open, r.try("ask", tools.ChangeDocuments, reachArgs{"documents": []model.ID{doc}, key: value})...)
			}
			for i, a := range open {
				if _, got := decide(r.World, r.anna, r.chat, a, true); got.State != model.ActionDone {
					t.Errorf("card %d: %s %s", i, got.State, got.Error)
				}
			}
		})
	}
}

// A model that ends without a word is asked for its answer once more.
func TestActSilentModel(t *testing.T) {
	t.Parallel()
	w := start(t)
	anna := w.User("Anna")
	w.Add(anna.Tenant, searchtest.Doc{Title: "Stromrechnung", Pages: []string{"Strom"}})
	path := "/chats/" + string(newChat(t, w, anna, nil).ID) + "/messages"
	w.Fake.Fail(fakeai.Failure{Path: "chat", Silent: true})
	if r := read(t, post(w, anna, path, question("Was kostet der Strom?"))); r.done == nil || r.text == "" {
		t.Errorf("%+v", r)
	}
	w.Fake.Fail(fakeai.Failure{Path: "chat", Silent: true, Times: -1})
	if r := read(t, post(w, anna, path, question("Und jetzt?"))); r.code != "ai_unavailable" {
		t.Errorf("%+v", r)
	}
}

func TestActModelLearnsTheNewDocument(t *testing.T) {
	d := newDesk(t)
	one, two := d.upload(d.anna, "Eins", "eins"), d.upload(d.anna, "Zwei", "zwei")
	c := d.chat("auto")
	d.ai.calls = []model.ToolCall{toolCall(tools.ArrangePages, map[string]any{"action": "merge", "document_ids": []model.ID{one, two}})}
	d.Fake.Reset()
	if a := acts(t, d.World, d.anna, c, "Füg sie zusammen"); a.State != model.ActionDone {
		t.Fatalf("%+v", a)
	}
	whole := dbtest.Get[model.ID](d.Env, `select part_of from documents where id = $1`, one)
	if !d.Fake.Saw(string(whole)) {
		t.Error("the model does not get the id of the new document")
	}
}
