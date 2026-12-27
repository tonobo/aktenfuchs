package ingest_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/config"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
)

// joining is three people, of whom Anna has two documents to join.
type joining struct {
	*env
	anna, ben, cleo dbtest.Person
	a, b            model.ID
}

func startJoining(t *testing.T) *joining {
	gotenberg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		_, _ = w.Write(textPDF("gerendert"))
	}))
	t.Cleanup(gotenberg.Close)
	e := start(t, configure(func(c *config.Config) { c.GotenbergURL = gotenberg.URL }))
	r := &joining{env: e, anna: e.User("Anna"), ben: e.User("Ben"), cleo: e.User("Cleo")}
	r.a = e.add(r.anna, "eins.pdf", textPDF("Erste Seite: Ein Brief ueber den Garten", "Geheime Beilage")).ID
	r.b = e.add(r.anna, "zwei.pdf", textPDF("Zweite Seite: mit der Bitte um Rueckruf")).ID
	return r
}

func (r *joining) join(list ...model.ID) model.ID {
	r.t.Helper()
	var out ids
	if s, c := r.As(r.anna).JSON("POST", "/documents/merge", ids{list}, &out); s != 200 {
		r.t.Fatal(s, c)
	}
	r.WaitForJobs()
	return out.IDs[0]
}

func (r *joining) do(p dbtest.Person, m, path string, body any) {
	r.t.Helper()
	if s, c := r.As(p).JSON(m, path, body, nil); s >= 300 {
		r.t.Fatal(m, path, s, c)
	}
}

// list has the documents that somebody finds, the two by name.
func (r *joining) list(p dbtest.Person, q string) string {
	r.t.Helper()
	var out []string
	r.t.Helper()
	var l model.Page[model.Document]
	if s, c := r.As(p).JSON("GET", "/documents"+q, nil, &l); s != 200 {
		r.t.Fatal(s, c)
	}
	for _, d := range l.Items {
		n := "whole"
		switch d.ID {
		case r.a:
			n = "part-a"
		case r.b:
			n = "part-b"
		}
		out = append(out, n+":"+string(d.Status))
	}
	slices.Sort(out)
	return strings.Join(out, " ")
}

func (r *joining) sees(p dbtest.Person, id model.ID) int {
	return first(r.As(p).JSON("GET", "/documents/"+string(id), nil, nil))
}

func (r *joining) is(what, got, want string) {
	r.t.Helper()
	if got != want {
		r.t.Errorf("%s: %q, not %q", what, got, want)
	}
}

func (r *joining) shareBoth(with dbtest.Person) (shares []model.ID) {
	for _, id := range []model.ID{r.a, r.b} {
		shares = append(shares, r.ShareDocument(r.anna.Tenant, id, with.Tenant, "read"))
	}
	return shares
}

// Whoever takes a stack away from somebody takes its pages away, too.
func TestTheEndOfAShareOfAStack(t *testing.T) {
	r := startJoining(t)
	r.shareBoth(r.ben)
	whole := r.join(r.a, r.b)
	r.is("ben has", r.list(r.ben, ""), "whole:inbox")
	r.do(r.anna, "DELETE", "/documents/"+string(whole), nil)
	r.is("in the trash, ben has", r.list(r.ben, ""), "")
	if got := r.sees(r.ben, r.a); got != http.StatusNotFound {
		t.Errorf("ben opens a page of what is in the trash: %d", got)
	}
	r.do(r.anna, "POST", "/documents/"+string(whole)+"/restore", nil)
	r.is("back again, ben has", r.list(r.ben, ""), "whole:inbox")
	r.do(r.anna, "DELETE", "/shares/"+string(dbtest.Get[model.ID](r.Env, `select id from shares where document_id = $1 and revoked_at is null`, whole)), nil)
	r.is("no longer shared, ben has", r.list(r.ben, ""), "")
	r.do(r.anna, "POST", "/documents/"+string(whole)+"/apart", nil)
	r.is("taken apart, ben has", r.list(r.ben, ""), "")
	dbtest.CheckIsolation(r.Env)
}

func TestTheEndOfATagShareOfAStack(t *testing.T) {
	r := startJoining(t)
	tag, share := r.Tag(r.anna.Tenant, "Familie"), model.NewID()
	r.Exec(`insert into shares (id, owner_tenant, tag_id, target_tenant) values ($1, $2, $3, $4)`, share, r.anna.Tenant, tag, r.ben.Tenant)
	for _, id := range []model.ID{r.a, r.b} {
		r.Exec(`insert into document_tags (tenant_id, document_id, tag_id) values ($1, $2, $3)`, r.anna.Tenant, id, tag)
	}
	r.join(r.a, r.b)
	r.is("ben has", r.list(r.ben, ""), "whole:inbox")
	r.do(r.anna, "DELETE", "/shares/"+string(share), nil)
	r.is("after the end, ben has", r.list(r.ben, ""), "")
}

// The second stack of the same pages has nothing from the first one.
func TestJoiningAgain(t *testing.T) {
	r := startJoining(t)
	shares := r.shareBoth(r.ben)
	whole := r.join(r.a, r.b)
	r.do(r.anna, "POST", "/documents/"+string(whole)+"/pages", map[string]any{"ops": []any{map[string]any{"page": 3, "delete": true}}})
	r.WaitForJobs()
	r.do(r.anna, "POST", "/documents/"+string(whole)+"/apart", nil)
	for _, s := range shares {
		r.do(r.anna, "DELETE", "/shares/"+string(s), nil)
	}
	r.do(r.anna, "PATCH", "/documents/"+string(r.a), map[string]any{"title": "Neuer Titel"})
	again := r.join(r.a, r.b)
	if d := r.get(r.anna, again); again == whole || d.PageCount != 3 || d.Title != "Neuer Titel" {
		t.Errorf("the same: %v, %d pages, %q", again == whole, d.PageCount, d.Title)
	}
	r.is("ben has", r.list(r.ben, ""), "")
}

// Ben sees both through a group. His own things go along.
func TestAMemberOfAGroupKeepsTheirThings(t *testing.T) {
	r := startJoining(t)
	group := r.Tenant("virtual", "Familie")
	r.Member(group, r.anna.ID, "admin", "active")
	r.Member(group, r.ben.ID, "viewer", "active")
	r.ShareDocument(r.anna.Tenant, r.a, group, "read")
	r.ShareDocument(r.anna.Tenant, r.b, group, "read")
	r.do(r.ben, "POST", "/deadlines", map[string]any{"documentId": r.a, "date": "2030-01-01", "note": "von Ben"})
	mine := r.Tag(r.ben.Tenant, "Meins")
	r.do(r.ben, "PATCH", "/documents/"+string(r.a), map[string]any{"tagIds": []model.ID{mine}})
	whole := r.join(r.a, r.b)
	r.is("ben finds with his tag", r.list(r.ben, "?tag="+string(mine)), "whole:inbox")
	if n := r.count(`select count(*) from deadlines where document_id = $1 and tenant_id = $2 and note = 'von Ben'`, whole, r.ben.Tenant); n != 1 {
		t.Errorf("%d reminders", n)
	}
	if status, code := r.As(r.ben).JSON("POST", "/deadlines", map[string]any{"documentId": r.a, "date": "2030-01-02"}, nil); code != "part_of_stack" {
		t.Errorf("a reminder where nobody sees it: %d %s", status, code)
	}
}

// For somebody who sees only one page nothing changes.
func TestAPageSharedAlone(t *testing.T) {
	r := startJoining(t)
	r.ShareDocument(r.anna.Tenant, r.a, r.cleo.Tenant, "read")
	r.do(r.anna, "POST", "/documents/"+string(r.a)+"/file", nil)
	r.join(r.a, r.b)
	r.is("filed", r.list(r.cleo, "?status=filed"), "part-a:filed")
	r.is("in the inbox", r.list(r.cleo, "?status=inbox"), "")
	r.is("all", r.list(r.cleo, ""), "part-a:filed")
	if status, code := r.As(r.cleo).JSON("POST", "/deadlines", map[string]any{"documentId": r.a, "date": "2030-01-02"}, nil); status >= 300 {
		t.Errorf("no reminder: %d %s", status, code)
	}
}

func TestAPageGoesWhileJoining(t *testing.T) {
	r := startJoining(t)
	tx, err := r.Super.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	run := func(sql string) {
		t.Helper()
		if _, err := tx.Exec(t.Context(), sql, r.a); err != nil {
			t.Fatal(err)
		}
	}
	run(`select 1 from documents where id = $1 for update`)
	done := make(chan string)
	go func() {
		_, code := r.As(r.anna).JSON("POST", "/documents/merge", ids{[]model.ID{r.a, r.b}}, nil)
		done <- code
	}()
	r.Eventually("the join waits", func() bool {
		return r.count(`select count(*) from pg_stat_activity where wait_event_type = 'Lock' and datname = current_database()`) > 0
	})
	run(`insert into document_files (tenant_id, document_id, role, version, sha256, mime, size, filename)
		select tenant_id, document_id, role, version + 1, sha256, mime, size, filename from document_files where document_id = $1 and role = 'archive'`)
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	r.is("the answer", <-done, "conflict")
}

func TestAStackHasBookingsAndEInvoice(t *testing.T) {
	r := startJoining(t)
	r.Exec(`insert into links (document_id, kind, target_id, title) values ($1, 'firefly', '77', 'Buchung'), ($1, 'mail', '1', 'Mail')`, r.a)
	r.Exec(`insert into facts (document_id, key, type, value, source) values ($1, 'invoice_number', 'text', 'R-77', 'einvoice')
		on conflict (document_id, key) do update set value = excluded.value, source = excluded.source`, r.a)
	whole := r.join(r.a, r.b)
	r.is("links", dbtest.Get[string](r.Env, `select string_agg(title, ',') from links where document_id = $1`, whole), "Buchung")
	r.is("number", dbtest.Get[string](r.Env, `select string_agg(value, ',') from facts where document_id = $1 and key = 'invoice_number'`, whole), "R-77")
}

func (r *joining) policies(whole model.ID) string {
	return dbtest.Get[string](r.Env, `select string_agg(ai_policy, ' ' order by array_position($1::uuid[], id)) from documents where id = any ($1::uuid[])`, []model.ID{whole, r.a, r.b})
}

func (r *joining) policy(id model.ID, p string) string {
	_, code := r.As(r.anna).JSON("PATCH", "/documents/"+string(id), map[string]any{"aiPolicy": p}, nil)
	return code
}

// The text of a stack is that of its parts.
func TestWithoutAIIsForTheStackAndItsParts(t *testing.T) {
	r := startJoining(t)
	whole := r.join(r.a, r.b)
	r.is("close", r.policy(whole, "none"), "")
	r.is("closed", r.policies(whole), "none none none")
	r.is("open", r.policy(whole, "standard"), "")
	r.is("opened", r.policies(whole), "standard standard standard")
	r.is("close a part", r.policy(r.a, "none"), "")
	r.is("closed with a part", r.policies(whole), "none none standard")
	r.is("open", r.policy(whole, "standard"), "part_without_ai")
	r.is("open a part", r.policy(r.a, "standard"), "part_of_stack")
	r.is("close all", r.policy(whole, "none"), "")
	r.do(r.anna, "POST", "/documents/"+string(whole)+"/apart", nil)
	r.is("taken apart", r.policies(whole), "none none none")
	r.WaitForJobs()
	r.is("now a part can be opened", r.policy(r.b, "standard"), "")
}

// Two pages wait for the AI and are joined. Then somebody decides against it.
func TestWhatWaitsInAStackIsClosed(t *testing.T) {
	const secret = "Geheimwort"
	for name, off := range map[string]func(r *joining, whole model.ID){
		"stack":   func(r *joining, whole model.ID) { r.is("close", r.policy(whole, "none"), "") },
		"archive": func(r *joining, _ model.ID) { r.switchOff("") },
		"channel": func(r *joining, _ model.ID) {
			r.switchOff(dbtest.Get[model.ID](r.Env, `select channel_id from documents where id = $1`, r.a))
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := start(t)
			r := &joining{env: e, anna: e.User("Anna")}
			r.allow(r.anna, false)
			r.a = r.add(r.anna, "eins.pdf", textPDF("Erste Seite "+secret)).ID
			r.b = r.add(r.anna, "zwei.pdf", textPDF("Zweite Seite "+secret)).ID
			if name == "channel" {
				for _, id := range []model.ID{r.a, r.b} {
					channel := model.NewID()
					r.Exec(`insert into channels (id, tenant_id, kind, name) values ($1, $2, 'watch', $3)`, channel, r.anna.Tenant, "Ordner "+string(id))
					r.Exec(`update documents set channel_id = $2 where id = $1`, id, channel)
				}
			}
			whole := r.join(r.a, r.b)
			off(r, whole)
			r.fake.Reset()
			r.allow(r.anna, true)
			r.resume()
			r.Exec(`update document_ingest set tried_at = null, tries = 0`)
			r.sweep()
			r.WaitForJobs()
			if r.fake.Saw(secret) {
				t.Error("the provider saw the stack")
			}
			if name == "channel" { // the other page may go out alone
				return
			}
			r.do(r.anna, "POST", "/documents/"+string(whole)+"/apart", nil)
			r.WaitForJobs()
			if r.fake.Saw(secret) {
				t.Error("the provider saw the pages")
			}
		})
	}
}

// Read long ago, but not by the AI. Then the archive was closed for what is new.
func TestTakingApartAsksNoAIInAClosedArchive(t *testing.T) {
	r := startJoining(t)
	whole := r.join(r.a, r.b)
	r.Exec(`update chunks set embedding = null`)
	r.Exec(`update tenants set ai_policy_default = 'none' where id = $1`, r.anna.Tenant)
	r.fake.Reset()
	r.do(r.anna, "POST", "/documents/"+string(whole)+"/apart", nil)
	r.WaitForJobs()
	if r.fake.Saw("Garten") {
		t.Error("the provider saw a page")
	}
}

func (r *joining) switchOff(channel model.ID) {
	r.t.Helper()
	if channel == "" {
		r.Exec(`update tenants set ai_policy_default = 'none' where id = $1`, r.anna.Tenant)
	} else {
		r.Exec(`update channels set ai_policy = 'none' where id = $1`, channel)
	}
	if err := r.App.DB.Tx(r.Context(r.anna), func(ctx context.Context, tx pgx.Tx) error {
		return r.App.Services.Documents().WithoutAI(ctx, tx, r.anna.Tenant, channel, false)
	}); err != nil {
		r.t.Fatal(err)
	}
}

func TestClosingAndMovingAtOnce(t *testing.T) {
	r := startJoining(t)
	whole := r.join(r.a, r.b)
	firm := r.Tenant("business", "Firma")
	r.Member(firm, r.anna.ID, "admin", "active")
	for i := range 15 {
		to := []model.ID{firm, r.anna.Tenant}[i%2]
		r.Exec(`update documents set ai_policy = 'standard', part_closed = false where id = any ($1::uuid[])`, []model.ID{r.a, r.b})
		r.Exec(`update documents set ai_policy = 'standard' where id = $1`, whole)
		done := make(chan string, 2)
		go func() {
			_, code := r.As(r.anna).JSON("POST", "/documents/"+string(whole)+"/move", map[string]any{"tenantId": to}, nil)
			done <- code
		}()
		go func() { done <- r.policy(r.a, "none") }()
		if a, b := <-done, <-done; a+b != "" {
			t.Fatalf("round %d: %s %s", i, a, b)
		}
	}
}

func TestASharedTagIsTakenOffAStack(t *testing.T) {
	r := startJoining(t)
	tag, other := r.Tag(r.anna.Tenant, "Familie"), r.Tag(r.anna.Tenant, "Garten")
	r.Exec(`insert into shares (owner_tenant, tag_id, target_tenant) values ($1, $2, $3)`, r.anna.Tenant, tag, r.ben.Tenant)
	r.Exec(`insert into document_tags (tenant_id, document_id, tag_id) select $1, d, t from unnest($2::uuid[]) d, unnest($3::uuid[]) t`, r.anna.Tenant, []model.ID{r.a, r.b}, []model.ID{tag, other})
	whole := r.join(r.a, r.b)
	r.is("ben has", r.list(r.ben, ""), "whole:inbox")
	r.do(r.anna, "PATCH", "/documents/"+string(whole), map[string]any{"tagIds": []model.ID{}})
	r.is("then ben has", r.list(r.ben, ""), "")
	if n := r.count(`select count(*) from document_tags where tag_id = $1`, other); n != 2 {
		t.Errorf("a tag that shares nothing is on %d parts", n)
	}
	// A move takes the tags along.
	firm := r.Tenant("business", "Firma")
	r.Member(firm, r.anna.ID, "admin", "active")
	r.Exec(`insert into document_tags (tenant_id, document_id, tag_id) select $1, d, $3 from unnest($2::uuid[]) d`, r.anna.Tenant, []model.ID{whole, r.a, r.b}, tag)
	r.do(r.anna, "POST", "/documents/"+string(whole)+"/move", map[string]any{"tenantId": firm})
	if n := r.count(`select count(*) from document_tags dt join tags t on t.id = dt.tag_id where t.name = 'Familie' and dt.tenant_id = $1`, firm); n != 3 {
		t.Errorf("%d of 3 have the tag after the move", n)
	}
}

// Cleo has one page, then for a moment the whole, then the page again.
func TestAStackIsSharedLater(t *testing.T) {
	r := startJoining(t)
	r.ShareDocument(r.anna.Tenant, r.a, r.cleo.Tenant, "edit")
	r.do(r.cleo, "POST", "/deadlines", map[string]any{"documentId": r.a, "date": "2030-01-01", "note": "von Cleo"})
	whole := r.join(r.a, r.b)
	if d := r.get(r.cleo, r.a); d.Access.CanEdit || d.PartOf != nil {
		t.Errorf("a part: can edit %v, part of %v", d.Access.CanEdit, d.PartOf)
	}
	if status, code := r.As(r.cleo).JSON("PATCH", "/documents/"+string(r.a), map[string]any{"title": "x"}, nil); code != "forbidden" {
		t.Errorf("title of a part: %d %s", status, code)
	}
	reminders := func() string {
		var out struct{ Items []model.Deadline }
		r.As(r.cleo).JSON("GET", "/deadlines", nil, &out)
		var on []string
		for _, d := range out.Items {
			on = append(on, map[model.ID]string{r.a: "part", whole: "whole"}[d.DocumentID])
		}
		return strings.Join(on, " ")
	}
	r.is("reminder", reminders(), "part")
	var share struct{ ID model.ID }
	r.As(r.anna).JSON("POST", "/shares", map[string]any{"subject": "document", "subjectId": whole, "targetTenantId": r.cleo.Tenant, "permission": "read"}, &share)
	r.is("cleo has", r.list(r.cleo, ""), "whole:inbox")
	r.is("reminder", reminders(), "whole")
	r.do(r.anna, "DELETE", "/shares/"+string(share.ID), nil)
	r.is("then cleo has", r.list(r.cleo, ""), "part-a:inbox")
	r.is("reminder", reminders(), "part")
}

func TestJoiningWhatIsSharedWithAGroupOfOthers(t *testing.T) {
	r := startJoining(t)
	firm, group := r.Tenant("business", "Firma"), r.Tenant("virtual", "Familie")
	r.Member(firm, r.anna.ID, "admin", "active")
	r.Member(firm, r.ben.ID, "editor", "active")
	r.Member(group, r.anna.ID, "admin", "active")
	r.Member(group, r.cleo.ID, "viewer", "active")
	for _, id := range []model.ID{r.a, r.b} {
		r.do(r.anna, "POST", "/documents/"+string(id)+"/move", map[string]any{"tenantId": firm})
		r.do(r.anna, "POST", "/shares", map[string]any{"subject": "document", "subjectId": id, "targetTenantId": group, "permission": "read"})
	}
	r.do(r.ben, "POST", "/documents/merge", ids{[]model.ID{r.a, r.b}})
	r.WaitForJobs()
	r.is("cleo has", r.list(r.cleo, ""), "whole:inbox")
}

func TestLessPermissionOnAStack(t *testing.T) {
	r := startJoining(t)
	for _, id := range []model.ID{r.a, r.b} {
		r.ShareDocument(r.anna.Tenant, id, r.ben.Tenant, "edit")
	}
	whole := r.join(r.a, r.b)
	r.do(r.anna, "PATCH", "/shares/"+string(dbtest.Get[model.ID](r.Env, `select id from shares where document_id = $1`, whole)), map[string]any{"permission": "read"})
	r.do(r.anna, "POST", "/documents/"+string(whole)+"/apart", nil)
	if status, code := r.As(r.ben).JSON("PATCH", "/documents/"+string(r.a), map[string]any{"title": "x"}, nil); code != "forbidden" {
		t.Errorf("ben edits a page: %d %s", status, code)
	}
}

// Whatever has closed a stack from outside, it can be opened as a whole.
func TestAStackClosedFromOutsideCanBeOpened(t *testing.T) {
	r := startJoining(t)
	whole := r.join(r.a, r.b)
	firm := r.Tenant("business", "Firma")
	r.Member(firm, r.anna.ID, "admin", "active")
	r.Exec(`update tenants set ai_policy_default = 'none'`)
	if err := r.App.DB.Tx(r.Context(r.anna), func(ctx context.Context, tx pgx.Tx) error {
		return r.App.Services.Documents().WithoutAI(ctx, tx, r.anna.Tenant, "", true)
	}); err != nil {
		t.Fatal(err)
	}
	r.is("archive closed", r.policies(whole), "none none none")
	r.is("open", r.policy(whole, "standard"), "")
	r.do(r.anna, "POST", "/documents/"+string(whole)+"/move", map[string]any{"tenantId": firm})
	r.is("moved to a closed archive", r.policies(whole), "none none none")
	r.is("open", r.policy(whole, "standard"), "")
	r.is("opened", r.policies(whole), "standard standard standard")
}

func TestClosingAndHandingOverAtOnce(t *testing.T) {
	r := startJoining(t)
	whole := r.join(r.a, r.b)
	from, to := r.anna, r.ben
	for i := range 10 {
		r.Exec(`update documents set ai_policy = 'standard', part_closed = false where id = any ($1::uuid[])`, []model.ID{r.a, r.b})
		r.Exec(`update documents set ai_policy = 'standard' where id = $1`, whole)
		var offer struct{ ID model.ID }
		if status, code := r.As(from).JSON("POST", "/documents/"+string(whole)+"/handover", map[string]any{"tenantId": to.Tenant}, &offer); status >= 300 {
			t.Fatal(status, code)
		}
		done := make(chan string, 2)
		go func() {
			_, code := r.As(to).JSON("POST", "/handovers/"+string(offer.ID)+"/accept", nil, nil)
			done <- code
		}()
		go func() {
			_, code := r.As(from).JSON("PATCH", "/documents/"+string(r.a), map[string]any{"aiPolicy": "none"}, nil)
			if code == "not_found" { // it had gone already
				code = ""
			}
			done <- code
		}()
		if a, b := <-done, <-done; a+b != "" {
			t.Fatalf("round %d: %s %s", i, a, b)
		}
		from, to = to, from
	}
}
