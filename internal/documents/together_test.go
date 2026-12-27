package documents_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/deadlines"
	"aktenfuchs/internal/documents"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/push"
	"aktenfuchs/internal/shares"
	"aktenfuchs/internal/tenants"
)

// together starts the real modules that documents tells about changes. Jobs do
// not run, so a test can look at the queue.
func together(t *testing.T, more ...func(*app.App) error) *apptest.Server {
	t.Helper()
	return apptest.New(t, apptest.Options{Modules: append([]func(*app.App) error{
		documents.Register, shares.Register, tenants.Register, deadlines.Register, push.Register}, more...)})
}

func queued(s *apptest.Server, kind string) int {
	return dbtest.Get[int](s.Env, `select count(*) from jobs where kind = $1`, kind)
}

func TestFilingStartsWebhooksAndFirefly(t *testing.T) {
	t.Parallel()
	s := together(t)
	anna := s.User("Anna")
	s.Exec(`insert into webhooks (tenant_id, url, secret) values ($1, 'https://example.org/hook', '')`, anna.Tenant)
	s.Exec(`insert into integrations (tenant_id, kind, config) values ($1, 'firefly', '{"enabled": true}')`, anna.Tenant)
	count := func(what string, want int) {
		t.Helper()
		if w, f := queued(s, "webhook"), queued(s, "firefly.match"); w != want || f != want {
			t.Errorf("%s: %d webhooks and %d matches, want %d each", what, w, f, want)
		}
		s.Exec(`delete from jobs`)
	}
	file := func(ctx context.Context, doc model.ID, auto bool) {
		t.Helper()
		if err := inTx(s, ctx, func(ctx context.Context, tx pgx.Tx, d app.Documents) error { return d.File(ctx, tx, doc, auto) }); err != nil {
			t.Fatal(err)
		}
	}
	byHand, bulk, auto, old := inbox(s, anna.Tenant, "a"), inbox(s, anna.Tenant, "b"), inbox(s, anna.Tenant, "c"), inbox(s, anna.Tenant, "d")
	a := s.As(anna)
	send(t, a, "POST", at(byHand)+"/file", nil)
	count("by hand", 1)
	send(t, a, "POST", at(byHand)+"/file", nil)
	count("filed already", 0)
	expect(t, a, "POST", "/documents/bulk", body{"ids": []model.ID{bulk}, "action": "file"}, 200, "")
	count("bulk", 1)
	file(s.AsTenant(anna.Tenant), auto, true)
	count("automatically", 1)
	s.Exec(`update documents set source_kind = 'import' where id = $1`, old)
	file(s.AsTenant(anna.Tenant), old, true)
	count("import", 0)
	send(t, a, "POST", at(old)+"/unfile", nil)
	send(t, a, "POST", at(old)+"/file", nil)
	count("imported, filed by hand later", 1)
}

func TestFactsBringDeadlines(t *testing.T) {
	t.Parallel()
	s := together(t)
	anna, ben := s.User("Anna"), s.User("Ben")
	doc := s.Document(anna.Tenant, "Rechnung")
	s.ShareDocument(anna.Tenant, doc, ben.Tenant, "edit")
	due := func() string {
		return dbtest.Get[string](s.Env, `select coalesce((select date::text from deadlines where document_id = $1 and kind = 'due'), '')`, doc)
	}
	facts := func(date string) body {
		return body{"facts": []body{{"key": "due_date", "type": "date", "value": date}, {"key": "gross", "type": "money", "value": "12"}}}
	}
	a, b := s.As(anna), s.As(ben)
	send(t, a, "PUT", at(doc)+"/facts", facts("2099-05-01"))
	if due() != "2099-05-01" {
		t.Errorf("due %q", due())
	}
	if !dbtest.Get[bool](s.Env, `select d.xmin = f.xmin from deadlines d join facts f on f.document_id = d.document_id and f.key = 'due_date' where d.document_id = $1`, doc) {
		t.Error("the deadline was written in another transaction than the fact")
	}
	// The deadline is the owner's, so an edit share leaves it to a job.
	send(t, b, "PUT", at(doc)+"/facts", facts("2099-06-01"))
	if n := queued(s, "deadlines.derive"); n != 1 {
		t.Errorf("%d jobs", n)
	}
	send(t, a, "PUT", at(doc)+"/facts", body{"facts": []body{}})
	if due() != "" {
		t.Errorf("the fact is gone, the deadline is not: %q", due())
	}
}

type brokenDeadlines struct{ app.Deadlines }

func (brokenDeadlines) Derive(context.Context, pgx.Tx, model.ID) error { return errors.New("broken") }

func TestFactsFailWithDeadlines(t *testing.T) {
	t.Parallel()
	s := together(t, func(a *app.App) error { a.Services.SetDeadlines(brokenDeadlines{}); return nil })
	anna := s.User("Anna")
	doc := s.Document(anna.Tenant, "Rechnung")
	expect(t, s.As(anna), "PUT", at(doc)+"/facts", body{"facts": []body{{"key": "gross", "type": "money", "value": "12"}}}, 500, "internal")
	if n := dbtest.Get[int](s.Env, `select count(*) from facts where document_id = $1`, doc); n != 0 {
		t.Error("the fact was stored without its deadline")
	}
}

// Everybody who has to answer or got something hears of it; the notifier drops
// what has no connection between sender and receiver.
func TestPeopleAreNotified(t *testing.T) {
	t.Parallel()
	s := together(t)
	anna, ben := s.User("Anna"), s.User("Ben")
	a := s.As(anna)
	doc := s.Document(anna.Tenant, "Brief")
	heard := func(what, kind string) {
		t.Helper()
		if n := dbtest.Get[int](s.Env, `select count(*) from jobs where kind = 'push.send' and payload->>'text' = $1`, kind); n != 1 {
			t.Errorf("%s: %d notifications", what, n)
		}
		s.Exec(`delete from jobs`)
	}
	expect(t, a, "POST", at(doc)+"/handover", body{"tenantId": ben.Tenant}, 201, "")
	s.Exec(`insert into push_subscriptions (user_id, endpoint, p256dh, auth) values ($1, 'https://example.org/push', 'x', 'y')`, ben.ID)
	if err := s.App.DB.Tx(s.AsTenant(anna.Tenant), func(ctx context.Context, tx pgx.Tx) error {
		var n int
		if err := tx.QueryRow(ctx, `select count(*) from app_push_targets(null, $1::uuid)`, ben.Tenant).Scan(&n); err != nil {
			return err
		}
		if n != 1 {
			t.Errorf("the notification about an offer would reach %d devices", n)
		}
		return nil
	}); err != nil {
		t.Error(err)
	}
	heard("handover", model.NotifyHandover)
	expect(t, a, "POST", "/shares", body{"subject": "document", "subjectId": doc, "targetTenantId": ben.Tenant, "permission": "read"}, 201, "")
	heard("share", model.NotifyShared)
	var shop model.Tenant
	a.JSON("POST", "/tenants", body{"kind": "business", "name": "Laden"}, &shop)
	expect(t, a, "POST", "/tenants/"+string(shop.ID)+"/members", body{"userId": ben.ID, "role": "viewer"}, 201, "")
	heard("invitation", model.NotifyInvitation)
}

// What the Firefly job does: a link by the tenant itself, without a person.
func TestFireflyLinkFromAJob(t *testing.T) {
	t.Parallel()
	s := together(t)
	anna, ben := s.User("Anna"), s.User("Ben")
	doc := s.Document(anna.Tenant, "Rechnung")
	link := model.Link{Kind: model.LinkFirefly, TargetID: "12", Title: "Firefly III · 2026-01-31 · 89.90 EUR", URL: "http://firefly.example.org/transactions/show/12"}
	add := func(tenant model.ID) error {
		return inTx(s, s.AsTenant(tenant), func(ctx context.Context, tx pgx.Tx, d app.Documents) error { return d.AddLink(ctx, tx, doc, link) })
	}
	for range 2 { // a job may run twice
		if err := add(anna.Tenant); err != nil {
			t.Fatal(err)
		}
	}
	d := apptest.Get[model.DocumentDetail](s.As(anna), at(doc))
	if len(d.Links) != 1 || d.Links[0].Kind != link.Kind || d.Links[0].TargetID != "12" || d.Links[0].URL != link.URL || d.Links[0].Title != link.Title {
		t.Errorf("links %+v", d.Links)
	}
	if err := add(ben.Tenant); httpx.FromError(err).Status != 404 {
		t.Errorf("a job of another tenant: %v", err)
	}
	s.ShareDocument(anna.Tenant, doc, ben.Tenant, "edit")
	if err := add(ben.Tenant); httpx.FromError(err).Status != 403 {
		t.Errorf("a job of a tenant it is shared with: %v", err)
	}
	// Date and amount come from the owner's bank account.
	if d := apptest.Get[model.DocumentDetail](s.As(ben), at(doc)); len(d.Links) != 0 {
		t.Errorf("Ben sees the owner's bank transaction: %+v", d.Links)
	}
	if d := apptest.Get[model.DocumentDetail](s.As(anna), at(doc)); len(d.Links) != 1 {
		t.Errorf("the owner sees %+v", d.Links)
	}
}

// The way families share: with a group, whose members put their own tags on it.
func TestOverlayThroughGroupsAndBusinesses(t *testing.T) {
	t.Parallel()
	s := together(t)
	anna, ben, cleo := s.User("Anna"), s.User("Ben"), s.User("Cleo")
	for kind, role := range map[string]string{"virtual": "viewer", "business": "viewer"} {
		group := s.Tenant(kind, "Gemeinsam "+kind)
		s.Member(group, ben.ID, role, "active")
		s.Member(group, cleo.ID, "admin", "active")
		doc, tag := s.Document(anna.Tenant, "Zeugnis"), s.Tag(ben.Tenant, "Bens "+kind)
		s.ShareDocument(anna.Tenant, doc, group, "read")
		d := send(t, s.As(ben), "PATCH", at(doc), body{"tagIds": []model.ID{tag}, "categoryId": category(s, ben.Tenant, "tax")})
		if len(d.Tags) != 1 || d.Category == nil {
			t.Errorf("%s: Ben sees tags %v, category %+v", kind, names(d.Tags), d.Category)
		}
		for name, p := range map[string]dbtest.Person{"owner": anna, "other member": cleo} {
			if d := apptest.Get[model.DocumentDetail](s.As(p), at(doc)); len(d.Tags) != 0 || d.Category != nil {
				t.Errorf("%s: %s sees tags %v, category %+v", kind, name, names(d.Tags), d.Category)
			}
		}
	}
}

func TestReceiverHearsOfTheOffer(t *testing.T) {
	t.Parallel()
	s := together(t)
	anna, ben := s.User("Anna"), s.User("Ben")
	child := s.Tenant("person", "Kind")
	s.Member(child, anna.ID, "admin", "active")
	a, b := s.As(anna), s.As(ben)
	doc := s.Document(anna.Tenant, "Brief")
	heard := func(what string) {
		t.Helper()
		if !dbtest.Get[bool](s.Env, `select exists (select 1 from events where type = 'membership' and $1::uuid = any (audience))`, ben.Tenant) {
			t.Errorf("%s: Ben is not told", what)
		}
		forget(s)
	}
	offer := func() (h model.Handover) {
		t.Helper()
		if st, code := a.JSON("POST", at(doc)+"/handover", body{"tenantId": ben.Tenant}, &h); st != 201 {
			t.Fatalf("offer: %d %s", st, code)
		}
		heard("offer")
		return h
	}
	expect(t, a, "DELETE", "/handovers/"+string(offer().ID), nil, 204, "")
	heard("withdrawn")
	offer()
	expect(t, a, "DELETE", at(doc), nil, 204, "")
	heard("trashed")
	send(t, a, "POST", at(doc)+"/restore", nil)
	h := offer()
	send(t, a, "POST", at(doc)+"/move", body{"tenantId": child})
	heard("moved")
	expect(t, b, "POST", "/handovers/"+string(h.ID)+"/accept", nil, 404, "not_found")
	expect(t, b, "GET", at(doc), nil, 404, "not_found")
}

func TestLimitOfOffers(t *testing.T) {
	t.Parallel()
	s := together(t)
	anna, ben := s.User("Anna"), s.User("Ben")
	a := s.As(anna)
	one, two := s.Document(anna.Tenant, "Eins"), s.Document(anna.Tenant, "Zwei")
	s.Exec(`insert into sent (user_id, n) values ($1, 199)`, anna.ID)
	expect(t, a, "POST", at(one)+"/handover", body{"tenantId": ben.Tenant}, 201, "")
	expect(t, a, "POST", at(two)+"/handover", body{"tenantId": ben.Tenant}, 429, "rate_limited")
}

// Sharing a whole archive is one act, however many documents there are.
func TestBulkSharesCountOnce(t *testing.T) {
	t.Parallel()
	s := together(t)
	anna, ben := s.User("Anna"), s.User("Ben")
	a := s.As(anna)
	var ids []model.ID
	for range 210 {
		ids = append(ids, s.Document(anna.Tenant, "Rechnung"))
	}
	var r model.BulkResult
	a.JSON("POST", "/documents/bulk", body{"ids": ids, "action": "share", "tenantId": ben.Tenant}, &r)
	if len(r.OK) != 210 || len(r.Failed) != 0 {
		t.Errorf("%d shared, %d failed", len(r.OK), len(r.Failed))
	}
	expect(t, a, "POST", at(ids[0])+"/handover", body{"tenantId": ben.Tenant}, 201, "")
	s.Exec(`update sent set bulk = 99 where user_id = $1`, anna.ID)
	again := body{"ids": ids[:1], "action": "share", "tenantId": ben.Tenant}
	expect(t, a, "POST", "/documents/bulk", again, 200, "")
	expect(t, a, "POST", "/documents/bulk", again, 429, "rate_limited")
	expect(t, a, "POST", "/documents/bulk", body{"ids": ids[:1], "action": "file"}, 200, "")
}
