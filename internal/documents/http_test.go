package documents_test

import (
	"fmt"
	"net/http"
	"slices"
	"testing"

	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
)

type body = map[string]any

func expect(t *testing.T, c *apptest.Client, method, path string, in any, status int, code string) {
	t.Helper()
	if st, got := c.JSON(method, path, in, nil); st != status || got != code {
		t.Errorf("%s %s %v: %d %s, want %d %s", method, path, in, st, got, status, code)
	}
}

func send(t *testing.T, c *apptest.Client, method, path string, in any) (d model.DocumentDetail) {
	t.Helper()
	if st, code := c.JSON(method, path, in, &d); st != http.StatusOK {
		t.Fatalf("%s %s %v: %d %s", method, path, in, st, code)
	}
	return d
}

func at(id model.ID) string { return "/documents/" + string(id) }

// told returns whether the newest events of the document reached the tenant.
func told(s *apptest.Server, doc, tenant model.ID) bool {
	return dbtest.Get[bool](s.Env, `select coalesce(bool_or($2::uuid = any (audience)), false) from events where document_id = $1`, doc, tenant)
}

func forget(s *apptest.Server) { s.Exec(`delete from events`) }

func actions(d model.DocumentDetail) (a []string) {
	for _, h := range d.History {
		a = append(a, h.Action)
	}
	return a
}

func category(s *apptest.Server, tenant model.ID, key string) model.ID {
	return dbtest.Get[model.ID](s.Env, `select id from categories where tenant_id = $1 and key = $2`, tenant, key)
}

func TestPatchByOwner(t *testing.T) {
	t.Parallel()
	s, r := start(t)
	anna, ben := s.User("Anna"), s.User("Ben")
	doc := inbox(s, anna.Tenant, "Scan 1")
	a, b := s.As(anna), s.As(ben)
	want, refused, own, foreign := s.Tag(anna.Tenant, "Strom"), s.Tag(anna.Tenant, "Familie"), s.Tag(anna.Tenant, "Haus"), s.Tag(ben.Tenant, "Ben")
	shareTag(s, anna.Tenant, refused, ben.Tenant)
	suggest(s, anna.Tenant, doc, want)
	suggest(s, anna.Tenant, doc, refused)

	d := send(t, a, "PATCH", at(doc), body{"title": " Strom\u0000rechnung\nMai ", "docDate": "2026-05-02", "correspondentName": "Stadtwerke",
		"categoryId": category(s, anna.Tenant, "electricity"), "lang": "de", "tagIds": []model.ID{own}, "suggestedTagIds": []model.ID{want}})
	if d.Title != "Stromrechnung Mai" || *d.DocDate != "2026-05-02" || d.Correspondent.Name != "Stadtwerke" || d.Correspondent.ID == nil ||
		*d.Category.Key != "electricity" || *d.Lang != "de" || !slices.Equal(names(d.Tags), []string{"Haus"}) || !slices.Equal(names(d.SuggestedTags), []string{"Strom"}) {
		t.Errorf("after the patch: %+v", d.Document)
	}
	if d.History[0].Action != "updated" || len(d.History[0].Detail["fields"].([]any)) != 7 {
		t.Errorf("history = %+v", d.History)
	}
	for _, tc := range []body{
		{"title": "  "}, {"title": nil}, {"lang": "fr"}, {"aiPolicy": "maybe"}, {"aiPolicy": nil}, {"tagIds": nil},
		{"tagIds": []model.ID{foreign}}, {"tagIds": []model.ID{model.NewID()}}, {"categoryId": category(s, ben.Tenant, "tax")},
		{"suggestedTagIds": []model.ID{refused}}, {"suggestedTagIds": []model.ID{want, own, foreign}},
	} {
		tc["correspondentName"] = "Darf nicht bleiben"
		expect(t, a, "PATCH", at(doc), tc, 422, "unprocessable")
	}
	expect(t, a, "PATCH", at(doc), body{"docDate": "gestern"}, 400, "bad_request")
	expect(t, a, "PATCH", at(doc), body{"titel": "x"}, 400, "bad_request")

	// The refused tag is gone: filing must not share the document through it.
	d = send(t, a, "POST", at(doc)+"/file", nil)
	if d.Status != "filed" || !slices.Equal(names(d.Tags), []string{"Haus", "Strom"}) || len(d.SuggestedTags) != 0 || d.Correspondent.Name != "Stadtwerke" {
		t.Errorf("filed: %+v", d.Document)
	}
	expect(t, b, "GET", at(doc), nil, 404, "not_found")
	if len(r.filed) != 1 || len(r.derived) != 1 {
		t.Errorf("filed %d, derived %d", len(r.filed), len(r.derived))
	}

	// null clears, missing fields stay.
	d = send(t, a, "PATCH", at(doc), body{"docDate": nil, "categoryId": nil, "correspondentName": nil, "lang": nil})
	if d.DocDate != nil || d.Category != nil || d.Correspondent != nil || d.Lang != nil || d.Title != "Stromrechnung Mai" || len(d.Tags) != 2 {
		t.Errorf("cleared: %+v", d.Document)
	}
	if d = send(t, a, "PATCH", at(doc), body{"aiPolicy": "none"}); d.AIPolicy != "none" || d.History[0].Action != "policy_changed" {
		t.Errorf("policy %s, history %+v", d.AIPolicy, d.History[0])
	}
}

func TestFileAndUnfile(t *testing.T) {
	t.Parallel()
	s, _ := start(t)
	anna, ben, cleo := s.User("Anna"), s.User("Ben"), s.User("Cleo")
	a, b := s.As(anna), s.As(ben)
	doc := inbox(s, anna.Tenant, "Rechnung")
	before, shared, set, plain := s.Tag(anna.Tenant, "Alt"), s.Tag(anna.Tenant, "Familie"), s.Tag(anna.Tenant, "Selbst"), s.Tag(anna.Tenant, "Strom")
	shareTag(s, anna.Tenant, shared, ben.Tenant)
	s.Exec(`insert into document_tags (tenant_id, document_id, tag_id) values ($1, $2, $3)`, anna.Tenant, doc, before)
	suggest(s, anna.Tenant, doc, shared)
	suggest(s, anna.Tenant, doc, set)
	suggest(s, anna.Tenant, doc, plain)
	s.Exec(`insert into document_suggestions (document_id, kind, target_tenant, reason) values ($1, 'share', $2, 'named_person'), ($1, 'share', $3, 'named_person')`, doc, ben.Tenant, cleo.Tenant)

	d := send(t, a, "POST", at(doc)+"/file", nil)
	if !slices.Equal(names(d.Tags), []string{"Alt", "Selbst", "Strom"}) || !slices.Equal(names(d.SuggestedTags), []string{"Familie"}) || len(d.Suggestions) != 1 || d.Suggestions[0].TenantID != ben.Tenant {
		t.Errorf("filed: tags %v, suggested %v, suggestions %+v", names(d.Tags), names(d.SuggestedTags), d.Suggestions)
	}
	expect(t, b, "GET", at(doc), nil, 404, "not_found") // to file is not to share
	if d = send(t, a, "PATCH", at(doc), body{"tagIds": []model.ID{before, shared, set, plain}}); len(d.Tags) != 4 || len(d.Suggestions) != 0 {
		t.Errorf("tag set: tags %v, suggestions %+v", names(d.Tags), d.Suggestions)
	}
	apptest.Get[model.DocumentDetail](b, at(doc)) // a confirmed tag shares
	expect(t, b, "POST", at(doc)+"/unfile", nil, 403, "forbidden")
	send(t, a, "POST", at(doc)+"/file", nil) // twice is once
	// An edit afterwards sends the whole list; "Selbst" is removed and set again by hand.
	send(t, a, "PATCH", at(doc), body{"tagIds": []model.ID{before, shared, plain}})
	send(t, a, "PATCH", at(doc), body{"tagIds": []model.ID{before, shared, plain, set}})

	forget(s)
	d = send(t, a, "POST", at(doc)+"/unfile", nil)
	if d.Status != "inbox" || !slices.Equal(names(d.Tags), []string{"Alt", "Familie", "Selbst"}) || !slices.Equal(names(d.SuggestedTags), []string{"Strom"}) {
		t.Errorf("unfiled: %s %v, suggested %v", d.Status, names(d.Tags), names(d.SuggestedTags))
	}
	if len(d.Suggestions) != 1 || d.Suggestions[0].TenantID != cleo.Tenant {
		t.Errorf("suggestions after unfile = %+v", d.Suggestions)
	}
	apptest.Get[model.DocumentDetail](b, at(doc)) // Anna has set the tag that shares
	expect(t, a, "POST", at(doc)+"/unfile", nil, 409, "conflict")
	if got := actions(d); !slices.Equal(got, []string{"unfiled", "updated", "updated", "updated", "filed"}) {
		t.Errorf("history = %v", got)
	}

	s.Exec(`update documents set status = 'processing' where id = $1`, doc)
	expect(t, a, "POST", at(doc)+"/file", nil, 409, "conflict")
	s.Exec(`update documents set status = 'trashed' where id = $1`, doc)
	expect(t, a, "POST", at(doc)+"/file", nil, 409, "conflict")
}

func TestReadOnlyRecipient(t *testing.T) {
	t.Parallel()
	s, _ := start(t)
	anna, ben, cleo := s.User("Anna"), s.User("Ben"), s.User("Cleo")
	doc := s.Document(anna.Tenant, "Mietvertrag")
	ownerTag, bensTag, cleosTag := s.Tag(anna.Tenant, "Wohnung"), s.Tag(ben.Tenant, "Wichtig"), s.Tag(cleo.Tenant, "Cleo")
	s.Exec(`insert into document_tags (tenant_id, document_id, tag_id) values ($1, $2, $3)`, anna.Tenant, doc, ownerTag)
	s.Exec(`update documents set category_id = $2 where id = $1`, doc, category(s, anna.Tenant, "housing"))
	shareTag(s, ben.Tenant, bensTag, cleo.Tenant) // must not reach Anna's document
	a, b, c := s.As(anna), s.As(ben), s.As(cleo)
	expect(t, b, "PATCH", at(doc), body{"tagIds": []model.ID{}}, 404, "not_found")
	s.ShareDocument(anna.Tenant, doc, ben.Tenant, "read")

	forget(s)
	d := send(t, b, "PATCH", at(doc), body{"tagIds": []model.ID{ownerTag, bensTag}, "categoryId": category(s, ben.Tenant, "tax")})
	if !slices.Equal(names(d.Tags), []string{"Wichtig", "Wohnung"}) || *d.Category.Key != "tax" || d.Category.ID == nil || len(d.History) != 0 {
		t.Errorf("for Ben: %v %+v", names(d.Tags), d.Category)
	}
	if told(s, doc, anna.Tenant) || !told(s, doc, ben.Tenant) {
		t.Error("Ben's own tags are news for Ben only")
	}
	own := apptest.Get[model.DocumentDetail](a, at(doc))
	if !slices.Equal(names(own.Tags), []string{"Wohnung"}) || *own.Category.Key != "housing" || len(own.History) != 0 {
		t.Errorf("the owner's side changed: %v %+v %+v", names(own.Tags), own.Category, own.History)
	}
	expect(t, c, "GET", at(doc), nil, 404, "not_found")

	// Anything else is refused as a whole.
	for field, v := range map[string]any{"title": "x", "docDate": nil, "correspondentName": "x", "lang": "en", "aiPolicy": "none", "suggestedTagIds": []model.ID{}} {
		expect(t, b, "PATCH", at(doc), body{"tagIds": []model.ID{}, field: v}, 403, "forbidden")
	}
	expect(t, b, "PATCH", at(doc), body{"tagIds": []model.ID{cleosTag}}, 422, "unprocessable")
	expect(t, b, "PATCH", at(doc), body{"categoryId": category(s, anna.Tenant, "tax")}, 422, "unprocessable")
	for _, x := range []struct{ method, path string }{{"DELETE", ""}, {"POST", "/file"}, {"POST", "/unfile"}, {"POST", "/restore"}} {
		expect(t, b, x.method, at(doc)+x.path, nil, 403, "forbidden")
		expect(t, c, x.method, at(doc)+x.path, nil, 404, "not_found")
	}
	expect(t, b, "PUT", at(doc)+"/facts", body{"facts": []body{}}, 403, "forbidden")
	expect(t, b, "POST", at(doc)+"/move", body{"tenantId": ben.Tenant}, 403, "forbidden")
	expect(t, b, "POST", at(doc)+"/handover", body{"tenantId": cleo.Tenant}, 403, "forbidden")
	if d = apptest.Get[model.DocumentDetail](b, at(doc)); len(d.Tags) != 2 || d.Title != "Mietvertrag" {
		t.Errorf("a refused patch changed something: %+v", d.Document)
	}

	d = send(t, b, "PATCH", at(doc), body{"tagIds": []model.ID{}, "categoryId": nil})
	if !slices.Equal(names(d.Tags), []string{"Wohnung"}) || *d.Category.Key != "housing" || d.Category.ID != nil {
		t.Errorf("without own values Ben sees the owner's: %v %+v", names(d.Tags), d.Category)
	}
}

func TestEditGranteeAndBusinessOverlay(t *testing.T) {
	t.Parallel()
	s, r := start(t)
	anna, ben, cleo := s.User("Anna"), s.User("Ben"), s.User("Cleo")
	shop := s.Tenant("business", "Laden")
	s.Member(shop, ben.ID, "editor", "active")
	s.Member(shop, cleo.ID, "viewer", "active")
	doc := s.Document(anna.Tenant, "Rechnung")
	s.ShareDocument(anna.Tenant, doc, shop, "edit")
	s.Exec(`insert into facts (document_id, key, type, value, currency, source, confidence) values ($1, 'gross', 'money', '89.90', 'EUR', 'ai', 0.6), ($1, 'iban', 'iban', 'KAPUTT', null, 'ai', 0.3)`, doc)
	a, b, c := s.As(anna), s.As(ben), s.As(cleo)

	d := send(t, b, "PATCH", at(doc), body{"title": "Stromrechnung", "docDate": "2026-01-31", "correspondentName": "Neue Werke"})
	if !d.Access.CanEdit || d.Access.Owner || d.Title != "Stromrechnung" || d.Correspondent.ID != nil || d.Correspondent.Name != "Neue Werke" {
		t.Errorf("for Ben: %+v", d.Document)
	}
	if n := dbtest.Get[int](s.Env, `select count(*) from correspondents where tenant_id = $1 and name = 'Neue Werke'`, anna.Tenant); n != 1 {
		t.Error("the sender belongs into the owner's list")
	}
	expect(t, b, "PATCH", at(doc), body{"lang": "en"}, 403, "forbidden")
	expect(t, c, "PATCH", at(doc), body{"title": "x"}, 403, "forbidden") // only a viewer of the shop

	// The business was the target, so its tags are for the colleagues too.
	tag := s.Tag(shop, "Buchhaltung")
	send(t, b, "PATCH", at(doc), body{"tagIds": []model.ID{tag}})
	if d := apptest.Get[model.DocumentDetail](c, at(doc)); !slices.Equal(names(d.Tags), []string{"Buchhaltung"}) {
		t.Errorf("Cleo sees %v", names(d.Tags))
	}
	if d := apptest.Get[model.DocumentDetail](a, at(doc)); len(d.Tags) != 0 || d.History[0].Actor != "Ben" || len(d.History) != 1 {
		t.Errorf("Anna sees tags %v, history %+v", names(d.Tags), d.History)
	}

	facts := []body{{"key": "gross", "type": "money", "value": "89.90", "currency": "EUR"}, {"key": "iban", "type": "iban", "value": "KAPUTT"},
		{"key": "net", "type": "money", "value": "75"}, {"key": "Zählernummer", "type": "text", "value": " 4711 "}}
	d = send(t, b, "PUT", at(doc)+"/facts", body{"facts": facts})
	got := map[string]string{}
	for _, f := range d.Facts {
		got[f.Key] = fmt.Sprint(f.Value, f.Currency, " ", f.Source, " ", f.Confidence)
	}
	if len(got) != 4 || got["gross"] != "89.90EUR ai 0.6" || got["iban"] != "KAPUTT ai 0.3" || got["net"] != "75.00EUR user 1" || got["Zählernummer"] != "4711 user 1" {
		t.Errorf("facts = %v", got)
	}
	d = send(t, a, "PUT", at(doc)+"/facts", body{"facts": facts[:1]})
	if len(d.Facts) != 1 || d.History[0].Action != "facts_changed" || len(r.derived) != 2 {
		t.Errorf("facts = %+v, history %+v, derived %d", d.Facts, d.History[0], len(r.derived))
	}
	send(t, a, "PUT", at(doc)+"/facts", body{"facts": facts[:1]})
	if len(r.derived) != 2 {
		t.Error("nothing changed, but deadlines were derived again")
	}
	for _, f := range []body{{"key": "gross", "type": "text", "value": "1"}, {"key": "", "type": "text", "value": "1"}, {"key": "x", "type": "date", "value": "31.01.2026"},
		{"key": "net", "type": "money", "value": "1.234,50"}, {"key": "net", "type": "money", "value": "1", "currency": "Euro"}, {"key": "iban", "type": "iban", "value": "DE"},
		{"key": "x", "type": "object", "value": "1"}, {"key": "x", "type": "text", "value": ""}} {
		expect(t, a, "PUT", at(doc)+"/facts", body{"facts": []body{{"key": "ok", "type": "text", "value": "1"}, f}}, 422, "unprocessable")
	}
	expect(t, a, "PUT", at(doc)+"/facts", body{"facts": []body{facts[0], facts[0]}}, 422, "unprocessable")
	if d = apptest.Get[model.DocumentDetail](a, at(doc)); len(d.Facts) != 1 {
		t.Errorf("a refused list changed the facts: %+v", d.Facts)
	}
}

func TestTrashRestoreDelete(t *testing.T) {
	t.Parallel()
	s, _ := start(t)
	anna, ben, cleo := s.User("Anna"), s.User("Ben"), s.User("Cleo")
	shop := s.Tenant("business", "Laden")
	s.Member(shop, ben.ID, "editor", "active") // may delete without being admin
	s.Member(shop, cleo.ID, "viewer", "active")
	a, b, c := s.As(anna), s.As(ben), s.As(cleo)
	doc, twin := s.Document(shop, "Beleg"), s.Document(shop, "Zweiter Beleg")
	only, both := attach(s, shop, doc, "original", "application/pdf", "beleg.pdf", "nur hier"), attach(s, shop, doc, "thumbnail", "image/png", "", "Bild")
	attach(s, shop, twin, "thumbnail", "image/png", "", "Bild")
	s.ShareDocument(shop, doc, anna.Tenant, "read")

	expect(t, b, "DELETE", at(doc)+"?permanent=1", nil, 409, "conflict")
	expect(t, b, "POST", at(doc)+"/restore", nil, 409, "conflict")
	expect(t, c, "DELETE", at(doc), nil, 403, "forbidden")
	forget(s)
	expect(t, b, "DELETE", at(doc), nil, 204, "")
	expect(t, b, "DELETE", at(doc), nil, 204, "")
	expect(t, a, "GET", at(doc), nil, 404, "not_found")
	if !told(s, doc, anna.Tenant) {
		t.Error("Anna was not told")
	}
	if n := apptest.Get[model.Page[model.Document]](b, "/documents").Total; n != 1 {
		t.Errorf("the list has %d documents, want one without the trash", n)
	}
	if d := send(t, b, "POST", at(doc)+"/restore", nil); d.Status != "filed" || !slices.Equal(actions(d), []string{"restored", "trashed"}) {
		t.Errorf("restored: %s %v", d.Status, actions(d))
	}
	apptest.Get[model.DocumentDetail](a, at(doc)) // shared as before

	// Processing that ended meanwhile does not leave it stuck.
	s.Exec(`update documents set status = 'processing' where id = $1`, twin)
	expect(t, b, "DELETE", at(twin), nil, 204, "")
	if d := send(t, b, "POST", at(twin)+"/restore", nil); d.Status != "inbox" {
		t.Errorf("status = %s, want inbox", d.Status)
	}

	expect(t, b, "DELETE", at(doc), nil, 204, "")
	expect(t, c, "DELETE", at(doc)+"?permanent=1", nil, 403, "forbidden")
	expect(t, a, "DELETE", at(doc)+"?permanent=1", nil, 404, "not_found")
	forget(s)
	expect(t, b, "DELETE", at(doc)+"?permanent=1", nil, 204, "")
	expect(t, b, "GET", at(doc), nil, 404, "not_found")
	if !told(s, doc, shop) {
		t.Error("colleagues were not told")
	}
	left := dbtest.Get[[]string](s.Env, `select coalesce(array_agg(sha256), '{}') from blobs where tenant_id = $1`, shop)
	if slices.Contains(left, only) || !slices.Contains(left, both) {
		t.Errorf("files left = %v, want only the one that another document uses", left)
	}
	if n := dbtest.Get[int](s.Env, `select count(*) from blob_chunks where sha256 = $1`, only); n != 0 {
		t.Error("the content is still there")
	}
}

func TestMove(t *testing.T) {
	t.Parallel()
	s, _ := start(t)
	anna, ben, cleo := s.User("Anna"), s.User("Ben"), s.User("Cleo")
	child, shop, group := s.Tenant("person", "Kind"), s.Tenant("business", "Laden"), s.Tenant("virtual", "Eltern")
	s.Member(child, anna.ID, "admin", "active")
	s.Member(child, ben.ID, "admin", "active")
	s.Member(shop, anna.ID, "viewer", "active")
	s.Member(group, anna.ID, "admin", "active")
	a, b, c := s.As(anna), s.As(ben), s.As(cleo)
	doc := s.Document(anna.Tenant, "Zeugnis")
	attach(s, anna.Tenant, doc, "original", "application/pdf", "zeugnis.pdf", "Zeugnis")
	s.Exec(`insert into document_tags (tenant_id, document_id, tag_id) values ($1, $2, $3)`, anna.Tenant, doc, s.Tag(anna.Tenant, "Schule"))
	s.ShareDocument(anna.Tenant, doc, cleo.Tenant, "read")

	expect(t, a, "POST", at(doc)+"/move", body{}, 422, "unprocessable")
	expect(t, a, "POST", at(doc)+"/move", body{"tenantId": group}, 422, "unprocessable")
	for _, to := range []model.ID{ben.Tenant, shop, model.NewID()} {
		expect(t, a, "POST", at(doc)+"/move", body{"tenantId": to}, 403, "forbidden")
	}
	expect(t, b, "POST", at(doc)+"/move", body{"tenantId": ben.Tenant}, 404, "not_found")

	forget(s)
	d := send(t, a, "POST", at(doc)+"/move", body{"tenantId": child})
	if d.TenantID != child || d.TenantName != "Kind" || len(d.Shares) != 0 || len(d.Access.SharedVia) != 0 || d.Tags[0].TenantID != child {
		t.Errorf("moved: %+v", d.Document)
	}
	if !slices.Equal(actions(d), []string{"moved"}) || d.History[0].Detail["to"] != "Kind" || d.History[0].Detail["from"] != "Anna" {
		t.Errorf("history = %+v", d.History)
	}
	if !told(s, doc, cleo.Tenant) || !told(s, doc, child) || !told(s, doc, anna.Tenant) {
		t.Error("not everybody was told")
	}
	expect(t, c, "GET", at(doc), nil, 404, "not_found")
	apptest.Get[model.DocumentDetail](b, at(doc))
	if d = send(t, a, "POST", at(doc)+"/move", body{"tenantId": child}); len(d.History) != 1 {
		t.Error("a move to the same place is none")
	}

	// The same file is already there: nothing changes.
	twin := s.Document(anna.Tenant, "Zeugnis noch einmal")
	s.Exec(`update documents set original_sha256 = repeat('a', 64) where id = any ($1::uuid[])`, []model.ID{twin})
	s.Exec(`update documents set original_sha256 = repeat('a', 64) where id = $1`, doc)
	expect(t, a, "POST", at(twin)+"/move", body{"tenantId": child}, 409, "conflict")
	if d = apptest.Get[model.DocumentDetail](a, at(twin)); d.TenantID != anna.Tenant || len(d.History) != 0 {
		t.Errorf("after the conflict: %+v", d)
	}
	expect(t, a, "DELETE", at(twin), nil, 204, "")
	expect(t, a, "POST", at(twin)+"/move", body{"tenantId": child}, 409, "conflict")
}

func TestHandover(t *testing.T) {
	t.Parallel()
	s, r := start(t)
	anna, ben, cleo := s.User("Anna"), s.User("Ben"), s.User("Cleo")
	shop := s.Tenant("business", "Laden")
	s.Member(shop, anna.ID, "editor", "active")
	a, b, c := s.As(anna), s.As(ben), s.As(cleo)
	doc := s.Document(anna.Tenant, "Brief an Ben")
	s.ShareDocument(anna.Tenant, doc, cleo.Tenant, "read")
	s.Exec(`insert into document_suggestions (document_id, kind, target_tenant, reason) values ($1, 'owner', $2, 'named_person')`, doc, ben.Tenant)
	list := func(x *apptest.Client) []model.Handover {
		return apptest.Get[model.Page[model.Handover]](x, "/handovers").Items
	}
	offer := func() (h model.Handover) {
		t.Helper()
		if st, code := a.JSON("POST", at(doc)+"/handover", body{"tenantId": ben.Tenant}, &h); st != 201 {
			t.Fatalf("offer: %d %s", st, code)
		}
		return h
	}

	for _, to := range []model.ID{anna.Tenant, shop, model.NewID()} { // there one can move it
		expect(t, a, "POST", at(doc)+"/handover", body{"tenantId": to}, 422, "unprocessable")
	}
	expect(t, b, "POST", at(doc)+"/handover", body{"tenantId": ben.Tenant}, 404, "not_found")
	h := offer()
	if h.Title != "Brief an Ben" || h.FromName != "Anna" || h.ToName != "Ben" || len(r.notes) != 1 || r.notes[0].Kind != model.NotifyHandover {
		t.Errorf("handover = %+v, notes = %+v", h, r.notes)
	}
	expect(t, a, "POST", at(doc)+"/handover", body{"tenantId": ben.Tenant}, 409, "conflict")
	if len(list(a)) != 1 || len(list(b)) != 1 || len(list(c)) != 0 {
		t.Error("both sides see an offer, nobody else does")
	}
	expect(t, b, "GET", at(doc), nil, 404, "not_found") // not before accepting
	if d := apptest.Get[model.DocumentDetail](a, at(doc)); len(d.Suggestions) != 0 || d.History[0].Action != "handover_offered" || d.History[0].Detail["to"] != "Ben" {
		t.Errorf("after the offer: %+v %+v", d.Suggestions, d.History)
	}
	path := "/handovers/" + string(h.ID)
	expect(t, a, "POST", path+"/accept", nil, 403, "forbidden")
	expect(t, a, "POST", path+"/decline", nil, 403, "forbidden")
	expect(t, b, "DELETE", path, nil, 403, "forbidden")
	for _, x := range []struct{ m, p string }{{"POST", path + "/accept"}, {"POST", path + "/decline"}, {"DELETE", path}} {
		expect(t, c, x.m, x.p, nil, 404, "not_found")
	}

	expect(t, a, "DELETE", path, nil, 204, "")
	expect(t, b, "POST", path+"/accept", nil, 404, "not_found")
	if d := apptest.Get[model.DocumentDetail](a, at(doc)); len(d.Suggestions) != 1 {
		t.Error("taking the offer back brings the suggestion back")
	}
	h = offer()
	forget(s)
	expect(t, b, "POST", "/handovers/"+string(h.ID)+"/decline", nil, 204, "")
	if n := dbtest.Get[int](s.Env, `select count(*) from events where $1::uuid = any (audience)`, anna.Tenant); n == 0 {
		t.Error("Anna does not get to know the answer")
	}
	if d := apptest.Get[model.DocumentDetail](a, at(doc)); d.History[0].Action != "handover_declined" || d.TenantID != anna.Tenant {
		t.Errorf("after declining: %+v", d.History[0])
	}

	// The trash ends an offer.
	h = offer()
	expect(t, a, "DELETE", at(doc), nil, 204, "")
	expect(t, b, "POST", "/handovers/"+string(h.ID)+"/accept", nil, 404, "not_found")
	expect(t, a, "POST", at(doc)+"/handover", body{"tenantId": ben.Tenant}, 409, "conflict")
	send(t, a, "POST", at(doc)+"/restore", nil)

	h = offer()
	s.Exec(`update documents set original_sha256 = repeat('b', 64) where id = $1`, doc)
	twin := s.Document(ben.Tenant, "Schon da")
	s.Exec(`update documents set original_sha256 = repeat('b', 64) where id = $1`, twin)
	expect(t, b, "POST", "/handovers/"+string(h.ID)+"/accept", nil, 409, "conflict")
	s.Exec(`delete from documents where id = $1`, twin)
	forget(s)
	expect(t, b, "POST", "/handovers/"+string(h.ID)+"/accept", nil, 204, "")
	d := apptest.Get[model.DocumentDetail](b, at(doc))
	if d.TenantID != ben.Tenant || len(d.Access.SharedVia) != 0 || !slices.Equal(actions(d), []string{"handover_accepted"}) {
		t.Errorf("Ben's document: %+v %v", d.Document, actions(d))
	}
	for _, x := range []*apptest.Client{a, c} {
		expect(t, x, "GET", at(doc), nil, 404, "not_found")
	}
	for name, tenant := range map[string]model.ID{"Anna": anna.Tenant, "Ben": ben.Tenant, "Cleo": cleo.Tenant} {
		if !told(s, doc, tenant) {
			t.Errorf("%s was not told", name)
		}
	}
}

func TestLinks(t *testing.T) {
	t.Parallel()
	s, _ := start(t)
	anna, ben := s.User("Anna"), s.User("Ben")
	doc, other, foreign := s.Document(anna.Tenant, "Rechnung"), s.Document(anna.Tenant, "Mahnung"), s.Document(ben.Tenant, "Geheim")
	s.ShareDocument(anna.Tenant, doc, ben.Tenant, "edit")
	a, b := s.As(anna), s.As(ben)
	for _, l := range []body{
		{"kind": "url"}, {"kind": "url", "url": "javascript:alert(1)"}, {"kind": "url", "url": "file:///etc/passwd"}, {"kind": "x", "url": "https://example.org"},
		{"kind": "document", "targetId": doc}, {"kind": "document", "targetId": foreign}, {"kind": "document", "targetId": model.NewID()}, {"kind": "document", "targetId": "7"}, {"kind": "firefly"},
	} {
		expect(t, a, "POST", at(doc)+"/links", l, 422, "unprocessable")
	}
	var web, again, letter model.Link
	if st, _ := a.JSON("POST", at(doc)+"/links", body{"kind": "url", "url": "https://example.org/a"}, &web); st != 201 || web.Title != "https://example.org/a" {
		t.Errorf("%d %+v", st, web)
	}
	if a.JSON("POST", at(doc)+"/links", body{"kind": "url", "url": "https://example.org/a", "title": "x"}, &again); again.ID != web.ID {
		t.Error("the same address twice is one link")
	}
	if st, _ := a.JSON("POST", at(doc)+"/links", body{"kind": "document", "targetId": other}, &letter); st != 201 || letter.Title != "Mahnung" {
		t.Errorf("%d %+v", st, letter)
	}
	if l := apptest.Get[model.DocumentDetail](b, at(doc)).Links; len(l) != 1 || l[0].ID != web.ID {
		t.Errorf("Ben sees %+v", l)
	}
	expect(t, b, "POST", at(doc)+"/links", body{"kind": "url", "url": "https://example.org/b"}, 403, "forbidden")
	expect(t, b, "DELETE", at(doc)+"/links/"+string(web.ID), nil, 403, "forbidden")
	expect(t, b, "DELETE", at(doc)+"/links/"+string(letter.ID), nil, 404, "not_found")
	expect(t, a, "DELETE", at(other)+"/links/"+string(web.ID), nil, 404, "not_found")
	expect(t, a, "DELETE", at(other)+"/links/"+string(letter.ID), nil, 204, "") // from the other end
	expect(t, a, "DELETE", at(doc)+"/links/"+string(web.ID), nil, 204, "")
	if l := apptest.Get[model.DocumentDetail](a, at(doc)).Links; len(l) != 0 {
		t.Errorf("links left: %+v", l)
	}
}

func TestBulk(t *testing.T) {
	t.Parallel()
	s, r := start(t)
	anna, ben, cleo := s.User("Anna"), s.User("Ben"), s.User("Cleo")
	child := s.Tenant("person", "Kind")
	s.Member(child, anna.ID, "admin", "active")
	one, two, shared, foreign := inbox(s, anna.Tenant, "Eins"), inbox(s, anna.Tenant, "Zwei"), s.Document(ben.Tenant, "Von Ben"), s.Document(cleo.Tenant, "Fremd")
	s.ShareDocument(ben.Tenant, shared, anna.Tenant, "read")
	a := s.As(anna)
	all := []model.ID{one, two, shared, foreign, one}
	run := func(in body) (res model.BulkResult) {
		t.Helper()
		if st, code := a.JSON("POST", "/documents/bulk", in, &res); st != 200 {
			t.Fatalf("%v: %d %s", in, st, code)
		}
		return res
	}
	check := func(what string, res model.BulkResult, ok []model.ID, failed ...string) {
		t.Helper()
		var codes []string
		for _, f := range res.Failed {
			codes = append(codes, f.Code)
		}
		if !slices.Equal(res.OK, ok) || !slices.Equal(codes, failed) {
			t.Errorf("%s: ok %v, failed %v", what, res.OK, res.Failed)
		}
	}
	mine := []model.ID{one, two}

	check("file", run(body{"ids": all, "action": "file"}), mine, "forbidden", "not_found")
	tag, clean := s.Tag(anna.Tenant, "Steuer"), []model.ID{one, two, shared}
	check("addTags", run(body{"ids": all, "action": "addTags", "tagIds": []model.ID{tag}}), clean, "not_found")
	if d := apptest.Get[model.DocumentDetail](a, at(shared)); !slices.Equal(names(d.Tags), []string{"Steuer"}) {
		t.Errorf("own tag on a shared document: %v", names(d.Tags))
	}
	if d := apptest.Get[model.DocumentDetail](s.As(ben), at(shared)); len(d.Tags) != 0 {
		t.Errorf("Ben sees Anna's tags: %v", names(d.Tags))
	}
	check("removeTags", run(body{"ids": all, "action": "removeTags", "tagIds": []model.ID{tag}}), clean, "not_found")
	check("a foreign tag", run(body{"ids": mine, "action": "addTags", "tagIds": []model.ID{s.Tag(ben.Tenant, "Ben")}}), nil, "unprocessable", "unprocessable")

	s.ShareDocument(anna.Tenant, one, ben.Tenant, "read")
	res := run(body{"ids": all, "action": "share", "tenantId": ben.Tenant, "permission": "edit"})
	check("share", res, mine, "forbidden", "not_found")
	if len(res.ShareIDs) != 1 { // undo must not end the older share
		t.Errorf("shareIds = %v", res.ShareIDs)
	}
	if n := dbtest.Get[int](s.Env, `select count(*) from document_grants where permission = 'edit' and target_tenant = $1`, ben.Tenant); n != 2 {
		t.Errorf("%d documents can be edited by Ben", n)
	}
	check("reprocess", run(body{"ids": all, "action": "reprocess"}), mine, "forbidden", "not_found")
	if len(r.reprocessed) != 2 || apptest.Get[model.DocumentDetail](a, at(one)).History[0].Action != "reprocessed" {
		t.Errorf("reprocessed %v", r.reprocessed)
	}
	// Pressed twice: every page would cost again.
	if res := run(body{"ids": mine, "action": "reprocess"}); len(r.reprocessed) != 2 || len(res.OK) != 0 || res.Failed[0].Code != "just_read" {
		t.Errorf("again: %+v", res)
	}
	s.Exec(`update audit_log set at = at - interval '61 minutes' where action = 'reprocessed'`)
	s.Exec(`insert into jobs (kind, tenant_id, document_id) select 'process', tenant_id, id from documents where id = $1`, one)
	if res := run(body{"ids": []model.ID{one}, "action": "reprocess"}); len(r.reprocessed) != 2 || len(res.Failed) != 1 {
		t.Errorf("while it is read: %+v", res)
	}
	s.Exec(`delete from jobs where kind = 'process'`)
	if res := run(body{"ids": mine, "action": "reprocess"}); len(r.reprocessed) != 4 || len(res.OK) != 2 {
		t.Errorf("an hour later: %+v", res)
	}
	twin := s.Document(child, "Schon da")
	s.Exec(`update documents set original_sha256 = repeat('c', 64) where id = any ($1::uuid[])`, []model.ID{one, twin})
	check("move", run(body{"ids": all, "action": "move", "tenantId": child}), []model.ID{two}, "conflict", "forbidden", "not_found")
	check("deletePermanently", run(body{"ids": mine, "action": "deletePermanently"}), nil, "conflict", "conflict")
	check("trash", run(body{"ids": all, "action": "trash"}), mine, "forbidden", "not_found")
	check("restore", run(body{"ids": []model.ID{one}, "action": "restore"}), []model.ID{one})
	check("deletePermanently", run(body{"ids": mine, "action": "deletePermanently"}), []model.ID{two}, "conflict")

	for _, in := range []body{{"ids": []string{}, "action": "file"}, {"ids": mine, "action": "burn"}, {"ids": mine, "action": "move"}, {"ids": mine, "action": "share"}, {"ids": mine, "action": "addTags"}} {
		expect(t, a, "POST", "/documents/bulk", in, 422, "unprocessable")
	}
}
