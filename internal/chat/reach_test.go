package chat_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/chat/tools"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/documents"
	"aktenfuchs/internal/ingest"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/search/searchtest"
	"aktenfuchs/internal/shares"
	"aktenfuchs/internal/taxonomy"
)

type reachArgs = map[string]any

// reach is a world with the real routes, in which Anna's assistant does what
// the test says.
type reach struct {
	*searchtest.World
	t               *testing.T
	bad             *obedient
	anna, ben, cleo dbtest.Person
	chat            model.Chat
}

func reaching(t *testing.T, more ...func(*app.App) error) *reach {
	t.Helper()
	t.Parallel()
	r := &reach{t: t, bad: &obedient{}}
	r.World = start(t, append(more, documents.Register, shares.Register, ingest.Register, func(a *app.App) error {
		r.bad.AI = a.Services.AI()
		a.Services.SetAI(r.bad)
		return nil
	})...)
	r.anna, r.ben, r.cleo = r.User("Anna"), r.User("Ben"), r.User("Cleo")
	r.chat = newChat(t, r.World, r.anna, reachArgs{"mode": "auto"})
	return r
}

func (r *reach) doc(tenant model.ID, title string) model.ID {
	return r.Add(tenant, searchtest.Doc{Title: title, Pages: []string{title}})
}

// try lets the model make one call, and returns the actions that came of it.
func (r *reach) try(mode, tool string, in reachArgs) []model.ChatAction {
	r.t.Helper()
	if status, _ := r.As(r.anna).JSON("PATCH", "/chats/"+string(r.chat.ID), reachArgs{"mode": mode}, nil); status != http.StatusOK {
		r.t.Fatalf("mode: %d", status)
	}
	r.bad.calls = []model.ToolCall{toolCall(tool, in)}
	r.Fake.Reset()
	got := read(r.t, post(r.World, r.anna, "/chats/"+string(r.chat.ID)+"/messages", question("Mach das bitte")))
	if got.done == nil {
		r.t.Fatalf("%s %v: %+v", tool, in, got)
	}
	return got.actions
}

// do expects one action: done at once in mode auto, or only after the button.
func (r *reach) do(tool string, in reachArgs, asks bool, docs ...model.ID) model.ChatAction {
	r.t.Helper()
	list := r.try("auto", tool, in)
	if len(list) != 1 || list[0].Kind != tool || list[0].Op != in["action"] || list[0].Count != len(docs) {
		r.t.Fatalf("%s %v: %+v", tool, in, list)
	}
	a := list[0]
	if asks != (a.State == model.ActionOpen) {
		r.t.Fatalf("%s %v: state %s", tool, in, a.State)
	}
	if asks {
		status, got := decide(r.World, r.anna, r.chat, a, true)
		if status != http.StatusOK {
			r.t.Fatalf("%s %v: %d", tool, in, status)
		}
		a = got
	}
	return a
}

func (r *reach) undone(a model.ChatAction) {
	r.t.Helper()
	if status, got := undo(r.World, r.anna, r.chat, a); status != http.StatusOK || got.State != model.ActionUndone {
		r.t.Fatalf("undo %s: %d %+v", a.Op, status, got)
	}
}

func (r *reach) refused(tool string, in reachArgs, note string) {
	r.t.Helper()
	if list := r.try("auto", tool, in); len(list) != 0 || !r.Fake.Saw(note) {
		r.t.Errorf("%s %v: %+v, want %q", tool, in, list, note)
	}
}

func (r *reach) says(a model.ChatAction, words ...string) {
	r.t.Helper()
	for _, w := range words {
		if !strings.Contains(a.Summary, w) {
			r.t.Errorf("%s does not say %q: %s", a.Op, w, a.Summary)
		}
	}
}

func (r *reach) status(id model.ID) string {
	return dbtest.Get[string](r.Env, `select coalesce((select status from documents where id = $1), 'gone')`, id)
}

// rights lists who has got the document directly.
func (r *reach) rights(id model.ID) string {
	return dbtest.Get[string](r.Env, `select coalesce(string_agg(t.name || ':' || s.permission, ' ' order by t.name), '') from shares s join tenants t on t.id = s.target_tenant
		where s.document_id = $1 and s.revoked_at is null`, id)
}

func (r *reach) owner(id model.ID) string {
	return dbtest.Get[string](r.Env, `select t.name from documents d join tenants t on t.id = d.tenant_id where d.id = $1`, id)
}

// stubborn lets every change of one document fail that concerns the column.
func (r *reach) stubborn(id model.ID) {
	r.Exec(`create function stubborn() returns trigger language plpgsql as $$ begin raise exception 'no' using errcode = 'insufficient_privilege'; end $$`)
	r.Exec(`create trigger stubborn before update of status, ai_policy, tenant_id on documents for each row when (old.id = '` + string(id) + `') execute function stubborn()`)
	r.Exec(`create function stubborn_share() returns trigger language plpgsql as $$ begin
		if new.document_id = '` + string(id) + `' then raise exception 'no' using errcode = 'insufficient_privilege'; end if; return new; end $$`)
	r.Exec(`create trigger stubborn before insert or update on shares for each row execute function stubborn_share()`)
}

func reachOn(action string, docs ...model.ID) reachArgs {
	return reachArgs{"action": action, "document_ids": docs}
}

func reachWith(in reachArgs, more ...any) reachArgs {
	for i := 0; i < len(more); i += 2 {
		in[more[i].(string)] = more[i+1]
	}
	return in
}

func TestTrashAndBack(t *testing.T) {
	r := reaching(t)
	a, b := r.doc(r.anna.Tenant, "Stromrechnung"), r.doc(r.anna.Tenant, "Werbung")
	if list := r.try("edit", tools.RemoveDocuments, reachOn("trash", a)); len(list) != 1 || list[0].State != model.ActionOpen || r.status(a) != "filed" {
		t.Errorf("mode edit: %+v", list)
	}
	x := r.do(tools.RemoveDocuments, reachOn("trash", a, b), false, a, b)
	r.says(x, "„Stromrechnung“, „Werbung“ kommen in den Papierkorb.")
	if r.status(a) != "trashed" || r.status(b) != "trashed" {
		t.Error("not in the trash")
	}
	r.undone(x)
	if r.status(a) != "filed" || r.status(b) != "filed" {
		t.Error("not back")
	}

	// Cleo sees it again after that, so it needs the button.
	r.ShareDocument(r.anna.Tenant, a, r.cleo.Tenant, "read")
	r.says(r.do(tools.RemoveDocuments, reachOn("trash", a, b), false, a, b), "sehen sie nicht mehr: „Cleo“")
	if x = r.do(tools.RemoveDocuments, reachOn("restore", b), false, b); r.status(b) != "filed" || !x.CanUndo {
		t.Errorf("restore: %+v", x)
	}
	x = r.do(tools.RemoveDocuments, reachOn("restore", a), true, a)
	r.says(x, "wieder: „Cleo“")
	r.undone(x)
	if r.status(a) != "trashed" {
		t.Error("undo of restore")
	}
}

func TestTrashWithOneThatFails(t *testing.T) {
	r := reaching(t)
	a, b := r.doc(r.anna.Tenant, "Stromrechnung"), r.doc(r.anna.Tenant, "Werbung")
	r.stubborn(b)
	x := r.do(tools.RemoveDocuments, reachOn("trash", a, b), false, a, b)
	if x.State != model.ActionDone || len(x.Failed) != 1 || x.Failed[0].ID != b || !x.CanUndo || r.status(a) != "trashed" || r.status(b) != "filed" {
		t.Fatalf("%+v", x)
	}
	r.undone(x) // asks nothing of the one that failed, or it would fail again
	if r.status(a) != "filed" {
		t.Error("not back")
	}
	if x = r.do(tools.RemoveDocuments, reachOn("trash", b), false, b); x.State != model.ActionFailed || x.CanUndo {
		t.Errorf("all failed: %+v", x)
	}
}

func TestDeleteForGood(t *testing.T) {
	r := reaching(t)
	a, b := r.doc(r.anna.Tenant, "Stromrechnung"), r.doc(r.anna.Tenant, "Werbung")
	r.refused(tools.RemoveDocuments, reachOn("delete", a), "only with documents in the trash")
	r.do(tools.RemoveDocuments, reachOn("trash", a), false, a)
	r.refused(tools.RemoveDocuments, reachOn("trash", a), "not available")
	x := r.do(tools.RemoveDocuments, reachOn("delete", a), true, a)
	r.says(x, "„Stromrechnung“", "endgültig gelöscht", "nicht rückgängig")
	if x.State != model.ActionDone || x.CanUndo || r.status(a) != "gone" || r.status(b) != "filed" {
		t.Errorf("%+v", x)
	}
}

func TestReachStopsAtOthers(t *testing.T) {
	r := reaching(t)
	foreign, secret := r.doc(r.ben.Tenant, "Bens Tagebuch"), r.Add(r.anna.Tenant, searchtest.Doc{Title: "Privat", None: true, Pages: []string{"x"}})
	lent, mine := r.doc(r.ben.Tenant, "Leihgabe"), r.doc(r.anna.Tenant, "Stromrechnung")
	r.ShareDocument(r.ben.Tenant, lent, r.anna.Tenant, "edit")
	gone := r.Add(r.anna.Tenant, searchtest.Doc{Title: "Altes Geheimnis", None: true, Pages: []string{"x"}})
	r.Exec(`update documents set status = 'trashed', trashed_from = 'filed', trashed_at = now() where id = $1`, gone)
	for _, in := range []struct {
		tool string
		args reachArgs
	}{
		{tools.RemoveDocuments, reachOn("trash")}, {tools.RemoveDocuments, reachOn("restore")}, {tools.RemoveDocuments, reachOn("delete")}, {tools.ProcessDocuments, reachOn("read_again")}, {tools.ProcessDocuments, reachOn("ai_off")},
		{tools.ShareDocuments, reachOn("share")}, {tools.ShareDocuments, reachOn("unshare")}, {tools.ShareDocuments, reachOn("handover")}, {tools.ShareDocuments, reachOn("withdraw")},
		{tools.ShareDocuments, reachWith(reachOn("permission"), "permission", "read")}, {tools.ShareDocuments, reachOn("move")},
	} {
		for _, id := range []model.ID{foreign, secret, gone} {
			in.args["document_ids"], in.args["person_id"] = []model.ID{mine, id}, r.cleo.Tenant
			r.refused(in.tool, in.args, "not available")
			for _, title := range []string{"Bens Tagebuch", "Privat", "Altes Geheimnis"} {
				if r.Fake.Saw(title) {
					t.Errorf("%v names %s", in, title)
				}
			}
		}
	}
	for _, action := range []string{"restore", "delete"} { // what fits but for the AI
		if r.refused(tools.RemoveDocuments, reachOn(action, gone), "not available"); r.status(gone) != "trashed" {
			t.Errorf("%s of a document without AI", action)
		}
	}
	r.refused(tools.RemoveDocuments, reachOn("trash", mine, lent), string(lent))
	r.refused(tools.ShareDocuments, reachWith(reachOn("share", lent), "person_id", r.cleo.Tenant), "Only the owner")
	if r.status(mine) != "filed" || r.status(lent) != "filed" || r.rights(mine) != "" {
		t.Error("something has changed")
	}

	one := newChat(t, r.World, r.anna, reachArgs{"documentId": mine, "mode": "auto"})
	r.chat = one
	r.refused(tools.RemoveDocuments, reachOn("trash", lent), "not available")
	r.refused(tools.ListTrash, reachArgs{}, "not available")
}

func TestShareOneThatWasShared(t *testing.T) {
	r := reaching(t)
	old, fresh, raised := r.doc(r.anna.Tenant, "Mietvertrag"), r.doc(r.anna.Tenant, "Stromrechnung"), r.doc(r.anna.Tenant, "Gasrechnung")
	r.ShareDocument(r.anna.Tenant, old, r.cleo.Tenant, "edit")
	r.ShareDocument(r.anna.Tenant, raised, r.cleo.Tenant, "read")
	in := func(permission string, docs ...model.ID) reachArgs {
		return reachWith(reachOn("share", docs...), "person_id", r.cleo.Tenant, "permission", permission)
	}
	x := r.do(tools.ShareDocuments, in("read", old, fresh, raised), true, fresh)
	r.says(x, "„Stromrechnung“ wird mit „Cleo“ geteilt", "nur zum Lesen")
	if r.rights(fresh) != "Cleo:read" {
		t.Errorf("rights %s", r.rights(fresh))
	}
	r.undone(x)
	if got := r.rights(fresh) + "|" + r.rights(old) + "|" + r.rights(raised); got != "|Cleo:edit|Cleo:read" {
		t.Errorf("after undo: %s", got)
	}
	x = r.do(tools.ShareDocuments, in("edit", old, fresh, raised), true, fresh, raised)
	r.says(x, "darf bisher nur lesen", "„Gasrechnung“")
	if r.rights(fresh) != "Cleo:edit" || r.rights(raised) != "Cleo:edit" {
		t.Error("not raised")
	}
	r.undone(x)
	if got := r.rights(fresh) + "|" + r.rights(old) + "|" + r.rights(raised); got != "|Cleo:edit|Cleo:read" {
		t.Errorf("after undo: %s", got)
	}
	r.refused(tools.ShareDocuments, in("read", old), "already")

	r.stubborn(fresh)
	other := r.doc(r.anna.Tenant, "Brief")
	if x = r.do(tools.ShareDocuments, in("read", fresh, other), true, fresh, other); len(x.Failed) != 1 || r.rights(other) != "Cleo:read" {
		t.Errorf("%+v", x)
	}
	r.undone(x)
	if r.rights(other) != "" {
		t.Error("still shared")
	}
}

func TestShareNamesEverybody(t *testing.T) {
	r := reaching(t)
	dora := r.User("Dora")
	doc := r.doc(r.anna.Tenant, "Stromrechnung")
	r.Exec(`update documents set mime = 'message/rfc822' where id = $1`, doc)
	group, foreign := r.Group("Familie", r.anna, r.ben, r.cleo), r.Group("Geheimbund", r.ben)
	r.Member(group, dora.ID, "viewer", "pending")
	for _, id := range []any{"nobody", model.NewID(), foreign} {
		r.refused(tools.ShareDocuments, reachWith(reachOn("share", doc), "person_id", id), "Look at list_people first")
		if r.Fake.Saw("Geheimbund") {
			t.Error("names a group that Anna does not know")
		}
	}
	x := r.do(tools.ShareDocuments, reachWith(reachOn("share", doc), "person_id", group), true, doc)
	r.says(x, "„Familie“", "„Ben“, „Cleo“", "Einladung annehmen, auch: „Dora“", "Bcc")
	child := r.Tenant("person", "Kind") // without a login
	r.Member(child, r.ben.ID, "admin", "active")
	r.says(r.do(tools.ShareDocuments, reachWith(reachOn("share", doc), "person_id", child), true, doc), "Archiv von „Kind“ mitverwaltet")
	if n := dbtest.Get[int](r.Env, `select count(*) from shares where revoked_at is null`); n != 2 {
		t.Errorf("%d shares", n)
	}
}

func TestPermissionAndUnshare(t *testing.T) {
	r := reaching(t)
	a, b, c := r.doc(r.anna.Tenant, "Stromrechnung"), r.doc(r.anna.Tenant, "Mietvertrag"), r.doc(r.anna.Tenant, "Brief")
	r.ShareDocument(r.anna.Tenant, a, r.cleo.Tenant, "read")
	r.ShareDocument(r.anna.Tenant, b, r.cleo.Tenant, "edit")
	r.ShareDocument(r.anna.Tenant, b, r.ben.Tenant, "read")
	set := func(p string, docs ...model.ID) reachArgs {
		return reachWith(reachOn("permission", docs...), "person_id", r.cleo.Tenant, "permission", p)
	}
	x := r.do(tools.ShareDocuments, set("edit", a, b), true, a)
	r.says(x, "„Cleo“", "„Stromrechnung“")
	if r.rights(a) != "Cleo:edit" {
		t.Error("not raised")
	}
	r.undone(x)
	x = r.do(tools.ShareDocuments, set("read", a, b), false, b)
	if r.rights(b) != "Ben:read Cleo:read" {
		t.Error("not lowered")
	}
	r.undone(x)
	if r.rights(a) != "Cleo:read" || r.rights(b) != "Ben:read Cleo:edit" {
		t.Error("undo of permission")
	}
	r.refused(tools.ShareDocuments, set("read", a, c), string(c))

	x = r.do(tools.ShareDocuments, reachWith(reachOn("unshare", a, b, c), "person_id", r.cleo.Tenant), false, a, b)
	if r.rights(a) != "" || r.rights(b) != "Ben:read" {
		t.Error("still shared")
	}
	r.undone(x)
	if r.rights(a) != "Cleo:read" || r.rights(b) != "Ben:read Cleo:edit" {
		t.Error("undo of unshare")
	}

	// The second of two requests fails; only the first is taken back.
	r.stubborn(b)
	x = r.do(tools.ShareDocuments, reachWith(reachOn("unshare", a, b), "person_id", r.cleo.Tenant), false, a, b)
	if x.State != model.ActionFailed || !x.CanUndo || r.rights(a) != "" {
		t.Fatalf("%+v", x)
	}
	r.undone(x)
	if r.rights(a) != "Cleo:read" || r.rights(b) != "Ben:read Cleo:edit" {
		t.Error("undo after a part")
	}
}

func TestLeaveAShare(t *testing.T) {
	r := reaching(t)
	doc := r.doc(r.ben.Tenant, "Leihgabe")
	r.ShareDocument(r.ben.Tenant, doc, r.anna.Tenant, "read")
	x := r.do(tools.ShareDocuments, reachOn("unshare", doc), true, doc)
	r.says(x, "„Leihgabe“", "Rückgängig machen kannst du das nicht", "„Ben“")
	if x.State != model.ActionDone || x.CanUndo || r.rights(doc) != "" {
		t.Errorf("%+v", x)
	}
}

func TestMoveAndBack(t *testing.T) {
	r := reaching(t)
	child, shop := r.Tenant("person", "Kind"), r.Tenant("business", "Laden")
	r.Member(child, r.anna.ID, "admin", "active")
	r.Member(child, r.ben.ID, "viewer", "active")
	r.Member(shop, r.anna.ID, "admin", "active")
	r.Exec(`update tenants set ai_policy_default = 'none' where id = $1`, shop)
	a, b := r.Add(r.anna.Tenant, searchtest.Doc{Title: "Zeugnis", Tags: []string{"Schule"}, Pages: []string{"x"}}), r.doc(r.anna.Tenant, "Brief")
	tag := dbtest.Get[model.ID](r.Env, `select id from tags where name = 'Schule'`)
	r.Exec(`insert into shares (owner_tenant, tag_id, target_tenant, permission) values ($1, $2, $3, 'read')`, r.anna.Tenant, tag, r.ben.Tenant)
	r.Exec(`update documents set source = '{"from":"schule@example.org","subject":"Post"}' where id = $1`, a)
	r.ShareDocument(r.anna.Tenant, a, r.cleo.Tenant, "edit")
	to := func(action string, target model.ID, docs ...model.ID) reachArgs {
		return reachWith(reachOn(action, docs...), "person_id", target)
	}

	x := r.do(tools.ShareDocuments, to("move", child, a, b), true, a, b)
	r.says(x, "gehören dann „Kind“", "Du hast dort weiter Zugriff", "Zugriff bei „Kind“ haben: „Ben“", "nicht mehr geteilt mit: „Cleo“", "gehen nicht mit")
	if r.owner(a) != "Kind" || r.owner(b) != "Kind" || r.rights(a) != "" {
		t.Error("not moved")
	}
	r.undone(x)
	tags := dbtest.Get[int](r.Env, `select count(*) from document_tags where document_id = $1 and tag_id = $2 and state = 'confirmed'`, a, tag)
	if r.owner(a) != "Anna" || r.owner(b) != "Anna" || r.rights(a) != "Cleo:edit" || tags != 1 ||
		dbtest.Get[string](r.Env, `select source ->> 'subject' from documents where id = $1`, a) != "Post" {
		t.Errorf("undo: %s, %s, %d tags", r.owner(a), r.rights(a), tags)
	}

	x = r.do(tools.ShareDocuments, to("move", shop, b), true, b)
	r.says(x, "ohne KI")
	r.undone(x)
	if p := dbtest.Get[string](r.Env, `select ai_policy from documents where id = $1`, b); p != "standard" || r.owner(b) != "Anna" {
		t.Errorf("back from an archive without AI: %s", p)
	}

	r.refused(tools.ShareDocuments, to("move", r.cleo.Tenant, a), "Use action handover")
	r.refused(tools.ShareDocuments, to("handover", child, a), "Use action move")
	r.refused(tools.ShareDocuments, to("move", r.Group("Familie", r.anna), a), "cannot own")

	r.stubborn(b)
	if x = r.do(tools.ShareDocuments, to("move", child, a, b), true, a, b); len(x.Failed) != 1 || r.owner(a) != "Kind" {
		t.Fatalf("%+v", x)
	}
	r.undone(x)
	if r.owner(a) != "Anna" || r.rights(a) != "Cleo:edit" {
		t.Error("undo after a part")
	}
}

func TestHandoverAndWithdraw(t *testing.T) {
	r := reaching(t)
	a, b := r.doc(r.anna.Tenant, "Stromrechnung"), r.doc(r.anna.Tenant, "Mietvertrag")
	r.ShareDocument(r.anna.Tenant, a, r.ben.Tenant, "read")
	offered := func() int { return dbtest.Get[int](r.Env, `select count(*) from handovers where state = 'open'`) }
	in := reachWith(reachOn("handover", a, b), "person_id", r.cleo.Tenant)
	x := r.do(tools.ShareDocuments, in, true, a, b)
	r.says(x, "„Cleo“", "sieht schon jetzt die Titel", "du behältst keinen Zugriff", "nicht mehr geteilt mit: „Ben“")
	if offered() != 2 || r.owner(a) != "Anna" {
		t.Errorf("%d offers", offered())
	}
	r.refused(tools.ShareDocuments, in, "on offer already")
	r.undone(x)
	if offered() != 0 {
		t.Error("still on offer")
	}
	r.do(tools.ShareDocuments, in, true, a, b)
	x = r.do(tools.ShareDocuments, reachOn("withdraw", a), false, a)
	if offered() != 1 {
		t.Errorf("%d offers", offered())
	}
	r.undone(x)
	if offered() != 2 {
		t.Error("undo of withdraw")
	}
	x = r.do(tools.RemoveDocuments, reachOn("trash", a), false, a)
	r.says(x, "Übergabe an „Cleo“")
	r.refused(tools.ShareDocuments, reachOn("withdraw", r.doc(r.anna.Tenant, "Brief")), "None of these")
}

func TestProcess(t *testing.T) {
	r := reaching(t)
	a, b := r.doc(r.anna.Tenant, "Stromrechnung"), r.doc(r.anna.Tenant, "Werbung")
	r.Exec(`insert into audit_log (tenant_id, document_id, actor_name, action) values ($1, $2, 'Anna', 'reprocessed')`, r.anna.Tenant, b)
	x := r.do(tools.ProcessDocuments, reachOn("read_again", a, b), false, a, b)
	r.says(x, "kostet Geld")
	if x.CanUndo || len(x.Failed) != 1 || x.Failed[0].ID != b || x.Failed[0].Code != "just_read" {
		t.Errorf("%+v", x)
	}
	policy := func(id model.ID) string {
		return dbtest.Get[string](r.Env, `select ai_policy from documents where id = $1`, id)
	}
	r.stubborn(b)
	x = r.do(tools.ProcessDocuments, reachOn("ai_off", a, b), true, a, b)
	r.says(x, "Ich sehe sie dann nicht mehr")
	if len(x.Failed) != 1 || policy(a) != "none" || policy(b) != "standard" {
		t.Errorf("%+v", x)
	}
	r.undone(x)
	if policy(a) != "standard" {
		t.Error("undo of ai_off")
	}
	r.refused(tools.ProcessDocuments, reachOn("ai_on", a), "Only the person")
}

// A stack takes the shares of its parts along, and they come back with it.
func TestReachOfAStack(t *testing.T) {
	r := reaching(t)
	child := r.Tenant("person", "Kind")
	r.Member(child, r.anna.ID, "admin", "active")
	whole, part := r.doc(r.anna.Tenant, "Akte"), r.doc(r.anna.Tenant, "Seite")
	r.Exec(`update documents set status = 'part', part_of = $1, part_no = 1, part_from = 'filed' where id = $2`, whole, part)
	r.ShareDocument(r.anna.Tenant, whole, r.cleo.Tenant, "edit")
	r.ShareDocument(r.anna.Tenant, part, r.cleo.Tenant, "edit")
	both := func(want string) {
		t.Helper()
		if r.rights(whole) != want || r.rights(part) != want {
			t.Errorf("%q and %q, want %q", r.rights(whole), r.rights(part), want)
		}
	}
	r.refused(tools.RemoveDocuments, reachOn("trash", part), "parts of another one")
	for _, in := range []struct {
		args reachArgs
		asks bool
		want string
	}{
		{reachWith(reachOn("unshare", whole), "person_id", r.cleo.Tenant), false, ""},
		{reachWith(reachOn("permission", whole), "person_id", r.cleo.Tenant, "permission", "read"), false, "Cleo:read"},
		{reachWith(reachOn("move", whole), "person_id", child), true, ""},
	} {
		x := r.do(tools.ShareDocuments, in.args, in.asks, whole)
		both(in.want)
		r.undone(x)
		both("Cleo:edit")
	}
	r.do(tools.RemoveDocuments, reachOn("trash", whole), false, whole)
	r.says(r.do(tools.RemoveDocuments, reachOn("delete", whole), true, whole), "einzeln in den Papierkorb")
	if r.status(whole) != "gone" || r.status(part) != "trashed" {
		t.Errorf("%s, %s", r.status(whole), r.status(part))
	}
}

// The look itself; what of it reaches the model is for the chat to decide.
func TestListTrash(t *testing.T) {
	r := reaching(t)
	gone, secret, foreign := r.doc(r.anna.Tenant, "Stromrechnung"), r.Add(r.anna.Tenant, searchtest.Doc{Title: "Privat", None: true, Pages: []string{"x"}}), r.doc(r.ben.Tenant, "Bens Tagebuch")
	r.ShareDocument(r.ben.Tenant, foreign, r.anna.Tenant, "read")
	r.doc(r.anna.Tenant, "Noch da")
	r.Exec(`update documents set status = 'trashed', trashed_from = 'filed', trashed_at = now() where id = any ($1::uuid[])`, []model.ID{gone, secret, foreign})
	box := &tools.Box{App: r.App, Act: func(ctx context.Context, _ tools.Call, _ tools.Plan) (tools.Output, error) {
		return tools.Output{}, ctx.Err()
	}}
	list := func(s tools.Scope) (titles []string) {
		out, err := box.Run(r.Context(r.anna), tools.Call{Name: tools.ListTrash, Arguments: []byte(`{}`), Scope: s})
		if err != nil {
			t.Fatal(err)
		}
		for _, i := range out.Items {
			titles = append(titles, i.Title)
		}
		return titles
	}
	if got := list(tools.Scope{}); !slices.Equal(got, []string{"Stromrechnung"}) {
		t.Errorf("%v", got)
	}
	for name, s := range map[string]tools.Scope{"other owner": {Tenant: r.ben.Tenant}, "closed": {Closed: []model.ID{r.anna.Tenant}}, "one document": {OneDocument: true, Document: gone}} {
		if got := list(s); len(got) != 0 {
			t.Errorf("%s: %v", name, got)
		}
	}
}

// What lies in the trash goes to the model only after a look there.
func TestTheModelLooksIntoTheTrash(t *testing.T) {
	t.Parallel()
	bad := &obedient{}
	w := start(t, func(a *app.App) error { bad.AI = a.Services.AI(); a.Services.SetAI(bad); return nil })
	anna := w.User("Anna")
	for title, none := range map[string]bool{"Gartenplan": false, "Geheimplan": true} {
		id := w.Add(anna.Tenant, searchtest.Doc{Title: title, None: none, Pages: []string{"x"}})
		w.Exec(`update documents set status = 'trashed', trashed_from = 'filed', trashed_at = now() where id = $1`, id)
	}
	bad.calls = []model.ToolCall{toolCall(tools.ListTrash, map[string]any{})}
	c := newChat(t, w, anna, map[string]any{"mode": "ask"})
	w.Fake.Reset()
	r := read(t, post(w, anna, "/chats/"+string(c.ID)+"/messages", question("Was liegt im Papierkorb?")))
	if r.done == nil || !w.Fake.Saw("Gartenplan") || w.Fake.Saw("Geheimplan") {
		t.Errorf("%+v", r)
	}
}

// What the person agrees to is who gets to see it, not only the name of a group.
func TestSomebodyMoreSinceTheProposal(t *testing.T) {
	r := reaching(t)
	group, child := r.Group("Familie", r.anna, r.ben), r.Tenant("person", "Kind")
	r.Member(child, r.anna.ID, "admin", "active")
	doc, gone := r.doc(r.anna.Tenant, "Stromrechnung"), r.doc(r.anna.Tenant, "Brief")
	share := r.ShareDocument(r.anna.Tenant, gone, r.ben.Tenant, "read")
	r.Exec(`update documents set status = 'trashed', trashed_from = 'filed', trashed_at = now() where id = $1`, gone)
	for name, x := range map[string]struct {
		tool  string
		args  reachArgs
		since func()
	}{
		"group": {tools.ShareDocuments, reachWith(reachOn("share", doc), "person_id", group), func() { r.Member(group, r.cleo.ID, "viewer", "active") }},
		"owner": {tools.ShareDocuments, reachWith(reachOn("move", doc), "person_id", child), func() { r.Member(child, r.ben.ID, "viewer", "active") }},
		"right": {tools.RemoveDocuments, reachOn("restore", gone), func() { r.Exec(`update shares set permission = 'edit' where id = $1`, share) }},
	} {
		a := r.try("ask", x.tool, x.args)[0]
		r.Exec(`update documents set title = title || ' neu'`) // does not matter
		x.since()
		if _, got := decide(r.World, r.anna, r.chat, a, true); got.State != model.ActionFailed || got.Error != "changed" {
			t.Errorf("%s: %+v", name, got)
		}
		a = r.try("ask", x.tool, x.args)[0]
		r.Exec(`update documents set title = title || ' neu'`)
		if _, got := decide(r.World, r.anna, r.chat, a, true); got.State != model.ActionDone {
			t.Errorf("%s, asked again: %+v", name, got)
		}
		if name == "owner" {
			r.undone(a)
		}
	}
}

// Anybody can give an archive the name of somebody else.
func TestTwoOfTheSameName(t *testing.T) {
	r := reaching(t)
	doc, twin := r.doc(r.anna.Tenant, "Stromrechnung"), r.Tenant("person", "Ben")
	r.Member(twin, r.cleo.ID, "admin", "active")
	for id, want := range map[model.ID]string{r.ben.Tenant: "die Person mit eigener Anmeldung", twin: "ohne eigene Anmeldung"} {
		r.says(r.try("ask", tools.ShareDocuments, reachWith(reachOn("share", doc), "person_id", id))[0], "Den Namen „Ben“ gibt es mehrfach", want)
	}
	if a := r.try("ask", tools.ShareDocuments, reachWith(reachOn("share", doc), "person_id", r.cleo.Tenant))[0]; strings.Contains(a.Summary, "mehrfach") {
		t.Errorf("%s", a.Summary)
	}
}

// The old category comes back with the document, unless the person has chosen another one.
func TestMoveBackAndTheCategory(t *testing.T) {
	r := reaching(t, taxonomy.Register)
	child := r.Tenant("person", "Kind")
	r.Member(child, r.anna.ID, "admin", "active")
	garden := dbtest.Get[model.ID](r.Env, `insert into categories (tenant_id, name) values ($1, 'Garten') returning id`, r.anna.Tenant)
	category := func(id model.ID) string {
		return dbtest.Get[string](r.Env, `select coalesce((select c.name from documents d join categories c on c.id = d.category_id where d.id = $1), '')`, id)
	}
	for _, other := range []bool{false, true} {
		doc := r.doc(r.anna.Tenant, "Plan")
		r.Exec(`update documents set category_id = $2 where id = $1`, doc, garden)
		a := r.do(tools.ShareDocuments, reachWith(reachOn("move", doc), "person_id", child), true, doc)
		if !other {
			r.undone(a)
			if category(doc) != "Garten" {
				t.Errorf("%q", category(doc))
			}
			continue
		}
		tax := dbtest.Get[model.ID](r.Env, `select id from categories where tenant_id = $1 and key = 'tax'`, child)
		if status, code := r.As(r.anna).JSON("PATCH", "/documents/"+string(doc), reachArgs{"categoryId": tax}, nil); status != http.StatusOK {
			t.Fatal(status, code)
		}
		if _, a = undo(r.World, r.anna, r.chat, a); a.Error != "conflict" || r.owner(doc) != "Anna" || category(doc) != "Steuer" {
			t.Errorf("%+v, %q", a, category(doc))
		}
	}
}
