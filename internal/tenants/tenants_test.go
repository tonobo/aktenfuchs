package tenants_test

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/tenants"
)

type notifier struct{ notes []model.Notification }

func (n *notifier) Notify(_ context.Context, _ pgx.Tx, x model.Notification) error {
	n.notes = append(n.notes, x)
	return nil
}

func (n *notifier) DocumentFiled(context.Context, pgx.Tx, model.ID) error { return nil }

type body = map[string]any

func start(t *testing.T) (*apptest.Server, *notifier) {
	t.Helper()
	n := &notifier{}
	return apptest.New(t, apptest.Options{Modules: []func(*app.App) error{tenants.Register,
		func(a *app.App) error { a.Services.SetNotifier(n); return nil }}}), n
}

func expect(t *testing.T, c *apptest.Client, method, path string, in any, status int, code string) {
	t.Helper()
	if st, got := c.JSON(method, path, in, nil); st != status || got != code {
		t.Errorf("%s %s %v: %d %s, want %d %s", method, path, in, st, got, status, code)
	}
}

func create(t *testing.T, c *apptest.Client, in body) (x model.Tenant) {
	t.Helper()
	if st, code := c.JSON("POST", "/tenants", in, &x); st != 201 {
		t.Fatalf("create %v: %d %s", in, st, code)
	}
	return x
}

func list(c *apptest.Client) (n []string) {
	for _, t := range apptest.Get[model.Page[model.Tenant]](c, "/tenants").Items {
		n = append(n, t.Name)
	}
	return n
}

// told returns whether the person got an event, by themselves or as a member.
func told(s *apptest.Server, user model.ID) bool {
	return dbtest.Get[bool](s.Env, `select exists (select 1 from events where type = 'membership' and user_id = $1)`, user)
}

func TestCreate(t *testing.T) {
	t.Parallel()
	s, n := start(t)
	anna, ben, cleo, root := s.User("Anna"), s.User("Ben"), s.User("Cleo"), s.User("Root")
	s.Exec(`update users set is_admin = (id = $1)`, root.ID)
	a, b, c, r := s.As(anna), s.As(ben), s.As(cleo), s.As(root)

	shop := create(t, a, body{"kind": "business", "name": " Laden ", "adminUserIds": []model.ID{ben.ID, ben.ID, anna.ID}})
	if shop.Name != "Laden" || *shop.Role != "admin" || shop.HasLogin || shop.Color == "" || len(shop.Members) != 2 || shop.Members[0].Name != "Anna" || !shop.Members[1].Pending {
		t.Errorf("created %+v", shop)
	}
	if len(n.notes) != 1 || n.notes[0].User != ben.ID || n.notes[0].Kind != model.NotifyInvitation || n.notes[0].Params["tenant"] != "Laden" || n.notes[0].Params["from"] != "Anna" {
		t.Errorf("notes = %+v", n.notes)
	}
	if !told(s, ben.ID) || told(s, cleo.ID) {
		t.Error("exactly the invited must be told")
	}
	if got := list(b); !slices.Equal(got, []string{"Ben"}) {
		t.Errorf("Ben is only invited but has %v", got)
	}
	expect(t, c, "GET", "/tenants/"+string(shop.ID), nil, 404, "not_found")

	// Without a list of admins the creator manages it, instance admin or not.
	for _, x := range []*apptest.Client{a, r} {
		if k := create(t, x, body{"kind": "person", "name": "Kind", "color": "#112233"}); k.Role == nil || *k.Role != "admin" || k.Color != "#112233" || len(k.Members) != 1 {
			t.Errorf("child = %+v", k)
		}
	}
	// An instance admin sets it up for the parents and stays outside.
	s.Exec(`delete from events`)
	kid := create(t, r, body{"kind": "person", "name": "Mia", "adminUserIds": []model.ID{anna.ID, ben.ID}})
	if kid.Role != nil || len(kid.Members) != 0 || kid.Name != "Mia" {
		t.Errorf("for the admin: %+v", kid)
	}
	expect(t, r, "GET", "/tenants/"+string(kid.ID), nil, 404, "not_found")
	if !slices.Contains(list(b), "Mia") || !told(s, anna.ID) || !told(s, ben.ID) {
		t.Error("the parents are in at once and are told")
	}
	// For anybody else the others have to agree.
	kid = create(t, a, body{"kind": "person", "name": "Tom", "adminUserIds": []model.ID{ben.ID}})
	if len(kid.Members) != 2 || !kid.Members[1].Pending {
		t.Errorf("members = %+v", kid.Members)
	}

	for _, in := range []body{{"kind": "firm", "name": "x"}, {"kind": "business", "name": " "}, {"kind": "business", "name": "x", "color": "red"},
		{"kind": "business", "name": "x", "adminUserIds": []model.ID{model.NewID()}}} {
		expect(t, a, "POST", "/tenants", in, 422, "unprocessable")
	}
}

func TestMembers(t *testing.T) {
	t.Parallel()
	s, n := start(t)
	anna, ben, cleo := s.User("Anna"), s.User("Ben"), s.User("Cleo")
	a, b, c := s.As(anna), s.As(ben), s.As(cleo)
	group := create(t, a, body{"kind": "virtual", "name": "Eltern"})
	path := "/tenants/" + string(group.ID)
	invite := "/invitations/" + string(group.ID)

	expect(t, c, "POST", path+"/members", body{"userId": cleo.ID, "role": "admin"}, 404, "not_found")
	expect(t, a, "POST", path+"/members", body{"userId": ben.ID, "role": "boss"}, 422, "unprocessable")
	expect(t, a, "POST", path+"/members", body{"userId": model.NewID(), "role": "viewer"}, 422, "unprocessable")
	expect(t, a, "POST", "/tenants/"+string(anna.Tenant)+"/members", body{"userId": ben.ID, "role": "viewer"}, 403, "forbidden")
	var m model.Member
	if st, code := a.JSON("POST", path+"/members", body{"userId": ben.ID, "role": "viewer"}, &m); st != 201 || !m.Pending || m.Name != "Ben" || m.Role != "viewer" {
		t.Errorf("%d %s %+v", st, code, m)
	}
	expect(t, a, "POST", path+"/members", body{"userId": ben.ID, "role": "viewer"}, 409, "conflict")

	// Before accepting there are no rights, and nobody can answer for others.
	expect(t, b, "PATCH", path+"/members/"+string(ben.ID), body{"role": "admin"}, 404, "not_found")
	expect(t, a, "POST", invite+"/accept", nil, 404, "not_found")
	expect(t, c, "POST", invite+"/accept", nil, 404, "not_found")
	s.Exec(`delete from events`)
	expect(t, b, "POST", invite+"/decline", nil, 204, "")
	if !dbtest.Get[bool](s.Env, `select exists (select 1 from events where $1::uuid = any (audience))`, group.ID) {
		t.Error("the members are not told that Ben declined")
	}
	expect(t, b, "POST", invite+"/accept", nil, 404, "not_found")
	if x := apptest.Get[model.Tenant](a, path); len(x.Members) != 1 {
		t.Errorf("members = %+v", x.Members)
	}
	expect(t, a, "POST", path+"/members", body{"userId": ben.ID, "role": "viewer"}, 201, "") // asked again
	expect(t, b, "POST", invite+"/accept", nil, 204, "")
	if len(n.notes) != 2 || !slices.Contains(list(b), "Eltern") {
		t.Errorf("%d notes, Ben has %v", len(n.notes), list(b))
	}

	expect(t, b, "PATCH", path+"/members/"+string(ben.ID), body{"role": "admin"}, 403, "forbidden")
	expect(t, b, "POST", path+"/members", body{"userId": cleo.ID, "role": "viewer"}, 403, "forbidden")
	expect(t, b, "DELETE", path+"/members/"+string(anna.ID), nil, 403, "forbidden")
	expect(t, b, "PATCH", path, body{"name": "Meins"}, 403, "forbidden")
	expect(t, b, "DELETE", path, nil, 403, "forbidden")
	expect(t, a, "DELETE", path+"/members/"+string(anna.ID), nil, 409, "conflict") // the last admin
	expect(t, a, "PATCH", path+"/members/"+string(anna.ID), body{"role": "viewer"}, 409, "conflict")
	expect(t, a, "DELETE", path+"/members/"+string(cleo.ID), nil, 404, "not_found")
	expect(t, a, "DELETE", "/tenants/"+string(anna.Tenant)+"/members/"+string(anna.ID), nil, 403, "forbidden")
	expect(t, a, "PATCH", path+"/members/"+string(ben.ID), body{"role": "admin"}, 200, "")
	expect(t, a, "PATCH", path+"/members/"+string(anna.ID), body{"role": "viewer"}, 200, "") // now there is another
	s.Exec(`delete from events`)
	expect(t, a, "DELETE", path+"/members/"+string(anna.ID), nil, 204, "") // leaving
	if !told(s, anna.ID) || !told(s, ben.ID) || slices.Contains(list(a), "Eltern") {
		t.Error("leaving")
	}
	expect(t, a, "GET", path, nil, 404, "not_found")
	if len(n.notes) != 2 {
		t.Error("who leaves needs no message about it")
	}
	// Taking an invitation back.
	expect(t, b, "POST", path+"/members", body{"userId": cleo.ID, "role": "viewer"}, 201, "")
	expect(t, b, "DELETE", path+"/members/"+string(cleo.ID), nil, 204, "")
	expect(t, c, "POST", invite+"/accept", nil, 404, "not_found")
	if len(n.notes) != 3 {
		t.Errorf("notes = %+v", n.notes)
	}
	// Who is removed by somebody else gets to know it.
	s.Member(model.ID(path[len("/tenants/"):]), cleo.ID, "viewer", "active")
	expect(t, b, "DELETE", path+"/members/"+string(cleo.ID), nil, 204, "")
	if last := n.notes[len(n.notes)-1]; len(n.notes) != 4 || last.Kind != model.NotifyRemoved || last.User != cleo.ID || last.Params["tenant"] != "Eltern" {
		t.Errorf("after the removal: %+v", n.notes)
	}
}

func TestChangeAndDelete(t *testing.T) {
	t.Parallel()
	s, _ := start(t)
	anna, ben, cleo := s.User("Anna"), s.User("Ben"), s.User("Cleo")
	a, b := s.As(anna), s.As(ben)
	shop := create(t, a, body{"kind": "business", "name": "Laden"})
	path := "/tenants/" + string(shop.ID)
	s.Member(shop.ID, ben.ID, "editor", "active")

	var x model.Tenant
	if st, _ := a.JSON("PATCH", path, body{"name": "Werkstatt", "aiPolicyDefault": "none"}, &x); st != 200 || x.Name != "Werkstatt" || x.AIPolicyDefault != "none" || x.Color != shop.Color {
		t.Errorf("%d %+v", st, x)
	}
	for _, in := range []body{{"name": ""}, {"color": "#12"}, {"aiPolicyDefault": "all"}} {
		expect(t, a, "PATCH", path, in, 422, "unprocessable")
	}
	expect(t, s.As(cleo), "PATCH", path, body{"name": "x"}, 404, "not_found")
	expect(t, a, "PATCH", "/tenants/"+string(anna.Tenant), body{"color": "#010203"}, 200, "")

	doc := s.Document(shop.ID, "Beleg")
	expect(t, a, "DELETE", path, nil, 409, "conflict")
	s.Exec(`update documents set status = 'trashed' where id = $1`, doc)
	expect(t, a, "DELETE", path, nil, 409, "conflict") // the trash counts
	s.Exec(`delete from documents where id = $1`, doc)
	expect(t, b, "DELETE", path, nil, 403, "forbidden")
	expect(t, s.As(cleo), "DELETE", path, nil, 404, "not_found")
	expect(t, a, "DELETE", "/tenants/"+string(anna.Tenant), nil, 403, "forbidden")
	s.Tag(shop.ID, "Rest")
	s.Exec(`delete from events`)
	expect(t, a, "DELETE", path, nil, 204, "")
	expect(t, a, "GET", path, nil, 404, "not_found")
	if slices.Contains(list(b), "Werkstatt") {
		t.Error("Ben still has it")
	}

	// A group with shares can go; the documents stay with their owners.
	group := create(t, a, body{"kind": "virtual", "name": "Eltern"})
	mine := s.Document(anna.Tenant, "Meins")
	s.ShareDocument(anna.Tenant, mine, group.ID, "read")
	expect(t, a, "DELETE", "/tenants/"+string(group.ID), nil, 204, "")
	if dbtest.Get[int](s.Env, `select count(*) from documents where id = $1`, mine) != 1 {
		t.Error("the document is gone")
	}
}

func TestDirectory(t *testing.T) {
	t.Parallel()
	s, _ := start(t)
	anna, ben, gone := s.User("Anna"), s.User("Ben"), s.User("Weg")
	s.Exec(`update users set disabled_at = now() where id = $1`, gone.ID)
	group, shop := s.Tenant("virtual", "Eltern"), s.Tenant("business", "Laden")
	s.Member(group, anna.ID, "admin", "active")
	s.Member(group, ben.ID, "viewer", "pending")
	s.Member(shop, ben.ID, "admin", "active")
	see := func(p dbtest.Person) (users, tenants []string) {
		d := apptest.Get[model.Directory](s.As(p), "/directory")
		for _, u := range d.Users {
			users = append(users, u.Name)
		}
		for _, x := range d.Tenants {
			tenants = append(tenants, x.Name)
		}
		return users, tenants
	}
	// Whose archive others look after is told, but not who that is.
	child, alone := s.Tenant("person", "Kind"), s.Tenant("person", "Oma")
	s.Member(child, ben.ID, "admin", "active")
	for _, x := range apptest.Get[model.Directory](s.As(anna), "/directory").Tenants {
		if x.Managed != (x.ID == child) {
			t.Errorf("%s managed by others: %v", x.Name, x.Managed)
		}
	}
	s.Exec(`delete from tenants where id = any ($1::uuid[])`, []model.ID{child, alone})
	if u, x := see(anna); !slices.Equal(u, []string{"Anna", "Ben"}) || !slices.Equal(x, []string{"Anna", "Ben", "Eltern", "Laden"}) {
		t.Errorf("Anna: %v %v", u, x)
	}
	if _, x := see(ben); !slices.Equal(x, []string{"Anna", "Ben", "Laden"}) {
		t.Errorf("Ben knows of a group he is not in: %v", x)
	}
	expect(t, s.Anonymous(), "GET", "/directory", nil, 401, "unauthorized")
}

func TestLimitOfInvitations(t *testing.T) {
	t.Parallel()
	s, _ := start(t)
	anna, ben, cleo := s.User("Anna"), s.User("Ben"), s.User("Cleo")
	a := s.As(anna)
	group := create(t, a, body{"kind": "virtual", "name": "Eltern"}) // nobody is invited yet
	s.Exec(`insert into sent (user_id, n) values ($1, 199) on conflict (user_id) do update set n = 199`, anna.ID)
	expect(t, a, "POST", "/tenants/"+string(group.ID)+"/members", body{"userId": ben.ID, "role": "viewer"}, 201, "")
	expect(t, a, "POST", "/tenants/"+string(group.ID)+"/members", body{"userId": cleo.ID, "role": "viewer"}, 429, "rate_limited")
	expect(t, a, "POST", "/tenants", body{"kind": "virtual", "name": "Freunde", "adminUserIds": []model.ID{ben.ID}}, 429, "rate_limited")
	expect(t, a, "POST", "/tenants", body{"kind": "virtual", "name": "Ohne andere"}, 201, "")
}
