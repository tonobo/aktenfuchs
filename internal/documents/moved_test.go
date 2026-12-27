package documents_test

import (
	"slices"
	"testing"

	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
)

// withMail is a document that came with a mail, and has been read.
func withMail(s *apptest.Server, tenant model.ID, title string) model.ID {
	doc := inbox(s, tenant, title)
	source := `{"filename": "scan.pdf", "from": "arzt@example.org", "subject": "Befund", "messageId": "1@example.org"}`
	s.Exec(`update documents set source_kind = 'mail', source = $2 where id = $1`, doc, source)
	s.Exec(`insert into document_origins (document_id, source_kind, source) values ($1, 'mail', $2)`, doc, source)
	s.Exec(`insert into links (document_id, kind, target_id, title) values ($1, 'mail', '<1@example.org>', 'Befund')`, doc)
	s.Exec(`insert into pages (document_id, n, text, source) values ($1, 1, 'Rechnung', 'pdf_text'), ($1, 2, 'vertraulich', 'mail')`, doc)
	s.Exec(`insert into chunks (tenant_id, document_id, idx, text, owner_only, embedding, embed_model)
		select $1, document_id, n, text, owner_only, array_fill(0.1::real, array[1024])::vector, 'm' from pages where document_id = $2`, tenant, doc)
	return doc
}

// mailLeft says which traces of the mail a document still has.
func mailLeft(s *apptest.Server, doc model.ID) []string {
	return dbtest.Get[[]string](s.Env, `select array_remove(array[
		(select 'page' from pages where document_id = $1 and owner_only), (select 'chunk' from chunks where document_id = $1 and owner_only),
		(select 'link' from links where document_id = $1 and kind = 'mail'),
		(select 'source' from documents where id = $1 and source ?| array['from', 'subject', 'messageId']),
		(select 'origin' from document_origins where document_id = $1 and source ?| array['from', 'subject', 'messageId'])], null)`, doc)
}

var wholeMail = []string{"page", "chunk", "link", "source", "origin"}

func TestMailStaysWithTheOldOwner(t *testing.T) {
	t.Parallel()
	s, _ := start(t)
	anna, ben := s.User("Anna"), s.User("Ben")
	own, child := s.Tenant("business", "Annas Laden"), s.Tenant("person", "Kind")
	s.Member(own, anna.ID, "admin", "active")
	s.Member(child, anna.ID, "admin", "active")
	s.Member(child, ben.ID, "viewer", "active")
	a, b := s.As(anna), s.As(ben)
	give := func(doc, to model.ID, in body) {
		t.Helper()
		in["tenantId"] = to
		var h model.Handover
		if st, code := a.JSON("POST", at(doc)+"/handover", in, &h); st != 201 {
			t.Fatalf("offer: %d %s", st, code)
		}
		expect(t, b, "POST", "/handovers/"+string(h.ID)+"/accept", nil, 204, "")
	}
	move := func(doc, to model.ID, in body) {
		t.Helper()
		in["tenantId"] = to
		send(t, a, "POST", at(doc)+"/move", in)
	}
	bulk := func(doc, to model.ID, in body) {
		t.Helper()
		in["tenantId"], in["ids"], in["action"] = to, []model.ID{doc}, "move"
		expect(t, a, "POST", "/documents/bulk", in, 200, "")
	}
	for _, tc := range []struct {
		name string
		do   func(doc, to model.ID, in body)
		to   model.ID
		in   body
		want []string
	}{
		{"moved to where only she reads", move, own, body{}, wholeMail},
		{"moved to where Ben reads, too", move, child, body{}, nil},
		{"moved with the mail", move, child, body{"withMail": true}, wholeMail},
		{"many moved", bulk, child, body{}, nil},
		{"many moved with the mail", bulk, child, body{"withMail": true}, wholeMail},
		{"given away", give, ben.Tenant, body{}, nil},
		{"given away with the mail", give, ben.Tenant, body{"withMail": true}, wholeMail},
	} {
		doc := withMail(s, anna.Tenant, tc.name)
		tc.do(doc, tc.to, tc.in)
		if got := mailLeft(s, doc); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v of the mail is there, want %v", tc.name, got, tc.want)
		}
		if owner := dbtest.Get[model.ID](s.Env, `select tenant_id from documents where id = $1`, doc); owner != tc.to {
			t.Errorf("%s: it is not there", tc.name)
		}
		if n := dbtest.Get[int](s.Env, `select count(*) from pages where document_id = $1 and text = 'Rechnung'`, doc); n != 1 {
			t.Errorf("%s: the text of the document is gone", tc.name)
		}
		if name := dbtest.Get[string](s.Env, `select source ->> 'filename' from documents where id = $1`, doc); name != "scan.pdf" {
			t.Errorf("%s: the file has lost its name", tc.name)
		}
	}

	// Undo brings everything back, the vectors by the sweep.
	doc := withMail(s, anna.Tenant, "Hin und zurück")
	move(doc, child, body{})
	if n := dbtest.Get[int](s.Env, `select count(*) from left_mails where document_id = $1`, doc); n != 1 {
		t.Errorf("%d mails kept for the way back", n)
	}
	s.Exec(`insert into pages (document_id, n, text, source) values ($1, 2, 'Seite 2', 'pdf_text')`, doc) // read again in the meantime
	move(doc, anna.Tenant, body{})
	if got := mailLeft(s, doc); !slices.Equal(got, wholeMail) {
		t.Errorf("after undo only %v of the mail is there", got)
	}
	if got := dbtest.Get[string](s.Env, `select text from pages where document_id = $1 and n = 3`, doc); got != "vertraulich" {
		t.Errorf("page 3 = %q", got)
	}
	if n := dbtest.Get[int](s.Env, `select count(*) from left_mails where document_id = $1`, doc); n != 0 {
		t.Error("the mail is kept twice")
	}

	// A mail itself is the document.
	mail := withMail(s, anna.Tenant, "Eine Mail")
	s.Exec(`update documents set mime = 'message/rfc822' where id = $1`, mail)
	move(mail, child, body{})
	if n := dbtest.Get[int](s.Env, `select count(*) from pages where document_id = $1`, mail); n != 2 {
		t.Errorf("the mail has lost %d of its pages", 2-n)
	}
}

func TestMoveIntoAnArchiveWithoutAI(t *testing.T) {
	t.Parallel()
	s, _ := start(t)
	anna, ben := s.User("Anna"), s.User("Ben")
	child := s.Tenant("person", "Kind")
	s.Member(child, anna.ID, "admin", "active")
	s.Exec(`update tenants set ai_policy_default = 'none' where id = any ($1::uuid[])`, []model.ID{child, ben.Tenant})
	a, b := s.As(anna), s.As(ben)
	one, many, given := withMail(s, anna.Tenant, "a"), withMail(s, anna.Tenant, "b"), withMail(s, anna.Tenant, "c")
	s.Exec(`insert into jobs (kind, tenant_id, document_id) select 'embed', $1, id from documents where tenant_id = $1`, anna.Tenant)
	if d := send(t, a, "POST", at(one)+"/move", body{"tenantId": child}); d.AIPolicy != model.AINone || !slices.Contains(actions(d), "policy_changed") {
		t.Errorf("moved: policy %s, history %v", d.AIPolicy, actions(d))
	}
	expect(t, a, "POST", "/documents/bulk", body{"ids": []model.ID{many}, "action": "move", "tenantId": child}, 200, "")
	var h model.Handover
	if st, code := a.JSON("POST", at(given)+"/handover", body{"tenantId": ben.Tenant}, &h); st != 201 {
		t.Fatalf("offer: %d %s", st, code)
	}
	expect(t, b, "POST", "/handovers/"+string(h.ID)+"/accept", nil, 204, "")
	for name, doc := range map[string]model.ID{"moved": one, "many moved": many, "given away": given} {
		if p := dbtest.Get[string](s.Env, `select ai_policy from documents where id = $1`, doc); p != "none" {
			t.Errorf("%s: policy %s", name, p)
		}
		if n := dbtest.Get[int](s.Env, `select count(*) from chunks where document_id = $1 and embedding is not null`, doc); n != 0 {
			t.Errorf("%s: %d vectors are left", name, n)
		}
	}
}

// The tags of the old owner come along by name. A namesake that is shared, or a
// shared channel, must not open the document to anybody.
func TestNewOwnersSharesGetNothing(t *testing.T) {
	t.Parallel()
	s, _ := start(t)
	anna, ben, cleo, dora := s.User("Anna"), s.User("Ben"), s.User("Cleo"), s.User("Dora")
	a, b := s.As(anna), s.As(ben)
	doc := s.Document(anna.Tenant, "Befund")
	for _, name := range []string{"Arzt", "Haus"} {
		s.Exec(`insert into document_tags (tenant_id, document_id, tag_id) values ($1, $2, $3)`, anna.Tenant, doc, s.Tag(anna.Tenant, name))
	}
	arzt := s.Tag(ben.Tenant, "arzt")
	shareTag(s, ben.Tenant, arzt, cleo.Tenant)
	s.Exec(`insert into shares (owner_tenant, channel_id, target_tenant) select tenant_id, id, $2 from channels where tenant_id = $1 and kind = 'upload'`, ben.Tenant, dora.Tenant)
	uploads := dbtest.Get[int](s.Env, `select count(*) from channels where tenant_id = $1 and kind = 'upload'`, ben.Tenant)

	var h model.Handover
	if st, code := a.JSON("POST", at(doc)+"/handover", body{"tenantId": ben.Tenant}, &h); st != 201 {
		t.Fatalf("offer: %d %s", st, code)
	}
	expect(t, b, "POST", "/handovers/"+string(h.ID)+"/accept", nil, 204, "")
	d := apptest.Get[model.DocumentDetail](b, at(doc))
	if d.Status != model.StatusInbox {
		t.Errorf("status %s: the new owner has seen only the title, so it belongs into the inbox", d.Status)
	}
	if !slices.Equal(names(d.Tags), []string{"Haus"}) || !slices.Equal(names(d.SuggestedTags), []string{"arzt"}) || len(d.Suggestions) != 1+uploads || d.Suggestions[0].Reason != model.ReasonNewOwner {
		t.Errorf("tags %v, suggested %v, suggestions %+v", names(d.Tags), names(d.SuggestedTags), d.Suggestions)
	}
	send(t, b, "POST", at(doc)+"/file", nil)
	for _, p := range []struct {
		name string
		c    *apptest.Client
	}{{"Anna", a}, {"Cleo", s.As(cleo)}, {"Dora", s.As(dora)}} {
		if st, _ := p.c.JSON("GET", at(doc), nil, nil); st != 404 {
			t.Errorf("%s: %d", p.name, st)
		}
	}
	d = send(t, b, "PATCH", at(doc), body{"tagIds": []model.ID{arzt}})
	apptest.Get[model.DocumentDetail](s.As(cleo), at(doc)) // Ben has said so
	if slices.ContainsFunc(d.Suggestions, func(g model.Suggestion) bool { return g.TenantID == cleo.Tenant }) {
		t.Error("the suggestion to share with Cleo is still open")
	}
}

// Recipients get what the owner has now: not the version before, and not the
// original once pages were taken out of it.
func TestSharedFilesAreTheNewest(t *testing.T) {
	t.Parallel()
	s, _ := start(t)
	anna, ben := s.User("Anna"), s.User("Ben")
	a, b := s.As(anna), s.As(ben)
	doc := s.Document(anna.Tenant, "Vertrag")
	attach(s, anna.Tenant, doc, "original", "application/pdf", "vertrag.pdf", "mit Seite 3")
	attach(s, anna.Tenant, doc, "archive", "application/pdf", "", "gelesen, mit Seite 3")
	attach(s, anna.Tenant, doc, "archive", "application/pdf", "", "ohne Seite 3")
	s.ShareDocument(anna.Tenant, doc, ben.Tenant, "edit")
	path := at(doc) + "/content/"
	if _, got := fetch(t, b, path+"original", nil); string(got) != "mit Seite 3" { // read, but not changed
		t.Errorf("original = %q", got)
	}
	s.Exec(`insert into audit_log (tenant_id, document_id, action) values ($1, $2, 'pages_changed')`, anna.Tenant, doc)
	expect(t, b, "GET", path+"original", nil, 404, "not_found")
	expect(t, b, "GET", path+"archive?v=1", nil, 404, "not_found")
	if _, got := fetch(t, b, path+"file", nil); string(got) != "ohne Seite 3" {
		t.Errorf("file = %q", got)
	}
	if d := apptest.Get[model.DocumentDetail](b, at(doc)); len(d.Files) != 1 || d.Files[0].Role != model.FileArchive || d.Files[0].Version != 2 {
		t.Errorf("files = %+v", d.Files)
	}
	if n := dbtest.Get[int](s.Env, `select count(*) from document_files where document_id = $1`, doc); n != 3 || len(apptest.Get[model.DocumentDetail](a, at(doc)).Files) < 2 {
		t.Error("the owner has all files")
	}
	if _, got := fetch(t, a, path+"original", nil); string(got) != "mit Seite 3" {
		t.Errorf("original of the owner = %q", got)
	}
}
