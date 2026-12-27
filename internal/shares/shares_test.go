package shares_test

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/documents"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/shares"
)

type notifier struct{ notes []model.Notification }

func (n *notifier) Notify(_ context.Context, _ pgx.Tx, x model.Notification) error {
	n.notes = append(n.notes, x)
	return nil
}
func (n *notifier) DocumentFiled(context.Context, pgx.Tx, model.ID) error { return nil }

func start(t *testing.T) (*apptest.Server, *notifier) {
	t.Helper()
	n := &notifier{}
	return apptest.New(t, apptest.Options{Modules: []func(*app.App) error{shares.Register, documents.Register,
		func(a *app.App) error { a.Services.SetNotifier(n); return nil }}}), n
}

type input struct {
	Subject    string   `json:"subject"`
	SubjectID  model.ID `json:"subjectId"`
	Target     model.ID `json:"targetTenantId"`
	Permission string   `json:"permission,omitempty"`
}

func want(t *testing.T, what string, status int, code string, wantStatus int, wantCode string) {
	t.Helper()
	if status != wantStatus || code != wantCode {
		t.Errorf("%s: %d %s, want %d %s", what, status, code, wantStatus, wantCode)
	}
}

// audience returns who got the last event.
func audience(s *apptest.Server) (typ string, tenants []model.ID) {
	return dbtest.Get[string](s.Env, `select type from events order by id desc limit 1`),
		dbtest.Get[[]model.ID](s.Env, `select audience from events order by id desc limit 1`)
}

func TestShareADocument(t *testing.T) {
	t.Parallel()
	s, n := start(t)
	anna, ben, cleo := s.User("Anna"), s.User("Ben"), s.User("Cleo")
	doc := s.Document(anna.Tenant, "Mietvertrag")
	s.Exec(`insert into document_suggestions (document_id, kind, target_tenant, reason) values ($1, 'share', $2, 'named_person'), ($1, 'share', $3, 'named_person')`, doc, ben.Tenant, cleo.Tenant)
	a, b, c := s.As(anna), s.As(ben), s.As(cleo)
	path := "/documents/" + string(doc)

	var share model.Share
	st, code := a.JSON("POST", "/shares", input{"document", doc, ben.Tenant, ""}, &share)
	want(t, "share", st, code, 201, "")
	if share.Permission != "read" || share.SubjectName != "Mietvertrag" || share.TargetName != "Ben" || share.OwnerTenantID != anna.Tenant || share.TargetKind != "person" {
		t.Errorf("share = %+v", share)
	}
	if typ, who := audience(s); typ != "document" || !slices.Contains(who, ben.Tenant) || slices.Contains(who, cleo.Tenant) {
		t.Errorf("event %s for %v", typ, who)
	}
	if len(n.notes) != 1 || n.notes[0].Tenant != ben.Tenant || n.notes[0].Params["from"] != "Anna" {
		t.Errorf("notes = %+v", n.notes)
	}
	st, code = a.JSON("POST", "/shares", input{"document", doc, ben.Tenant, "edit"}, nil)
	want(t, "share twice", st, code, 409, "conflict")

	d := apptest.Get[model.DocumentDetail](a, path)
	if len(d.Suggestions) != 1 || d.Suggestions[0].TenantID != cleo.Tenant {
		t.Errorf("only the suggestion acted on is done: %+v", d.Suggestions)
	}
	if d.History[0].Action != "shared" || d.History[0].Detail["to"] != "Ben" {
		t.Errorf("history = %+v", d.History)
	}
	if d := apptest.Get[model.DocumentDetail](b, path); d.Access.Owner || d.Access.CanEdit {
		t.Errorf("Ben's access = %+v", d.Access)
	}
	st, code = c.JSON("GET", path, nil, nil)
	want(t, "Cleo reads", st, code, 404, "not_found")
	if l := apptest.Get[model.Page[model.Share]](c, "/shares"); l.Total != 0 {
		t.Errorf("Cleo sees shares: %+v", l.Items)
	}
	if l := apptest.Get[model.Page[model.Share]](b, "/shares"); l.Total != 1 || l.Items[0].ID != share.ID {
		t.Errorf("Ben's shares = %+v", l.Items)
	}

	// Recipients and strangers cannot change or pass on anything.
	change := map[string]string{"permission": "edit"}
	for _, x := range []struct {
		who    string
		client *apptest.Client
		status int
		code   string
	}{{"Ben", b, 403, "forbidden"}, {"Cleo", c, 404, "not_found"}} {
		st, code = x.client.JSON("PATCH", "/shares/"+string(share.ID), change, nil)
		want(t, x.who+" changes", st, code, x.status, x.code)
		st, code = x.client.JSON("POST", "/shares", input{"document", doc, cleo.Tenant, "read"}, nil)
		want(t, x.who+" passes on", st, code, x.status, x.code)
	}

	st, code = c.JSON("DELETE", "/shares/"+string(share.ID), nil, nil)
	want(t, "Cleo revokes", st, code, 404, "not_found")

	st, code = a.JSON("PATCH", "/shares/"+string(share.ID), change, &share)
	want(t, "allow editing", st, code, 200, "")
	if d := apptest.Get[model.DocumentDetail](b, path); !d.Access.CanEdit || share.Permission != "edit" {
		t.Error("Ben still cannot edit")
	}
	// In the trash the recipient sees neither the document nor its share.
	s.Exec(`update documents set status = 'trashed' where id = $1`, doc)
	if l := apptest.Get[model.Page[model.Share]](b, "/shares"); l.Total != 0 {
		t.Errorf("Ben sees a share of a trashed document: %+v", l.Items)
	}
	st, code = a.JSON("POST", "/shares", input{"document", doc, cleo.Tenant, "read"}, nil)
	want(t, "share from the trash", st, code, 409, "conflict")
	s.Exec(`update documents set status = 'filed' where id = $1`, doc)

	st, code = a.JSON("DELETE", "/shares/"+string(share.ID), nil, nil)
	want(t, "revoke", st, code, 204, "")
	if typ, who := audience(s); typ != "document" || !slices.Contains(who, ben.Tenant) {
		t.Errorf("after revoking: event %s for %v", typ, who)
	}
	st, code = b.JSON("GET", path, nil, nil)
	want(t, "Ben after revoking", st, code, 404, "not_found")
	st, code = a.JSON("DELETE", "/shares/"+string(share.ID), nil, nil)
	want(t, "revoke twice", st, code, 404, "not_found")
	st, code = a.JSON("POST", "/shares", input{"document", doc, ben.Tenant, "read"}, nil)
	want(t, "share again", st, code, 201, "")
}

func TestShareTargets(t *testing.T) {
	t.Parallel()
	s, _ := start(t)
	anna, ben := s.User("Anna"), s.User("Ben")
	parents, others := s.Tenant("virtual", "Eltern"), s.Tenant("virtual", "Verein")
	s.Member(parents, anna.ID, "viewer", "active")
	s.Member(parents, ben.ID, "viewer", "pending")
	s.Member(others, ben.ID, "admin", "active")
	shop := s.Tenant("business", "Laden")
	s.Member(shop, anna.ID, "viewer", "active")
	doc, shopDoc := s.Document(anna.Tenant, "Zeugnis"), s.Document(shop, "Beleg")
	a, b := s.As(anna), s.As(ben)

	for what, target := range map[string]model.ID{"a group of others": others, "nothing known": model.NewID(), "nobody": "", "oneself": anna.Tenant} {
		st, code := a.JSON("POST", "/shares", input{"document", doc, target, "read"}, nil)
		want(t, what, st, code, 422, "unprocessable")
	}
	st, code := a.JSON("POST", "/shares", input{"folder", doc, ben.Tenant, "read"}, nil)
	want(t, "unknown subject", st, code, 422, "unprocessable")
	st, code = a.JSON("POST", "/shares", input{"document", doc, ben.Tenant, "admin"}, nil)
	want(t, "unknown permission", st, code, 422, "unprocessable")
	st, code = a.JSON("POST", "/shares", input{"document", shopDoc, ben.Tenant, "read"}, nil)
	want(t, "as a viewer of the owner", st, code, 403, "forbidden")

	st, code = a.JSON("POST", "/shares", input{"document", doc, parents, "read"}, nil)
	want(t, "own group", st, code, 201, "")
	path := "/documents/" + string(doc)
	st, code = b.JSON("GET", path, nil, nil)
	want(t, "invited only", st, code, 404, "not_found")
	s.Member(parents, ben.ID, "viewer", "active")
	apptest.Get[model.DocumentDetail](b, path)
	s.Exec(`delete from memberships where tenant_id = $1 and user_id = $2`, parents, ben.ID)
	st, code = b.JSON("GET", path, nil, nil)
	want(t, "after leaving", st, code, 404, "not_found")
}

func TestShareTagsAndChannels(t *testing.T) {
	t.Parallel()
	s, _ := start(t)
	anna, ben, cleo := s.User("Anna"), s.User("Ben"), s.User("Cleo")
	tag := s.Tag(anna.Tenant, "Haus")
	channel := dbtest.Get[model.ID](s.Env, `select id from channels where tenant_id = $1`, anna.Tenant)
	confirmed, suggested, arrived := s.Document(anna.Tenant, "A"), s.Document(anna.Tenant, "B"), s.Document(anna.Tenant, "C")
	s.Exec(`insert into document_tags (tenant_id, document_id, tag_id, state) values ($1, $2, $4, 'confirmed'), ($1, $3, $4, 'suggested')`, anna.Tenant, confirmed, suggested, tag)
	s.Exec(`update documents set channel_id = $1 where id = $2`, channel, arrived)
	a, b := s.As(anna), s.As(ben)
	sees := func(want ...model.ID) {
		t.Helper()
		for _, id := range []model.ID{confirmed, suggested, arrived} {
			st, _ := b.JSON("GET", "/documents/"+string(id), nil, nil)
			if (st == 200) != slices.Contains(want, id) {
				t.Errorf("Ben gets %d for a document, visible should be %v", st, want)
			}
		}
	}

	for _, x := range []struct {
		subject string
		id      model.ID
	}{{"tag", tag}, {"channel", channel}} {
		st, code := b.JSON("POST", "/shares", input{x.subject, x.id, cleo.Tenant, "read"}, nil)
		want(t, "foreign "+x.subject, st, code, 404, "not_found")
	}
	sees()
	var byTag, byChannel model.Share
	st, code := a.JSON("POST", "/shares", input{"tag", tag, ben.Tenant, "read"}, &byTag)
	want(t, "share a tag", st, code, 201, "")
	sees(confirmed)
	if typ, who := audience(s); typ != "membership" || !slices.Contains(who, ben.Tenant) || slices.Contains(who, cleo.Tenant) {
		t.Errorf("event %s for %v", typ, who)
	}
	st, code = a.JSON("POST", "/shares", input{"channel", channel, ben.Tenant, "edit"}, &byChannel)
	want(t, "share a channel", st, code, 201, "")
	sees(confirmed, arrived)
	got := map[string]bool{}
	for _, x := range apptest.Get[model.Page[model.Share]](b, "/shares").Items {
		got[string(x.Subject)+" "+x.SubjectName] = true
	}
	if !got["tag Haus"] || !got["channel Upload"] || len(got) != 2 {
		t.Errorf("Ben's shares = %v", got)
	}
	// Ben sees the tag now, but it is not his to share.
	st, code = b.JSON("POST", "/shares", input{"tag", tag, cleo.Tenant, "read"}, nil)
	want(t, "pass on a tag", st, code, 403, "forbidden")

	for _, id := range []model.ID{byTag.ID, byChannel.ID} {
		st, code = a.JSON("DELETE", "/shares/"+string(id), nil, nil)
		want(t, "revoke", st, code, 204, "")
	}
	sees()
}

// Who gets something can say no to it. The owner finds that in the history.
func TestRecipientEndsAShare(t *testing.T) {
	t.Parallel()
	s, _ := start(t)
	anna, ben, cleo := s.User("Anna"), s.User("Ben"), s.User("Cleo")
	group := s.Tenant("virtual", "Eltern")
	s.Member(group, ben.ID, "editor", "active")
	s.Member(group, cleo.ID, "viewer", "active")
	a, b, c := s.As(anna), s.As(ben), s.As(cleo)
	doc, tag := s.Document(anna.Tenant, "Mietvertrag"), s.Tag(anna.Tenant, "Wohnung")
	path := "/documents/" + string(doc)
	event := func(what, kind string, targets ...model.ID) {
		t.Helper()
		typ, who := audience(s)
		if typ != kind {
			t.Errorf("%s: event %s", what, typ)
		}
		for _, x := range append(targets, anna.Tenant) {
			if !slices.Contains(who, x) {
				t.Errorf("%s: %s is not told", what, x)
			}
		}
	}

	for _, permission := range []string{"read", "edit"} {
		share := s.ShareDocument(anna.Tenant, doc, ben.Tenant, permission)
		st, code := b.JSON("DELETE", "/shares/"+string(share), nil, nil)
		want(t, "Ben ends a share", st, code, 204, "")
		event("document", "document", ben.Tenant)
		st, code = b.JSON("GET", path, nil, nil)
		want(t, "Ben reads", st, code, 404, "not_found")
		h := apptest.Get[model.DocumentDetail](a, path).History
		if h[0].Action != "unshared" || h[0].Actor != "Ben" || h[0].Detail["to"] != "Ben" || h[0].Detail["permission"] != permission {
			t.Errorf("history = %+v", h[0])
		}
		s.Exec(`delete from audit_log`)
	}

	// In a group it ends for all, so a viewer cannot do it.
	share := s.ShareDocument(anna.Tenant, doc, group, "edit")
	st, code := c.JSON("DELETE", "/shares/"+string(share), nil, nil)
	want(t, "a viewer of the group", st, code, 403, "forbidden")
	st, code = b.JSON("DELETE", "/shares/"+string(share), nil, nil)
	want(t, "an editor of the group", st, code, 204, "")
	st, code = c.JSON("GET", path, nil, nil)
	want(t, "Cleo reads", st, code, 404, "not_found")

	s.Exec(`insert into document_tags (tenant_id, document_id, tag_id) values ($1, $2, $3)`, anna.Tenant, doc, tag)
	var byTag model.Share
	st, code = a.JSON("POST", "/shares", input{"tag", tag, ben.Tenant, "read"}, &byTag)
	want(t, "share a tag", st, code, 201, "")
	st, code = b.JSON("DELETE", "/shares/"+string(byTag.ID), nil, nil)
	want(t, "Ben ends the share of a tag", st, code, 204, "")
	event("tag", "membership", ben.Tenant)
	st, code = b.JSON("GET", path, nil, nil)
	want(t, "Ben reads", st, code, 404, "not_found")
	got := dbtest.Get[string](s.Env, `select concat_ws(' ', actor_name, detail->>'subject', detail->>'name', detail->>'to') from audit_log where action = 'unshared' and document_id is null`)
	if got != "Ben tag Wohnung Ben" {
		t.Errorf("log = %q", got)
	}
}

func TestLimitOfNewShares(t *testing.T) {
	t.Parallel()
	s, _ := start(t)
	anna, ben := s.User("Anna"), s.User("Ben")
	a := s.As(anna)
	share := func() (int, string) {
		return a.JSON("POST", "/shares", input{"document", s.Document(anna.Tenant, "x"), ben.Tenant, "read"}, nil)
	}
	st, code := share()
	want(t, "the first", st, code, 201, "")
	s.Exec(`update sent set n = 199 where user_id = $1`, anna.ID)
	st, code = share()
	want(t, "number 200", st, code, 201, "")
	for range 2 {
		st, code = share()
		want(t, "one more", st, code, 429, "rate_limited")
	}
	if n := dbtest.Get[int](s.Env, `select count(*) from shares`); n != 2 {
		t.Errorf("%d shares", n)
	}
	st, code = s.As(ben).JSON("POST", "/shares", input{"document", s.Document(ben.Tenant, "y"), anna.Tenant, "read"}, nil)
	want(t, "somebody else", st, code, 201, "")
	s.Exec(`update sent set since = now() - interval '61 minutes'`)
	st, code = share()
	want(t, "an hour later", st, code, 201, "")
}
