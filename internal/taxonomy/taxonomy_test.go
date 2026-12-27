package taxonomy_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/taxonomy"
)

type body = map[string]any

func start(t *testing.T) *apptest.Server {
	t.Helper()
	return apptest.New(t, apptest.Options{Modules: []func(*app.App) error{taxonomy.Register}})
}

func expect(t *testing.T, c *apptest.Client, method, path string, in any, status int, code string) {
	t.Helper()
	if st, got := c.JSON(method, path, in, nil); st != status || got != code {
		t.Errorf("%s %s %v: %d %s, want %d %s", method, path, in, st, got, status, code)
	}
}

func send[T any](t *testing.T, c *apptest.Client, method, path string, in any) (out T) {
	t.Helper()
	if st, code := c.JSON(method, path, in, &out); st != 200 && st != 201 {
		t.Fatalf("%s %s %v: %d %s", method, path, in, st, code)
	}
	return out
}

func tags(c *apptest.Client, query string) map[string]model.Tag {
	m := map[string]model.Tag{}
	for _, t := range apptest.Get[model.Page[model.Tag]](c, "/tags"+query).Items {
		m[t.Name] = t
	}
	return m
}

func put(s *apptest.Server, tenant, doc, tag model.ID, state string) {
	s.Exec(`insert into document_tags (tenant_id, document_id, tag_id, state) values ($1, $2, $3, $4)`, tenant, doc, tag, state)
}

func TestTags(t *testing.T) {
	t.Parallel()
	s := start(t)
	anna, ben, cleo := s.User("Anna"), s.User("Ben"), s.User("Cleo")
	group := s.Tenant("virtual", "Eltern")
	s.Member(group, anna.ID, "admin", "active")
	shop := s.Tenant("business", "Laden")
	s.Member(shop, anna.ID, "admin", "active")
	s.Member(shop, cleo.ID, "viewer", "active")
	a, b, c := s.As(anna), s.As(ben), s.As(cleo)

	home := send[model.Tag](t, a, "POST", "/tags", body{"tenantId": anna.Tenant, "name": " Haus ", "color": "#112233"})
	power := send[model.Tag](t, a, "POST", "/tags", body{"tenantId": anna.Tenant, "name": "Strom", "parentId": home.ID})
	if home.Name != "Haus" || home.Color != "#112233" || power.Color == "" || *power.ParentID != home.ID {
		t.Errorf("%+v %+v", home, power)
	}
	work := send[model.Tag](t, a, "POST", "/tags", body{"tenantId": shop, "name": "Haus"})
	expect(t, a, "POST", "/tags", body{"tenantId": anna.Tenant, "name": "haus"}, 409, "conflict")
	for _, in := range []body{{"name": "x"}, {"tenantId": anna.Tenant, "name": ""}, {"tenantId": anna.Tenant, "name": "x", "color": "red"},
		{"tenantId": group, "name": "x"}, {"tenantId": anna.Tenant, "name": "x", "parentId": work.ID}} {
		expect(t, a, "POST", "/tags", in, 422, "unprocessable")
	}
	expect(t, b, "POST", "/tags", body{"tenantId": anna.Tenant, "name": "x"}, 403, "forbidden")
	expect(t, c, "POST", "/tags", body{"tenantId": shop, "name": "x"}, 403, "forbidden")

	expect(t, a, "PATCH", "/tags/"+string(home.ID), body{"parentId": power.ID}, 422, "unprocessable") // a circle
	expect(t, a, "PATCH", "/tags/"+string(home.ID), body{"parentId": home.ID}, 422, "unprocessable")
	if x := send[model.Tag](t, a, "PATCH", "/tags/"+string(power.ID), body{"name": "Energie"}); x.Name != "Energie" || x.ParentID == nil {
		t.Errorf("renamed: %+v", x)
	}
	if x := send[model.Tag](t, a, "PATCH", "/tags/"+string(power.ID), body{"parentId": nil}); x.ParentID != nil {
		t.Errorf("without parent: %+v", x)
	}

	// Counts leave out suggestions and the trash. Recipients of a document see
	// its tags there, but not in their lists.
	doc, waiting, trashed := s.Document(anna.Tenant, "A"), s.Document(anna.Tenant, "B"), s.Document(anna.Tenant, "C")
	put(s, anna.Tenant, doc, home.ID, "confirmed")
	put(s, anna.Tenant, waiting, home.ID, "suggested")
	put(s, anna.Tenant, trashed, home.ID, "confirmed")
	s.Exec(`update documents set status = 'trashed' where id = $1`, trashed)
	s.ShareDocument(anna.Tenant, doc, ben.Tenant, "read")
	if got := tags(a, "?tenant="+string(anna.Tenant)); len(got) != 2 || *got["Haus"].DocumentCount != 1 {
		t.Errorf("Anna's tags: %+v", got)
	}
	if got := tags(b, ""); len(got) != 0 {
		t.Errorf("Ben's list: %+v", got)
	}
	for _, x := range []struct {
		method, path string
		in           any
	}{{"PATCH", "", body{"name": "x"}}, {"DELETE", "", nil}, {"POST", "/merge", body{"intoId": power.ID}}} {
		expect(t, b, x.method, "/tags/"+string(home.ID)+x.path, x.in, 403, "forbidden") // sees it on the document
		expect(t, c, x.method, "/tags/"+string(home.ID)+x.path, x.in, 404, "not_found")
	}
	expect(t, a, "DELETE", "/tags/"+string(power.ID), nil, 204, "")
	expect(t, a, "DELETE", "/tags/"+string(power.ID), nil, 404, "not_found")
}

func TestMergeTags(t *testing.T) {
	t.Parallel()
	s := start(t)
	anna, ben, cleo := s.User("Anna"), s.User("Ben"), s.User("Cleo")
	a := s.As(anna)
	from, into, child, foreign := s.Tag(anna.Tenant, "Auto"), s.Tag(anna.Tenant, "KFZ"), s.Tag(anna.Tenant, "Reifen"), s.Tag(ben.Tenant, "Ben")
	s.Exec(`update tags set parent_id = $1 where id = any ($2::uuid[])`, from, []model.ID{into, child})
	one, two, three := s.Document(anna.Tenant, "1"), s.Document(anna.Tenant, "2"), s.Document(anna.Tenant, "3")
	put(s, anna.Tenant, one, from, "confirmed")
	put(s, anna.Tenant, two, from, "confirmed")
	put(s, anna.Tenant, two, into, "suggested")
	put(s, anna.Tenant, three, into, "confirmed")
	s.Exec(`insert into shares (owner_tenant, tag_id, target_tenant) values ($1, $2, $3), ($1, $4, $5)`, anna.Tenant, from, ben.Tenant, into, cleo.Tenant)
	channel := model.NewID()
	s.Exec(`insert into channels (id, tenant_id, kind, name, default_tag_ids) values ($1, $2, 'watch', 'Scanner', $3::uuid[])`, channel, anna.Tenant, []model.ID{from})

	for _, to := range []model.ID{"", from, foreign, model.NewID()} {
		expect(t, a, "POST", "/tags/"+string(from)+"/merge", body{"intoId": to}, 422, "unprocessable")
	}
	s.Exec(`delete from events`)
	// Cleo would get the other tag's documents and what the scanner brings.
	var refused struct{ Error httpx.Error }
	resp := a.Request("POST", "/tags/"+string(from)+"/merge", strings.NewReader(`{"intoId": "`+string(into)+`"}`), http.Header{"Content-Type": {"application/json"}})
	err := json.NewDecoder(resp.Body).Decode(&refused)
	_ = resp.Body.Close()
	if err != nil || resp.StatusCode != 409 || refused.Error.Code != "would_share" || refused.Error.Fields["with"] != "Cleo" || refused.Error.Fields["documents"] != "2" {
		t.Errorf("without asking: %d %+v, %v", resp.StatusCode, refused.Error, err)
	}
	if n := dbtest.Get[int](s.Env, `select count(*) from document_grants where target_tenant = $1`, cleo.Tenant); n != 1 {
		t.Errorf("after the refusal Cleo has %d documents", n)
	}
	s.Exec(`delete from events`)
	expect(t, a, "POST", "/tags/"+string(from)+"/merge", body{"intoId": into, "share": true}, 204, "")
	if n := dbtest.Get[int](s.Env, `select count(*) from audit_log where action = 'shared' and document_id = any ($1::uuid[]) and detail ->> 'to' = 'Cleo' and detail ->> 'name' = 'KFZ'`, []model.ID{one, two}); n != 2 {
		t.Errorf("%d histories say that Cleo sees the document now", n)
	}
	// Nothing new for anybody, so no question.
	same := s.Tag(anna.Tenant, "Wagen")
	put(s, anna.Tenant, three, same, "confirmed")
	expect(t, a, "POST", "/tags/"+string(same)+"/merge", body{"intoId": into}, 204, "")
	got := tags(a, "")
	if len(got) != 2 || *got["KFZ"].DocumentCount != 3 || got["KFZ"].ParentID != nil || *got["Reifen"].ParentID != into {
		t.Errorf("tags = %+v", got)
	}
	grants := func(tenant model.ID) int {
		return dbtest.Get[int](s.Env, `select count(*) from document_grants where target_tenant = $1`, tenant)
	}
	if grants(ben.Tenant) != 0 || grants(cleo.Tenant) != 3 {
		t.Errorf("Ben has %d documents, Cleo %d", grants(ben.Tenant), grants(cleo.Tenant))
	}
	if x := dbtest.Get[[]model.ID](s.Env, `select default_tag_ids from channels where id = $1`, channel); !slices.Equal(x, []model.ID{into}) {
		t.Errorf("the channel sets %v", x)
	}
	for _, p := range []model.ID{ben.Tenant, cleo.Tenant} {
		if !dbtest.Get[bool](s.Env, `select exists (select 1 from events where type = 'membership' and $1::uuid = any (audience))`, p) {
			t.Error("a recipient was not told")
		}
	}
}

func TestCorrespondents(t *testing.T) {
	t.Parallel()
	s := start(t)
	anna, ben := s.User("Anna"), s.User("Ben")
	a, b := s.As(anna), s.As(ben)
	works := send[model.Correspondent](t, a, "POST", "/correspondents", body{"tenantId": anna.Tenant, "name": "Stadtwerke", "aliases": []string{" SW ", "SW", ""},
		"emailDomains": []string{"Post@Example.ORG"}, "ibans": []string{"de02 1203 0000 0000 2020 51"}})
	if !slices.Equal(works.Aliases, []string{"SW"}) || !slices.Equal(works.EmailDomains, []string{"example.org"}) || !slices.Equal(works.IBANs, []string{"DE02120300000000202051"}) {
		t.Errorf("%+v", works)
	}
	old := send[model.Correspondent](t, a, "POST", "/correspondents", body{"tenantId": anna.Tenant, "name": "Stadtwerke GmbH", "aliases": []string{"Werke"}})
	expect(t, a, "POST", "/correspondents", body{"tenantId": anna.Tenant, "name": "stadtwerke"}, 409, "conflict")
	path := "/correspondents/" + string(old.ID)
	expect(t, a, "PATCH", path, body{"name": "Stadtwerke"}, 409, "conflict")
	if x := send[model.Correspondent](t, a, "PATCH", path, body{"emailDomains": []string{"alt.example.org"}}); x.Name != "Stadtwerke GmbH" || len(x.Aliases) != 1 || len(x.EmailDomains) != 1 {
		t.Errorf("%+v", x)
	}
	doc := s.Document(anna.Tenant, "Rechnung")
	s.Exec(`update documents set correspondent_id = $2 where id = $1`, doc, old.ID)
	s.ShareDocument(anna.Tenant, doc, ben.Tenant, "edit")
	expect(t, b, "PATCH", path, body{"name": "x"}, 404, "not_found")
	expect(t, b, "DELETE", path, nil, 404, "not_found")
	expect(t, b, "POST", path+"/merge", body{"intoId": works.ID}, 404, "not_found")
	if n := apptest.Get[model.Page[model.Correspondent]](b, "/correspondents").Total; n != 0 {
		t.Errorf("Ben's list has %d", n)
	}
	expect(t, a, "POST", path+"/merge", body{"intoId": works.ID}, 204, "")
	all := apptest.Get[model.Page[model.Correspondent]](a, "/correspondents").Items
	if len(all) != 1 || *all[0].DocumentCount != 1 || !slices.Contains(all[0].Aliases, "Stadtwerke GmbH") || len(all[0].Aliases) != 3 || len(all[0].EmailDomains) != 2 {
		t.Errorf("merged: %+v", all)
	}
	if n := dbtest.Get[string](s.Env, `select correspondent_name from documents where id = $1`, doc); n != "Stadtwerke" {
		t.Errorf("the document says %q", n)
	}
	expect(t, a, "DELETE", "/correspondents/"+string(works.ID), nil, 204, "")
}

func TestCategories(t *testing.T) {
	t.Parallel()
	s := start(t)
	anna, ben := s.User("Anna"), s.User("Ben")
	a, b := s.As(anna), s.As(ben)
	var tax model.Category
	for _, x := range apptest.Get[model.Page[model.Category]](a, "/categories").Items {
		if x.Key != nil && *x.Key == "tax" {
			tax = x
		}
	}
	hobby := send[model.Category](t, a, "POST", "/categories", body{"tenantId": anna.Tenant, "name": "Hobby"})
	if hobby.Key != nil || hobby.Color == "" {
		t.Errorf("%+v", hobby)
	}
	path := "/categories/" + string(tax.ID)
	if x := send[model.Category](t, a, "PATCH", path, body{"color": "#445566"}); x.Key == nil || x.Color != "#445566" {
		t.Errorf("another color: %+v", x)
	}
	doc, foreign := s.Document(anna.Tenant, "Bescheid"), s.Document(ben.Tenant, "Von Ben")
	s.ShareDocument(ben.Tenant, foreign, anna.Tenant, "read")
	s.Exec(`update documents set category_id = $2 where id = $1`, doc, tax.ID)
	s.Exec(`insert into document_categories (tenant_id, document_id, category_id) values ($1, $2, $3)`, anna.Tenant, foreign, tax.ID)
	if x := send[model.Category](t, a, "PATCH", path, body{"name": "Finanzamt"}); x.Key != nil || x.Name != "Finanzamt" {
		t.Errorf("another name: %+v", x)
	}
	expect(t, b, "PATCH", path, body{"name": "x"}, 404, "not_found")
	expect(t, b, "POST", path+"/merge", body{"intoId": hobby.ID}, 404, "not_found")
	expect(t, a, "POST", path+"/merge", body{"intoId": hobby.ID}, 204, "")
	if n := dbtest.Get[string](s.Env, `select category_name from documents where id = $1`, doc); n != "Hobby" {
		t.Errorf("the document says %q", n)
	}
	if n := dbtest.Get[int](s.Env, `select count(*) from document_categories where category_id = $1`, hobby.ID); n != 1 {
		t.Error("Anna's category on Ben's document is lost")
	}
	expect(t, a, "DELETE", "/categories/"+string(hobby.ID), nil, 204, "")
	expect(t, a, "DELETE", "/categories/"+string(hobby.ID), nil, 404, "not_found")
}
