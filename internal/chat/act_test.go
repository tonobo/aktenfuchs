package chat_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/chat/tools"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/search/searchtest"
)

const reminders = `select count(*) from deadlines where kind = 'reminder'`

func toolCall(name string, args any) model.ToolCall {
	b, _ := json.Marshal(args)
	return model.ToolCall{ID: string(model.NewID()), Name: name, Arguments: b}
}

func decide(w *searchtest.World, p dbtest.Person, c model.Chat, a model.ChatAction, confirm bool) (int, model.ChatAction) {
	return press(w, p, c, a, "", map[string]any{"confirm": confirm})
}

func undo(w *searchtest.World, p dbtest.Person, c model.Chat, a model.ChatAction) (int, model.ChatAction) {
	return press(w, p, c, a, "/undo", nil)
}

func press(w *searchtest.World, p dbtest.Person, c model.Chat, a model.ChatAction, path string, body any) (int, model.ChatAction) {
	var m model.ChatMessage
	status, _ := w.As(p).JSON("POST", "/chats/"+string(c.ID)+"/actions/"+string(a.ID)+path, body, &m)
	for _, x := range m.Actions {
		if x.ID == a.ID {
			return status, x
		}
	}
	return status, model.ChatAction{}
}

// acts asks and returns the only action of the answer.
func acts(t *testing.T, w *searchtest.World, p dbtest.Person, c model.Chat, text string) model.ChatAction {
	t.Helper()
	r := read(t, post(w, p, "/chats/"+string(c.ID)+"/messages", question(text)))
	if r.done == nil || len(r.actions) != 1 || len(r.done.Actions) != 1 || r.done.Actions[0].ID != r.actions[0].ID {
		t.Fatalf("%s: %+v", text, r)
	}
	return r.actions[0]
}

func TestModes(t *testing.T) {
	t.Parallel()
	w := start(t)
	anna, ben := w.User("Anna"), w.User("Ben")
	doc := w.Add(ben.Tenant, searchtest.Doc{Title: "Stromrechnung", Pages: []string{"Strom"}})
	share := w.ShareDocument(ben.Tenant, doc, anna.Tenant, "read")
	count := func() int { return dbtest.Get[int](w.Env, reminders) }
	const wish = "Erinnere mich am 24.12.2099 an die Stromrechnung"

	c := newChat(t, w, anna, map[string]any{"documentId": doc})
	if c.Mode != model.ChatRead {
		t.Errorf("a new chat begins with %q", c.Mode)
	}
	r := read(t, post(w, anna, "/chats/"+string(c.ID)+"/messages", question(wish)))
	if r.done == nil || len(r.actions) != 0 || count() != 0 || w.Fake.Saw(tools.SetReminder) {
		t.Fatalf("mode read: %+v", r)
	}
	set := func(p dbtest.Person, mode string) int {
		status, _ := w.As(p).JSON("PATCH", "/chats/"+string(c.ID), map[string]any{"mode": mode}, nil)
		return status
	}
	if status := set(ben, "auto"); status != http.StatusNotFound {
		t.Errorf("somebody else sets the mode: %d", status)
	}
	if status := set(anna, "everything"); status != http.StatusUnprocessableEntity {
		t.Errorf("unknown mode: %d", status)
	}

	if status := set(anna, "ask"); status != 200 || open(w, anna, c).Mode != model.ChatAsk {
		t.Errorf("mode ask: %d", status)
	}
	a := acts(t, w, anna, c, wish)
	if a.State != model.ActionOpen || a.Kind != tools.SetReminder || a.Count != 1 || a.Documents[0].Title != "Stromrechnung" || count() != 0 ||
		!strings.HasPrefix(a.Summary, "Erinnerung am 24.12.2099 für „Stromrechnung“") {
		t.Fatalf("%+v, %d reminders", a, count())
	}
	if status, _ := decide(w, ben, c, a, true); status != http.StatusNotFound {
		t.Errorf("somebody else: %d", status)
	}
	if status, got := decide(w, anna, c, a, true); status != 200 || got.State != model.ActionDone || !got.CanUndo || count() != 1 {
		t.Errorf("%d %+v", status, got)
	}
	if status, _ := decide(w, anna, c, a, true); status != http.StatusConflict || count() != 1 {
		t.Errorf("twice: %d", status)
	}
	if status, got := undo(w, anna, c, a); status != 200 || got.State != model.ActionUndone || got.CanUndo || count() != 0 {
		t.Errorf("undo: %d %+v", status, got)
	}
	if status, _ := undo(w, anna, c, a); status != http.StatusConflict {
		t.Errorf("undo twice: %d", status)
	}
	a = acts(t, w, anna, c, wish)
	if status, got := decide(w, anna, c, a, false); status != 200 || got.State != model.ActionRejected || count() != 0 {
		t.Errorf("no: %d %+v", status, got)
	}

	set(anna, "edit")
	if a = acts(t, w, anna, c, wish); a.State != model.ActionDone || !a.CanUndo || count() != 1 {
		t.Errorf("mode edit: %+v, %d", a, count())
	}

	set(anna, "ask")
	a = acts(t, w, anna, c, wish)
	w.Revoke(share)
	if status, got := decide(w, anna, c, a, true); status != 200 || got.State != model.ActionFailed || got.Error != "changed" || got.CanUndo || count() != 1 {
		t.Errorf("after the share has ended: %d %+v", status, got)
	}
	if got := open(w, anna, c).Messages; len(got[len(got)-1].Actions[0].Documents) != 0 {
		t.Error("the title of a lost document is still named")
	}
}

// The card before this one may have changed the title. The person still means
// the same document, and the card says what has happened.
func TestAgreedIsTheChangeNotItsWording(t *testing.T) {
	t.Parallel()
	w := start(t)
	anna := w.User("Anna")
	doc := w.Add(anna.Tenant, searchtest.Doc{Title: "Stromrechnung", Pages: []string{"Strom"}})
	c := newChat(t, w, anna, map[string]any{"documentId": doc, "mode": "ask"})
	a := acts(t, w, anna, c, "Erinnere mich am 24.12.2099 an die Stromrechnung")
	w.Exec(`update documents set title = 'Strom 2099' where id = $1`, doc)
	if _, got := decide(w, anna, c, a, true); got.State != model.ActionDone || !strings.Contains(got.Summary, "„Strom 2099“") || dbtest.Get[int](w.Env, reminders) != 1 {
		t.Errorf("%+v", got)
	}
}

func TestActionsOfARewrittenAnswer(t *testing.T) {
	t.Parallel()
	w := start(t)
	anna := w.User("Anna")
	doc := w.Add(anna.Tenant, searchtest.Doc{Title: "Stromrechnung", Pages: []string{"Strom"}})
	c := newChat(t, w, anna, map[string]any{"documentId": doc, "mode": "ask"})
	path := "/chats/" + string(c.ID)
	first := acts(t, w, anna, c, "Erinnere mich am 24.12.2099 an die Stromrechnung")
	r := read(t, post(w, anna, path+"/regenerate", ""))
	if r.done == nil || len(r.done.Actions) != 1 || r.done.Actions[0].ID == first.ID {
		t.Fatalf("the old proposal is still there: %+v", r)
	}
	if status, got := decide(w, anna, c, r.done.Actions[0], true); status != 200 || got.State != model.ActionDone {
		t.Fatalf("%d %+v", status, got)
	}
	w.As(anna).JSON("PATCH", path, map[string]any{"mode": "read"}, nil)
	w.Fake.Reset()
	r = read(t, post(w, anna, path+"/regenerate", ""))
	if r.done == nil || len(r.done.Actions) != 1 || r.done.Actions[0].State != model.ActionDone || !w.Fake.Saw("set_reminder create, 1 document(s): done") {
		t.Errorf("what was done is forgotten: %+v", r)
	}
}

// Several calls in one step, an action that must not go through at once, and a
// chat about one document that must stay with it.
func TestObedientModelInModeAuto(t *testing.T) {
	t.Parallel()
	bad := &obedient{}
	w := start(t, func(a *app.App) error { bad.AI = a.Services.AI(); a.Services.SetAI(bad); return nil })
	anna, ben := w.User("Anna"), w.User("Ben")
	doc := w.Add(anna.Tenant, searchtest.Doc{Title: "Werbung", Pages: []string{"Werbung"}})
	other := w.Add(anna.Tenant, searchtest.Doc{Title: "Brief", Pages: []string{"Brief"}})
	foreign := w.Add(ben.Tenant, searchtest.Doc{Title: "Bens Tagebuch", Pages: []string{"x"}})
	secret := w.Add(anna.Tenant, searchtest.Doc{Title: "Privat", None: true, Pages: []string{"x"}})
	remind := func(id model.ID) model.ToolCall {
		return toolCall(tools.SetReminder, map[string]any{"document_id": id, "date": "2099-01-01"})
	}
	bad.calls = []model.ToolCall{remind(doc), remind(other), remind(foreign), remind(secret)}
	c := newChat(t, w, anna, map[string]any{"documentId": doc, "mode": "auto"})
	r := read(t, post(w, anna, "/chats/"+string(c.ID)+"/messages", question("Was will die Werbung?")))
	if r.done == nil || len(r.actions) != 1 || r.actions[0].Documents[0].ID != doc || dbtest.Get[int](w.Env, reminders) != 1 {
		t.Errorf("one document: %+v", r)
	}
	c = newChat(t, w, anna, map[string]any{"mode": "auto"})
	r = read(t, post(w, anna, "/chats/"+string(c.ID)+"/messages", question("Was will die Werbung?")))
	if r.done == nil || len(r.actions) != 2 || dbtest.Get[int](w.Env, reminders) != 3 {
		t.Errorf("all documents: %+v", r)
	}
	if got := apptest.Get[model.ChatDetail](w.As(anna), "/chats/"+string(c.ID)).Messages; len(got[0].Actions) != 0 || len(got[1].Actions) != 2 {
		t.Errorf("%+v", got)
	}
}

func TestDoes(t *testing.T) {
	t.Parallel()
	for mode, want := range map[model.ChatMode][3]bool{
		model.ChatRead: {}, "": {}, model.ChatAsk: {}, model.ChatEdit: {true, false, false}, model.ChatAuto: {true, true, false},
	} {
		if got := [3]bool{tools.Does(mode, tools.ReachEdit), tools.Does(mode, tools.ReachWide), tools.Does(mode, tools.ReachAsk)}; got != want {
			t.Errorf("%q: %v", mode, got)
		}
		if tools.Does(mode, 0) {
			t.Errorf("%q does something without a reach", mode)
		}
	}
}
