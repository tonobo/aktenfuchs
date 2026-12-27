package db_test

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/db"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
)

// These tests send the statements that a buggy or attacked module could send:
// they use the role of a request, so the schema alone has to say no.

func denied(t *testing.T, e *dbtest.Env, ctx context.Context, what, sql string, args ...any) {
	t.Helper()
	if n, err := inTx(e.DB, ctx, sql, args...); !db.IsCode(err, "42501") {
		t.Errorf("%s: %d rows, err = %v, want SQLSTATE 42501", what, n, err)
	}
}

func allowed(t *testing.T, e *dbtest.Env, ctx context.Context, what, sql string, args ...any) {
	t.Helper()
	if n, err := inTx(e.DB, ctx, sql, args...); err != nil || n != 1 {
		t.Errorf("%s: %d rows, err = %v, want one row", what, n, err)
	}
}

func TestDerivedDeadlinesBelongToTheOwner(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	shared, own := e.Document(anna.Tenant, "Rechnung"), e.Document(ben.Tenant, "Notiz")
	e.ShareDocument(anna.Tenant, shared, ben.Tenant, "read")
	a, b := e.As(anna.ID), e.As(ben.ID)

	reminder := model.NewID()
	allowed(t, e, b, "reminder on a shared document", `insert into deadlines (id, tenant_id, document_id, kind, date) values ($1, $2, $3, 'reminder', '2026-01-31')`, reminder, ben.Tenant, own)
	denied(t, e, b, "turn a reminder into a derived deadline", `update deadlines set document_id = $1, derived = true, kind = 'due' where id = $2`, shared, reminder)
	denied(t, e, b, "derived deadline on a foreign document", `insert into deadlines (tenant_id, document_id, kind, derived, date) values ($1, $2, 'due', true, '2026-01-31')`, ben.Tenant, shared)
	allowed(t, e, b, "finish one's own reminder", `update deadlines set done_at = now(), date = '2026-02-01', note = 'x' where id = $1`, reminder)

	derive := `insert into deadlines (tenant_id, document_id, kind, derived, date) values ($1, $2, 'due', true, '2026-01-31')
		on conflict (document_id, kind) where derived do update set date = excluded.date, amount = excluded.amount, currency = excluded.currency`
	allowed(t, e, a, "derive", derive, anna.Tenant, shared)
	allowed(t, e, a, "derive again", derive, anna.Tenant, shared)
	if n, err := inTx(e.DB, b, `update deadlines set done_at = now() where derived`); n != 0 || err != nil {
		t.Errorf("a reader finished the owner's deadline: %d, %v", n, err)
	}
	// Whatever got there, the owner can clean up.
	e.Exec(`update deadlines set tenant_id = $1 where derived`, ben.Tenant)
	allowed(t, e, a, "the owner deletes derived deadlines", `delete from deadlines where document_id = $1 and derived`, shared)
}

func TestEnqueueRules(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	doc, other := e.Document(anna.Tenant, "Rechnung"), e.Document(ben.Tenant, "Notiz")
	e.ShareDocument(anna.Tenant, doc, ben.Tenant, "edit")
	a, b := e.As(anna.ID), e.As(ben.ID)
	const enqueue = `select app_enqueue(uuidv7(), 'process', $1::uuid, $2::uuid, $3::jsonb, $4::timestamptz, $5)`
	job := func() string {
		return dbtest.Get[string](e, `select string_agg(concat_ws(' ', document_id = $1, payload, run_at > now()), ',') from jobs`, doc)
	}

	denied(t, e, b, "own tenant, foreign document", enqueue, ben.Tenant, doc, "{}", nil, "")
	denied(t, e, a, "own tenant, unknown document", enqueue, anna.Tenant, model.NewID(), "{}", nil, "")
	denied(t, e, b, "foreign tenant, own document", enqueue, anna.Tenant, other, "{}", nil, "")
	denied(t, e, b, "a grantee with a payload", enqueue, anna.Tenant, doc, `{"documentId":"x"}`, nil, "k")

	// A key taken by a grantee first must not send the owner's job to the wrong document.
	second := e.Document(anna.Tenant, "Zweite")
	e.ShareDocument(anna.Tenant, second, ben.Tenant, "edit")
	allowed(t, e, b, "a grantee queues", enqueue, anna.Tenant, second, "{}", nil, "k")
	allowed(t, e, a, "the owner queues", enqueue, anna.Tenant, doc, `{"a": 1}`, "2099-01-01T00:00:00Z", "k")
	if got := job(); got != `t {"a": 1} f` { // the earlier time wins
		t.Errorf("job = %s", got)
	}
	e.Exec(`update jobs set run_at = '2099-01-01'`)
	allowed(t, e, b, "a grantee queues the same", enqueue, anna.Tenant, doc, "{}", nil, "k")
	if got := job(); got != `t {"a": 1} t` {
		t.Errorf("the grantee changed the owner's job: %s", got)
	}
}

func TestMoveTakesOnlyItsOwnJobs(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	shop := e.Tenant("business", "Laden")
	e.Member(shop, anna.ID, "admin", "active")
	doc := e.Document(anna.Tenant, "Rechnung")
	e.Exec(`insert into jobs (kind, tenant_id, document_id, dedupe_key, state) values
		('process', $1, $4, 'k', 'queued'), ('embed', $1, $4, 'k', 'queued'), ('ocr', $1, $4, null, 'running'),
		('process', $2, null, 'k', 'queued'), ('mine', $3, $4, 'k', 'queued')`, anna.Tenant, shop, ben.Tenant, doc)
	if _, err := inTx(e.DB, e.As(anna.ID), `update documents set tenant_id = $1 where id = $2`, shop, doc); err != nil {
		t.Fatalf("a queued job stopped the move: %v", err)
	}
	got := dbtest.Get[string](e, `select string_agg(kind || case tenant_id when $1 then ' new' when $2 then ' old' else ' other' end, ',' order by kind)
		from jobs where document_id = $3`, shop, anna.Tenant, doc)
	if got != "embed new,mine other,ocr new,process new" {
		t.Errorf("jobs = %s", got)
	}
}

func TestPublishAndAuditRules(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna, ben, cleo := e.User("Anna"), e.User("Ben"), e.User("Cleo")
	doc, own := e.Document(anna.Tenant, "Rechnung"), e.Document(ben.Tenant, "Notiz")
	share := e.ShareDocument(anna.Tenant, doc, ben.Tenant, "read")
	shop := e.Tenant("business", "Laden")
	e.Member(shop, ben.ID, "viewer", "active")
	a, b := e.As(anna.ID), e.As(ben.ID)
	const publish = `select app_publish('document', $1::uuid, $2::uuid, $3::uuid, $4::uuid[], '{}')`
	none := []model.ID{}

	denied(t, e, b, "event of a foreign tenant", publish, anna.Tenant, nil, nil, none)
	denied(t, e, b, "event of a foreign tenant with an own document", publish, anna.Tenant, own, nil, none)
	denied(t, e, b, "event without tenant", publish, nil, nil, nil, none)
	denied(t, e, b, "event without tenant for somebody else", publish, nil, nil, anna.ID, none)
	denied(t, e, b, "event for a stranger", publish, ben.Tenant, nil, cleo.ID, none)
	denied(t, e, b, "audience of strangers", publish, ben.Tenant, nil, nil, []model.ID{cleo.Tenant})
	denied(t, e, b, "a grantee widens the audience", publish, anna.Tenant, doc, nil, []model.ID{cleo.Tenant})
	denied(t, e, e.As(cleo.ID), "a document one cannot see", publish, cleo.Tenant, doc, nil, none)
	allowed(t, e, b, "event about a shared document", publish, anna.Tenant, doc, nil, none)
	allowed(t, e, a, "event for oneself", publish, nil, nil, anna.ID, none)
	group := e.Tenant("virtual", "Eltern")
	e.Member(group, anna.ID, "admin", "active")
	e.Member(group, cleo.ID, "viewer", "pending")
	allowed(t, e, e.As(anna.ID), "event for an invited person", publish, group, nil, cleo.ID, none)

	// An own reminder on a shared document is nobody else's business.
	e.Exec(`delete from events`)
	allowed(t, e, b, "own event about a shared document", publish, ben.Tenant, doc, nil, none)
	if n := dbtest.Get[int](e, `select count(*) from events where audience = array[$1::uuid]`, ben.Tenant); n != 1 {
		t.Error("the event went to more than the own tenant")
	}
	// Somebody who has just lost access can still be told.
	e.Exec(`update shares set revoked_at = now() where id = $1`, share)
	allowed(t, e, a, "event for a former recipient", publish, anna.Tenant, doc, nil, []model.ID{ben.Tenant})
	e.ShareDocument(anna.Tenant, doc, ben.Tenant, "read")

	// Rights won in this very transaction count: people who join say so.
	joined := e.Tenant("virtual", "Reise")
	e.Member(joined, anna.ID, "admin", "active")
	e.Member(joined, cleo.ID, "viewer", "pending")
	if err := e.DB.Tx(e.As(cleo.ID), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, publish, joined, nil, nil, none); !db.IsCode(err, "42501") {
			t.Errorf("an invited person publishes: %v", err)
		}
		return nil
	}); err == nil {
		t.Error("a failed statement was committed")
	}
	if err := e.DB.Tx(e.As(cleo.ID), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `update memberships set state = 'active' where tenant_id = $1 and user_id = $2`, joined, cleo.ID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, publish, joined, nil, nil, none)
		return err
	}); err != nil {
		t.Errorf("accept and tell: %v", err)
	}
	if err := e.DB.Tx(e.As(anna.ID), func(ctx context.Context, tx pgx.Tx) error {
		var id model.ID
		if err := tx.QueryRow(ctx, `select app_create_tenant('virtual', 'Neu', '', array[$1::uuid])`, cleo.ID).Scan(&id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, publish, id, nil, cleo.ID, none); err != nil {
			return err
		}
		var name string
		if err := tx.QueryRow(ctx, `select name from tenants where id = $1`, id).Scan(&name); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `select app_audit($1::uuid, null, 'created', '{}')`, id)
		return err
	}); err != nil {
		t.Errorf("create, invite and tell: %v", err)
	}

	// ... and rights given up are gone.
	if err := e.DB.Tx(e.As(cleo.ID), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `delete from memberships where tenant_id = $1 and user_id = $2`, joined, cleo.ID); err != nil {
			return err
		}
		var own, left bool
		err := tx.QueryRow(ctx, `select $1::uuid = any (app_admin_tenants()), $2::uuid = any (app_read_tenants())`, cleo.Tenant, joined).Scan(&own, &left)
		if !own || left {
			t.Errorf("after leaving: own tenant %v, left tenant %v", own, left)
		}
		return err
	}); err != nil {
		t.Error(err)
	}

	const audit = `select app_audit($1::uuid, $2::uuid, 'updated', '{}')`
	denied(t, e, b, "history as a reader", audit, anna.Tenant, doc)
	denied(t, e, b, "history as a viewer of the tenant", audit, shop, nil)
	denied(t, e, b, "history of a foreign document in the own tenant", audit, ben.Tenant, doc)
	e.Exec(`update shares set revoked_at = now()`)
	e.ShareDocument(anna.Tenant, doc, ben.Tenant, "edit")
	allowed(t, e, b, "history as an editor", audit, anna.Tenant, doc)
	denied(t, e, b, "history of the tenant as an editor of one document", audit, anna.Tenant, nil)
	allowed(t, e, a, "own history", audit, anna.Tenant, doc)
}

func TestMembershipNeedsConsent(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna, ben, root := e.User("Anna"), e.User("Ben"), e.User("Root")
	e.Exec(`update users set is_admin = true where id = $1`, root.ID)
	state := func(tenant, user model.ID) string {
		return dbtest.Get[string](e, `select coalesce((select state from memberships where tenant_id = $1 and user_id = $2), 'none')`, tenant, user)
	}
	users := func(p dbtest.Person) int {
		return query[int](t, e.DB, e.As(p.ID), `select count(*) from users`)
	}
	create := `select app_create_tenant($1, 'Neu', '', array[$2::uuid])`

	for _, kind := range []string{"virtual", "business", "person"} {
		id := query[model.ID](t, e.DB, e.As(anna.ID), create, kind, ben.ID)
		if a, b := state(id, anna.ID), state(id, ben.ID); a != "active" || b != "pending" {
			t.Errorf("%s: creator %s, other %s", kind, a, b)
		}
		if a, b := users(anna), users(ben); a != 1 || b != 1 {
			t.Errorf("%s: before consent Anna sees %d users and Ben %d", kind, a, b)
		}
		e.Exec(`delete from tenants where id = $1`, id)
	}

	shop := query[model.ID](t, e.DB, e.As(anna.ID), `select app_create_tenant('business', 'Laden', '')`)
	add := `insert into memberships (tenant_id, user_id, role, state) values ($1, $2, 'editor', 'active')`
	allowed(t, e, e.As(anna.ID), "invite", add, shop, ben.ID)
	if s := state(shop, ben.ID); s != "pending" {
		t.Errorf("added to a business: %s", s)
	}
	allowed(t, e, e.As(ben.ID), "accept", `update memberships set state = 'active' where tenant_id = $1 and user_id = $2`, shop, ben.ID)
	if a, b := users(anna), users(ben); a != 2 || b != 2 {
		t.Errorf("colleagues do not see each other: %d, %d", a, b)
	}

	// The instance admin sets up a child for its parents ...
	child := query[model.ID](t, e.DB, e.As(root.ID), create, "person", ben.ID)
	if r, b := state(child, root.ID), state(child, ben.ID); r != "none" || b != "active" {
		t.Errorf("child: admin %s, parent %s", r, b)
	}
	// ... but gets nobody into anything else.
	if group := query[model.ID](t, e.DB, e.As(root.ID), create, "business", ben.ID); state(group, ben.ID) != "pending" {
		t.Error("an instance admin added somebody to a business without asking")
	}
}

func TestMailSeenAndExportVolumesStayInTheirTenant(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	b := e.As(ben.ID)
	channel := dbtest.Get[model.ID](e, `select id from channels where tenant_id = $1`, anna.Tenant)
	export, own := model.NewID(), model.NewID()
	e.Exec(`insert into exports (id, tenant_id, format) values ($1, $2, 'tar'), ($3, $4, 'tar')`, export, anna.Tenant, own, ben.Tenant)

	_, err := inTx(e.DB, b, `insert into mail_seen (tenant_id, channel_id, mail_key) values ($1, $2, 'k')`, ben.Tenant, channel)
	wantCode(t, err, "23503")
	volume := `insert into export_volumes (tenant_id, export_id, n, filename, size) values ($1, $2, 1, $3, 1)`
	_, err = inTx(e.DB, b, volume, ben.Tenant, export, "x.tar")
	wantCode(t, err, "23503")
	for _, name := range []string{"../../etc/passwd", "/etc/passwd", "..", "a/b", ""} {
		_, err = inTx(e.DB, b, volume, ben.Tenant, own, name)
		wantCode(t, err, "23514")
	}
	_, err = inTx(e.DB, b, `insert into export_volumes (tenant_id, export_id, n, filename, size, path) values ($1, $2, 1, 'x.tar', 1, '/etc/passwd')`, ben.Tenant, own)
	wantCode(t, err, "428C9") // generated
	allowed(t, e, b, "own volume", volume, ben.Tenant, own, "aktenfuchs-2026-01.tar")
	if p, want := dbtest.Get[string](e, `select path from export_volumes`), string(ben.Tenant)+"/"+string(own)+"/aktenfuchs-2026-01.tar"; p != want {
		t.Errorf("path = %s, want %s", p, want)
	}
}

func TestInvitationEndsWithLogin(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	child := e.Tenant("person", "Carl")
	e.Member(child, anna.ID, "admin", "active")
	e.Member(child, ben.ID, "admin", "pending")
	carl := model.NewID()
	e.Exec(`insert into users (id, name, email, disabled_at, waiting_since) values ($1, 'Carl', 'carl@example.org', null, null)`, carl)
	e.Exec(`update tenants set user_id = $1 where id = $2`, carl, child)
	if n, err := inTx(e.DB, e.As(ben.ID), `update memberships set state = 'active' where tenant_id = $1 and user_id = $2`, child, ben.ID); err == nil && n > 0 {
		t.Error("an old invitation opened the tenant of a person with login")
	}
	if got := dbtest.Get[string](e, `select string_agg(state, ',') from memberships where tenant_id = $1`, child); got != "active" {
		t.Errorf("memberships = %s, want only the manager", got)
	}
	// Even a row that got there otherwise cannot be accepted.
	e.Exec(`alter table memberships disable trigger user`)
	e.Member(child, ben.ID, "admin", "pending")
	e.Exec(`alter table memberships enable trigger user`)
	denied(t, e, e.As(ben.ID), "accept late", `update memberships set state = 'active' where tenant_id = $1 and user_id = $2`, child, ben.ID)
}

func TestOldOwnerHasNoSayInShares(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna, ben, cleo := e.User("Anna"), e.User("Ben"), e.User("Cleo")
	doc := e.Document(anna.Tenant, "Zeugnis")
	share := e.ShareDocument(anna.Tenant, doc, cleo.Tenant, "read")
	e.Exec(`update documents set tenant_id = $1 where id = $2`, ben.Tenant, doc)
	a, b := e.As(anna.ID), e.As(ben.ID)

	if n, err := inTx(e.DB, a, `update shares set revoked_at = null where id = $1`, share); err == nil && n > 0 {
		t.Error("the old owner brought a share back")
	}
	add := `insert into shares (owner_tenant, document_id, target_tenant) values ($1, $2, $3)`
	denied(t, e, a, "the old owner shares again", add, anna.Tenant, doc, cleo.Tenant)
	// Not even a row that is left over stands in the way of the new owner.
	e.Exec(`update shares set revoked_at = null where id = $1`, share)
	allowed(t, e, b, "the new owner shares", add, ben.Tenant, doc, cleo.Tenant)
	if n := query[int](t, e.DB, a, `select count(*) from shares where owner_tenant = $1`, ben.Tenant); n != 0 {
		t.Error("the old owner sees the new owner's share")
	}
	allowed(t, e, b, "revoke", `update shares set revoked_at = now() where owner_tenant = $1`, ben.Tenant)
	if n, err := inTx(e.DB, b, `update shares set revoked_at = null where owner_tenant = $1`, ben.Tenant); err == nil && n > 0 {
		t.Error("a revoked share came back")
	}
}

func TestPushSubscriptionFollowsTheDevice(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	const endpoint = "https://push.example.org/device"
	register := `select app_register_push($1, $2, 'auth', 'Browser')`
	allowed(t, e, e.As(anna.ID), "first login", register, endpoint, "a")
	allowed(t, e, e.As(ben.ID), "somebody else on the same device", register, endpoint, "b")
	if n := query[int](t, e.DB, e.As(anna.ID), `select count(*) from push_subscriptions`); n != 0 {
		t.Error("Anna still gets messages on Ben's device")
	}
	if k := query[string](t, e.DB, e.As(ben.ID), `select p256dh from push_subscriptions`); k != "b" {
		t.Errorf("key = %s", k)
	}
	denied(t, e, e.AsTenant(anna.Tenant), "a job registers a device", register, endpoint, "c")
	denied(t, e, e.As(anna.ID), "insert past the function", `insert into push_subscriptions (user_id, endpoint, p256dh, auth) values ($1, 'x', '', '')`, anna.ID)
}

// Foreign keys bypass row-level security. A foreign and an unknown id must
// therefore give the same answer, or ids can be probed.
func TestNoExistenceOracles(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	b := e.As(ben.ID)
	own, second := e.Document(ben.Tenant, "Notiz"), e.Document(ben.Tenant, "Zweite")
	group := e.Tenant("virtual", "Geheim")
	link, chat, foreignChat, foreignMsg, msg := model.NewID(), model.NewID(), model.NewID(), model.NewID(), model.NewID()
	e.Exec(`insert into links (id, document_id, kind, target_document_id) values ($1, $2, 'document', $3)`, link, own, second)
	e.Exec(`insert into chats (id, user_id) values ($1, $2), ($3, $4)`, chat, ben.ID, foreignChat, anna.ID)
	e.Exec(`insert into chat_messages (id, chat_id, role) values ($1, $2, 'user'), ($3, $4, 'user')`, msg, chat, foreignMsg, foreignChat)
	category := dbtest.Get[model.ID](e, `select id from categories where tenant_id = $1 limit 1`, ben.Tenant)
	e.Exec(`insert into document_categories (tenant_id, document_id, category_id) values ($1, $2, $3)`, ben.Tenant, own, category)
	channel := dbtest.Get[model.ID](e, `select id from channels where tenant_id = $1`, anna.Tenant)

	// Updates without WHERE: only then the read policy does not look at the new row.
	for _, tc := range []struct {
		what, sql string
		foreign   model.ID
		args      []any
	}{
		{"duplicate_of", `update documents set duplicate_of = $1 where id = $2`, e.Document(anna.Tenant, "A"), []any{own}},
		{"links insert", `insert into links (document_id, kind, target_document_id) values ($2, 'document', $1)`, e.Document(anna.Tenant, "B"), []any{own}},
		{"links update", `update links set target_document_id = $1`, e.Document(anna.Tenant, "C"), nil},
		{"links move", `update links set document_id = $1`, e.Document(anna.Tenant, "D"), nil},
		{"document_categories", `update document_categories set document_id = $1`, e.Document(anna.Tenant, "E"), nil},
		{"chats.document_id", `insert into chats (user_id, document_id) values ($2, $1)`, e.Document(anna.Tenant, "F"), []any{ben.ID}},
		{"chats.document_id update", `update chats set document_id = $1 where id = $2`, e.Document(anna.Tenant, "G"), []any{chat}},
		{"chats.tenant_scope", `insert into chats (user_id, tenant_scope) values ($2, $1)`, group, []any{ben.ID}},
		{"chat_actions.document_id", `insert into chat_actions (chat_id, question_id, document_id, kind, summary) values ($2, $3, $1, 'set_reminder', '')`, e.Document(anna.Tenant, "H"), []any{chat, msg}},
		{"chat_actions.question_id", `insert into chat_actions (chat_id, question_id, kind, summary) values ($2, $1, 'set_reminder', '')`, foreignMsg, []any{chat}},
		{"document_origins.channel_id", `insert into document_origins (document_id, channel_id, source_kind) values ($2, $1, 'upload')`, channel, []any{own}},
		{"document_suggestions.target_tenant", `insert into document_suggestions (document_id, kind, target_tenant) values ($2, 'share', $1)`, group, []any{own}},
		{"shares.target_tenant", `insert into shares (owner_tenant, document_id, target_tenant) values ($2, $3, $1)`, group, []any{ben.Tenant, own}},
		{"handovers.to_tenant", `insert into handovers (document_id, title, from_tenant, to_tenant) values ($3, '', $2, $1)`, group, []any{ben.Tenant, own}},
		{"jobs", `select app_enqueue(uuidv7(), 'x', $2::uuid, $1::uuid, '{}', null, '')`, e.Document(anna.Tenant, "I"), []any{ben.Tenant}},
	} {
		code := func(id model.ID) string {
			_, err := inTx(e.DB, b, tc.sql, append([]any{id}, tc.args...)...)
			for _, c := range []string{"42501", "23503"} {
				if db.IsCode(err, c) {
					return c
				}
			}
			t.Errorf("%s: err = %v, want a refusal", tc.what, err)
			return "none"
		}
		if foreign, unknown := code(tc.foreign), code(model.NewID()); foreign != unknown {
			t.Errorf("%s: a foreign id gives %s, an unknown one %s", tc.what, foreign, unknown)
		}
	}

	allowed(t, e, b, "link own documents", `update links set title = 'x', target_document_id = $1 where id = $2`, second, link)
	allowed(t, e, b, "own duplicate", `update documents set duplicate_of = $1 where id = $2`, second, own)
	allowed(t, e, b, "chat about an own document", `insert into chats (user_id, document_id, tenant_scope) values ($1, $2, $3)`, ben.ID, own, ben.Tenant)
	allowed(t, e, b, "rename a chat", `update chats set title = 'x', updated_at = now() where id = $1`, chat)
	// A document that others name as their original can still leave.
	e.Exec(`update documents set tenant_id = $1 where id = $2`, anna.Tenant, second)
	if n := dbtest.Get[int](e, `select count(duplicate_of) from documents`); n != 0 {
		t.Error("duplicate_of names a document of another tenant")
	}
}

func TestHandoverAnswers(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	doc, id := e.Document(anna.Tenant, "Zeugnis"), model.NewID()
	e.Exec(`insert into handovers (id, document_id, title, from_tenant, to_tenant) values ($1, $2, 'Zeugnis', $3, $4)`, id, doc, anna.Tenant, ben.Tenant)
	answer := `update handovers set state = $1 where id = $2`
	denied(t, e, e.As(ben.ID), "the recipient withdraws", answer, "withdrawn", id)
	denied(t, e, e.As(anna.ID), "the sender declines", answer, "declined", id)
	for _, who := range []dbtest.Person{anna, ben} {
		denied(t, e, e.As(who.ID), "accept past the function", answer, "accepted", id)
	}
	allowed(t, e, e.As(ben.ID), "decline", answer, "declined", id)
	// The recipient cannot write the sender's history, so the database does.
	if got := dbtest.Get[string](e, `select string_agg(action || ' ' || actor_name, ',') from audit_log where tenant_id = $1 and document_id = $2`, anna.Tenant, doc); got != "handover_declined Ben" {
		t.Errorf("history = %s", got)
	}
}

// The search functions step around row-level security to use the indexes. For
// everybody they must find exactly what row-level security would show.
func TestSearchFunctionsMatchRowLevelSecurity(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna, ben, cleo, dora, stranger := e.User("Anna"), e.User("Ben"), e.User("Cleo"), e.User("Dora"), e.User("Emil")
	group := e.Tenant("virtual", "Eltern")
	e.Member(group, cleo.ID, "viewer", "active")
	e.Member(group, dora.ID, "viewer", "pending")
	add := func(tenant model.ID, title string) model.ID {
		id := e.Document(tenant, title)
		e.Exec(`update documents set correspondent_name = 'Stadtwerke ' || title where id = $1`, id)
		e.Exec(`insert into chunks (tenant_id, document_id, idx, text) values ($1, $2, 0, 'Der Zähler steht auf 4711')`, tenant, id)
		e.Exec(`insert into facts (document_id, key, type, value, source) values ($1, 'iban', 'iban', 'DE02 1203 0000 0000 2020 51', 'ai')`, id)
		return id
	}
	toBen, toGroup := add(anna.Tenant, "Strom für Ben"), add(anna.Tenant, "Strom für die Gruppe")
	add(anna.Tenant, "Strom privat")
	add(ben.Tenant, "Strom von Ben")
	trash, ownTrash := add(anna.Tenant, "Strom geteilt im Papierkorb"), add(anna.Tenant, "Strom im Papierkorb")
	e.ShareDocument(anna.Tenant, toBen, ben.Tenant, "read")
	e.ShareDocument(anna.Tenant, trash, ben.Tenant, "read")
	e.ShareDocument(anna.Tenant, toGroup, group, "read")
	e.Exec(`update documents set status = 'trashed' where id = any ($1::uuid[])`, []model.ID{trash, ownTrash})
	// Enough other rows that the indexes are worth it.
	e.Exec(`insert into documents (tenant_id, title, correspondent_name)
		select $1, 'Beleg ' || md5(i::text), 'Firma ' || md5(i::text) from generate_series(1, 3000) i`, stranger.Tenant)
	e.Exec(`insert into chunks (tenant_id, document_id, idx, text) select tenant_id, id, 0, title from documents where tenant_id = $1`, stranger.Tenant)
	e.Exec(`insert into facts (document_id, key, type, value, source) select id, 'number', 'text', md5(title), 'ai' from documents where tenant_id = $1`, stranger.Tenant)
	e.Exec(`analyze`)

	for _, tc := range []struct {
		name, index, fn, rls, term string
	}{
		{"chunks", "chunks_tsv", `select chunk_id::text from app_fts_chunks(to_tsquery('simple', $1))`,
			`select id::text from chunks where tsv @@ to_tsquery('simple', $1)`, "zähler"},
		{"documents", "documents_tsv", `select document_id::text from app_fts_documents(to_tsquery('simple', $1))`,
			`select id::text from documents where tsv @@ to_tsquery('simple', $1)`, "strom"},
		{"titles", "documents_title_trgm", `select document_id::text from app_trgm_titles($1)`,
			`select id::text from documents where title ilike '%' || $1 || '%' or $1 <% title`, "Strom"},
		{"correspondents", "documents_correspondent_trgm", `select document_id::text from app_trgm_correspondents($1)`,
			`select id::text from documents where correspondent_name ilike '%' || $1 || '%' or $1 <% correspondent_name`, "Stadtwreke"},
		{"facts", "facts_norm_trgm", `select fact_id::text from app_trgm_facts($1)`,
			`select id::text from facts where norm like '%' || $1 || '%' or $1 <% norm`, "de0212030000"},
	} {
		for _, who := range []struct {
			name string
			ctx  context.Context
			want int
		}{
			{"owner", e.As(anna.ID), 5}, {"grantee", e.As(ben.ID), 2}, {"virtual member", e.As(cleo.ID), 1},
			{"pending member", e.As(dora.ID), 0}, {"stranger", e.As(stranger.ID), 0}, {"job of the group", e.AsTenant(group), 1},
		} {
			list := func(sql string) (ids string, scans int) {
				if err := e.DB.Tx(who.ctx, func(ctx context.Context, tx pgx.Tx) error {
					if _, err := tx.Exec(ctx, `set local pg_trgm.word_similarity_threshold = 0.5`); err != nil {
						return err
					}
					if err := tx.QueryRow(ctx, `select coalesce(string_agg(id, ' ' order by id), '') from (`+sql+`) x(id)`, tc.term).Scan(&ids); err != nil {
						return err
					}
					return tx.QueryRow(ctx, `select pg_stat_get_xact_numscans($1::text::regclass)`, tc.index).Scan(&scans)
				}); err != nil {
					t.Fatalf("%s: %v", tc.name, err)
				}
				return ids, scans
			}
			got, scans := list(tc.fn)
			want, _ := list(tc.rls)
			if n := len(strings.Fields(got)); got != want || n != who.want {
				t.Errorf("%s as %s: %d rows, want %d and the same as row-level security:\n%s\n%s", tc.name, who.name, n, who.want, got, want)
			}
			if scans == 0 {
				t.Errorf("%s as %s: the index %s was not used", tc.name, who.name, tc.index)
			}
		}
	}

	// Limit, and only among given documents.
	ctx := e.As(anna.ID)
	if n := query[int](t, e.DB, ctx, `select count(*) from app_fts_chunks(to_tsquery('simple', 'zähler'), 2)`); n != 2 {
		t.Errorf("limit: %d", n)
	}
	if n := query[int](t, e.DB, ctx, `select count(*) from app_fts_chunks(to_tsquery('simple', 'zähler'), 10, array[$1::uuid])`, toBen); n != 1 {
		t.Errorf("among given documents: %d", n)
	}
	if n := query[int](t, e.DB, ctx, `select count(*) from app_trgm_titles('100%')`); n != 0 {
		t.Errorf("%% is not a wildcard: %d", n)
	}
}

func TestOverlayTenant(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	shop, group := e.Tenant("business", "Laden"), e.Tenant("virtual", "Eltern")
	e.Member(shop, ben.ID, "editor", "active")
	e.Member(group, ben.ID, "viewer", "active")
	overlay := func(targets ...model.ID) model.ID {
		doc := e.Document(anna.Tenant, "Rechnung")
		for _, target := range targets {
			e.ShareDocument(anna.Tenant, doc, target, "read")
		}
		if id := query[model.ID](t, e.DB, e.As(anna.ID), `select app_overlay_tenant($1)`, doc); id != "" {
			t.Errorf("the owner gets an overlay: %s", id)
		}
		return query[model.ID](t, e.DB, e.As(ben.ID), `select app_overlay_tenant($1)`, doc)
	}
	for name, tc := range map[string]struct{ got, want model.ID }{
		"direct":             {overlay(ben.Tenant), ben.Tenant},
		"group":              {overlay(group), ben.Tenant},
		"business":           {overlay(shop), shop},
		"business and group": {overlay(shop, group), shop},
		"business and self":  {overlay(shop, ben.Tenant), ben.Tenant},
		"not shared":         {overlay(), ""},
	} {
		if tc.got != tc.want {
			t.Errorf("%s: %q, want %q", name, tc.got, tc.want)
		}
	}
}

func TestVocabularyHidesNoAINames(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	secret, plain := e.Document(anna.Tenant, "Befund"), e.Document(anna.Tenant, "Rechnung")
	e.Exec(`update documents set ai_policy = 'none', correspondent_name = 'Praxis' where id = $1`, secret)
	e.Exec(`update documents set correspondent_name = 'Stadtwerke' where id = $1`, plain)
	e.Exec(`insert into correspondents (tenant_id, name) values ($1, 'Unbenutzt')`, anna.Tenant)
	hidden, both, unused := e.Tag(anna.Tenant, "diagnose"), e.Tag(anna.Tenant, "wichtig"), e.Tag(anna.Tenant, "neu")
	_ = unused
	for _, s := range []struct{ doc, tag model.ID }{{secret, hidden}, {secret, both}, {plain, both}} {
		e.Exec(`insert into document_tags (tenant_id, document_id, tag_id) values ($1, $2, $3)`, anna.Tenant, s.doc, s.tag)
	}
	// An own tag on somebody else's document counts as well, even when the share has ended.
	overlay, foreign := e.Tag(anna.Tenant, "scheidung"), e.Document(ben.Tenant, "Bens Befund")
	e.Exec(`update documents set ai_policy = 'none' where id = $1`, foreign)
	e.Exec(`insert into document_tags (tenant_id, document_id, tag_id) values ($1, $2, $3)`, anna.Tenant, foreign, overlay)
	e.Exec(`insert into categories (tenant_id, name) values ($1, 'Therapie')`, anna.Tenant)
	e.Exec(`update categories set name = 'Hautarzt' where tenant_id = $1 and key = 'health'`, anna.Tenant)
	e.Exec(`update documents set category_id = (select id from categories where tenant_id = $1 and key = 'health') where id = $2`, anna.Tenant, secret)
	e.Exec(`insert into document_categories (tenant_id, document_id, category_id) select $1, $2, id from categories where tenant_id = $1 and name = 'Therapie'`, anna.Tenant, foreign)

	// What only the trash knows.
	trash, thrown := e.Tag(anna.Tenant, "weggeworfen"), e.Document(anna.Tenant, "Altpapier")
	e.Exec(`insert into document_tags (tenant_id, document_id, tag_id) values ($1, $2, $3)`, anna.Tenant, thrown, trash)
	e.Exec(`update documents set correspondent_name = 'Altpapier GmbH' where id = $1`, thrown)
	e.Exec(`update documents set status = 'trashed' where id = $1`, thrown)

	for name, ctx := range map[string]context.Context{"person": e.As(anna.ID), "job": e.AsTenant(anna.Tenant)} {
		list := func(kind string) string {
			return query[string](t, e.DB, ctx, `select coalesce(string_agg(name, ',' order by name), '') from app_vocabulary($1) where kind = $2`, anna.Tenant, kind)
		}
		if got := list("tag"); got != "neu,wichtig" {
			t.Errorf("%s: tags %s", name, got)
		}
		if got := list("correspondent"); got != "Stadtwerke" {
			t.Errorf("%s: correspondents %s", name, got)
		}
		// Built-in categories stay available, but not under a private name.
		if got := list("category"); strings.Contains(got, "Therapie") || strings.Contains(got, "Hautarzt") || !strings.Contains(got, "health") || !strings.Contains(got, "Strom") {
			t.Errorf("%s: categories %s", name, got)
		}
	}
	if n := query[int](t, e.DB, e.As(ben.ID), `select count(*) from app_vocabulary($1)`, anna.Tenant); n != 0 {
		t.Errorf("a stranger reads %d names", n)
	}
}

func TestRecipientsMayOnlyEndShares(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna, ben, cleo := e.User("Anna"), e.User("Ben"), e.User("Cleo")
	doc := e.Document(anna.Tenant, "Rechnung")
	share := e.ShareDocument(anna.Tenant, doc, ben.Tenant, "read")
	b := e.As(ben.ID)
	denied(t, e, b, "a recipient raises the permission", `update shares set permission = 'edit' where id = $1`, share)
	if n, err := inTx(e.DB, e.As(cleo.ID), `update shares set revoked_at = now() where id = $1`, share); n != 0 || err != nil {
		t.Errorf("a stranger ended a share: %d, %v", n, err)
	}
	denied(t, e, b, "a recipient ends it with another permission", `update shares set permission = 'edit', revoked_at = now() where id = $1`, share)
	allowed(t, e, b, "a recipient ends the share", `update shares set revoked_at = '2001-01-01' where id = $1`, share)
	if got := dbtest.Get[string](e, `select s.permission || ' ' || (s.revoked_at > now() - interval '1 hour') || ' ' || (l.detail ->> 'permission')
		from shares s join audit_log l on l.document_id = s.document_id and l.action = 'unshared' where s.id = $1`, share); got != "read true read" {
		t.Errorf("the owner reads %s", got)
	}
	if n, err := inTx(e.DB, b, `update shares set revoked_at = null where id = $1`, share); n != 0 || err != nil {
		t.Errorf("a recipient brought a share back: %d, %v", n, err)
	}
	denied(t, e, b, "read the count of others", `select 1 from sent`)
	denied(t, e, b, "count backwards", `select app_count_sent(-1)`)
}

// Nobody extends what a group of the sign-on service has given.
func TestNobodyExtendsTheirOwnAccess(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna := e.User("Anna")
	for _, column := range []string{"access_until", "ai_until", "sign_in_warned"} {
		denied(t, e, e.As(anna.ID), column, `update users set `+column+` = null where id = $1`, anna.ID)
	}
	// An invitation is answered once. After that it takes a new one.
	firm, ben := e.Tenant("business", "Firma"), e.User("Ben")
	e.Member(firm, anna.ID, "admin", "active")
	const answer = `update memberships set state = $3 where tenant_id = $1 and user_id = $2`
	e.Member(firm, ben.ID, "viewer", "pending")
	allowed(t, e, e.As(ben.ID), "decline", answer, firm, ben.ID, "declined")
	denied(t, e, e.As(ben.ID), "join after declining", answer, firm, ben.ID, "active")
	denied(t, e, e.As(ben.ID), "invite oneself", answer, firm, ben.ID, "pending")
	denied(t, e, e.As(anna.ID), "declining after joining", answer, firm, anna.ID, "declined")
	e.Exec(answer, firm, ben.ID, "pending")
	allowed(t, e, e.As(ben.ID), "accept", answer, firm, ben.ID, "active")
}

// Nobody learns from an error whether an id is a group, or exists.
func TestForeignTenantsAllAnswerTheSame(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	group, own := e.Tenant("virtual", "Eltern"), e.Tenant("virtual", "Freunde")
	e.Member(group, anna.ID, "admin", "active")
	e.Member(own, ben.ID, "admin", "active")
	for what, sql := range map[string]string{
		"webhooks":       `insert into webhooks (tenant_id, url, secret) values ($1, 'https://example.org', '')`,
		"tags":           `insert into tags (tenant_id, name) values ($1, 'x')`,
		"correspondents": `insert into correspondents (tenant_id, name) values ($1, 'x')`,
		"channels":       `insert into channels (tenant_id, kind, name) values ($1, 'smtp', 'x')`,
	} {
		for name, id := range map[string]model.ID{"a group of others": group, "a person": anna.Tenant, "nothing": model.NewID()} {
			denied(t, e, e.As(ben.ID), what+" for "+name, sql, id)
		}
		if _, err := inTx(e.DB, e.As(ben.ID), sql, own); !db.IsCode(err, "23514") {
			t.Errorf("%s for an own group: %v", what, err)
		}
	}
}

// The names go to a provider with every document, so a business must not tell
// whose family its people have.
func TestPeopleOfADocumentOfABusiness(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	tim, eva, kai := e.User("Tim"), e.User("Eva"), e.User("Kai")
	firm, child, second, family := e.Tenant("business", "Laden"), e.Tenant("person", "Evas Kind"), e.Tenant("business", "Evas Nebenjob"), e.Tenant("virtual", "Familie")
	for tenant, users := range map[model.ID][]model.ID{firm: {tim.ID, eva.ID}, child: {eva.ID}, second: {eva.ID}, family: {eva.ID, kai.ID}} {
		for _, u := range users {
			e.Member(tenant, u, "admin", "active")
		}
	}
	people := func(ctx context.Context, tenant model.ID) []string {
		return query[[]string](t, e.DB, ctx, `select array_agg(name order by name) from app_ingest_people($1)`, tenant)
	}
	if got := people(e.As(tim.ID), firm); !slices.Equal(got, []string{"Eva", "Laden", "Tim"}) {
		t.Errorf("for the shop: %v", got)
	}
	if got := people(e.As(eva.ID), eva.Tenant); !slices.Equal(got, []string{"Eva", "Evas Kind", "Evas Nebenjob", "Kai", "Laden"}) {
		t.Errorf("for Eva herself: %v", got)
	}
}

// What somebody shares with a group ends when they are no longer in it: they do
// not see any more who is.
func TestLeavingAGroupEndsWhatOneShares(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]func(e *dbtest.Env, group, anna, ben model.ID) (context.Context, string, []any){
		"leave": func(e *dbtest.Env, group, anna, _ model.ID) (context.Context, string, []any) {
			return e.As(anna), `delete from memberships where tenant_id = $1 and user_id = $2`, []any{group, anna}
		},
		"removed": func(e *dbtest.Env, group, anna, ben model.ID) (context.Context, string, []any) {
			return e.As(ben), `delete from memberships where tenant_id = $1 and user_id = $2`, []any{group, anna}
		},
	} {
		e := dbtest.NewEnv(t)
		anna, ben, cleo := e.User("Anna"), e.User("Ben"), e.User("Cleo")
		group, child := e.Tenant("virtual", "Eltern"), e.Tenant("person", "Kind")
		for _, u := range []model.ID{anna.ID, ben.ID, cleo.ID} {
			e.Member(group, u, "admin", "active")
		}
		e.Member(child, anna.ID, "admin", "active")
		e.Member(child, ben.ID, "admin", "active")
		one, two, childs, bens := e.Document(anna.Tenant, "a"), e.Document(anna.Tenant, "b"), e.Document(child, "c"), e.Document(ben.Tenant, "d")
		tag := e.Tag(anna.Tenant, "Haus")
		e.Exec(`insert into document_tags (tenant_id, document_id, tag_id) values ($1, $2, $3)`, anna.Tenant, two, tag)
		e.Exec(`insert into shares (owner_tenant, tag_id, target_tenant) values ($1, $2, $3)`, anna.Tenant, tag, group)
		for doc, owner := range map[model.ID]model.ID{one: anna.Tenant, childs: child, bens: ben.Tenant} {
			e.ShareDocument(owner, doc, group, "read")
		}
		e.Exec(`delete from events`)
		ctx, sql, args := end(e, group, anna.ID, ben.ID)
		allowed(t, e, ctx, name, sql, args...)
		for _, x := range []struct {
			what string
			doc  model.ID
			want bool
		}{{"her document", one, false}, {"one with her tag", two, false}, {"the child's, whose other parent is there", childs, true}, {"Ben's", bens, true}} {
			if got := sees(t, e, e.As(cleo.ID), x.doc); got != x.want {
				t.Errorf("%s: %s can be seen: %v", name, x.what, got)
			}
		}
		if n := dbtest.Get[int](e, `select count(*) from audit_log where action = 'unshared' and tenant_id = $1 and detail ->> 'to' = 'Eltern'`, anna.Tenant); n != 2 {
			t.Errorf("%s: %d entries in her history, want 2", name, n)
		}
		if n := dbtest.Get[int](e, `select count(*) from events where $1::uuid = any (audience)`, anna.Tenant); n < 2 {
			t.Errorf("%s: she has got %d events", name, n)
		}
	}
	// A group that is deleted takes everything along.
	e := dbtest.NewEnv(t)
	anna := e.User("Anna")
	group := e.Tenant("virtual", "Eltern")
	e.Member(group, anna.ID, "admin", "active")
	e.ShareDocument(anna.Tenant, e.Document(anna.Tenant, "a"), group, "read")
	allowed(t, e, e.As(anna.ID), "delete the group", `delete from tenants where id = $1`, group)
}

// A bug in the program must not be able to change what others have spent, or to
// use an account that somebody only sees something of.
func TestAIFunctionsCheckWhatTheyGet(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	doc, bens := e.Document(anna.Tenant, "Brief"), e.Document(ben.Tenant, "Notiz")
	e.ShareDocument(anna.Tenant, doc, ben.Tenant, "read")
	firm := e.Tenant("business", "Firma")
	e.Member(firm, anna.ID, "admin", "active")
	e.Member(firm, ben.ID, "viewer", "active")
	e.Exec(`insert into ai_accounts (user_id, kind, secret) values ($1, 'hetzner', '\x00')`, anna.ID)
	e.Exec(`insert into ai_tenants (tenant_id, own, account_id) select t, true, a.id from ai_accounts a, unnest($1::uuid[]) t`, []model.ID{anna.Tenant, firm})
	account := dbtest.Get[model.ID](e, `select id from ai_accounts`)
	a, b, job := e.As(anna.ID), e.As(ben.ID), e.AsTenant(ben.Tenant)

	reserve := func(ctx context.Context, tenant, account model.ID, revision int, eur, purpose string, seconds int) (id, refused *string, err error) {
		err = e.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `select reservation::text, refused from app_ai_reserve($1::uuid, $2, $3::text::numeric, null, $4, $5::uuid, $6)`, tenant, purpose, eur, seconds, account, revision).Scan(&id, &refused)
		})
		return id, refused, err
	}
	must := func(ctx context.Context, tenant, account model.ID, revision int) string {
		t.Helper()
		id, refused, err := reserve(ctx, tenant, account, revision, "0.01", "document", 60)
		if err != nil || id == nil {
			t.Fatalf("reserve: %v %v", refused, err)
		}
		return *id
	}
	for name, tt := range map[string]struct {
		eur, purpose string
		seconds      int
	}{
		"negative": {"-1", "chat", 60}, "endless": {"Infinity", "chat", 60}, "no number": {"NaN", "chat", 60}, "purpose": {"1", "other", 60}, "for ever": {"1", "chat", 1 << 30}, "no time": {"1", "chat", 0},
	} {
		if _, _, err := reserve(b, "", "", 0, tt.eur, tt.purpose, tt.seconds); !db.IsCode(err, "22023") {
			t.Errorf("reserve, %s: %v", name, err)
		}
	}
	if _, _, err := reserve(b, firm, account, 1, "0.01", "document", 60); !db.IsCode(err, "42501") {
		t.Errorf("a viewer uses the account: %v", err)
	}
	if _, refused, err := reserve(a, anna.Tenant, account, 2, "0.01", "document", 60); err != nil || refused == nil || *refused != "changed" {
		t.Errorf("another revision: %v %v", refused, err)
	}
	if _, refused, err := reserve(job, ben.Tenant, account, 1, "0.01", "document", 60); err != nil || refused == nil || *refused != "changed" {
		t.Errorf("the account of somebody else: %v %v", refused, err)
	}
	denied(t, e, b, "route of a viewer", `select * from app_ai_route($1::uuid, 'document')`, firm)
	denied(t, e, b, "note of a viewer", `select app_ai_note($1::uuid, 'document', $2::uuid, 1, 'key', false)`, firm, account)
	allowed(t, e, job, "note about an account that is not used", `select app_ai_note($1::uuid, 'document', $2::uuid, 1, 'key', true)`, ben.Tenant, account)
	allowed(t, e, a, "note about an older one", `select app_ai_note($1::uuid, 'document', $2::uuid, 0, 'key', true)`, anna.Tenant, account)
	if dbtest.Get[bool](e, `select problem is not null or rests_until is not null from ai_accounts`) {
		t.Error("a foreign or late note was written")
	}

	const settle = `select app_ai_settle($1::uuid, $2::uuid, 'p', 'm', 'extract', $3, 0, 0, 0, $4::text::numeric, 'EUR', $4::text::numeric, true)`
	hers, his := must(a, anna.Tenant, account, 1), must(job, ben.Tenant, "", 0)
	for name, ctx := range map[string]context.Context{"Ben": b, "Ben's job": job} {
		denied(t, e, ctx, name+" settles Anna's", settle, hers, nil, 1, "0")
		allowed(t, e, ctx, name+" releases Anna's", `select app_ai_release($1::uuid)`, hers)
	}
	denied(t, e, a, "Anna settles that of Ben's job", settle, his, nil, 1, "0")
	denied(t, e, a, "without a reservation", settle, model.NewID(), nil, 1, "5")
	if n := dbtest.Get[int](e, `select count(*) from ai_reservations`); n != 2 {
		t.Errorf("%d reservations, want 2", n)
	}
	for name, args := range map[string][]any{"negative tokens": {hers, nil, -1, "0"}, "negative cost": {hers, nil, 1, "-5"}, "no number": {hers, nil, 1, "NaN"}} {
		if _, err := inTx(e.DB, a, settle, args...); !db.IsCode(err, "23514") {
			t.Errorf("%s: %v", name, err)
		}
	}
	allowed(t, e, a, "settle", settle, hers, bens, 1, "0.5")
	allowed(t, e, job, "settle", settle, his, bens, 1, "0.25")
	denied(t, e, a, "twice", settle, hers, nil, 1, "0")
	if got := dbtest.Get[string](e, `select string_agg(concat_ws(' ', tenant_id, payer_id, coalesce(document_id::text, 'unknown'), account_id, purpose, cost_eur), ', ' order by cost_eur) from ai_usage`); got !=
		string(ben.Tenant)+" "+string(ben.ID)+" "+string(bens)+" document 0.25, "+string(anna.Tenant)+" "+string(anna.ID)+" unknown "+string(account)+" document 0.5" {
		t.Errorf("booked: %s", got)
	}
	denied(t, e, a, "a row of one's own making", `insert into ai_usage (tenant_id, provider, model, operation, payer_id, cost_eur) values ($1, 'p', 'm', 'chat', $2, -5)`, anna.Tenant, anna.ID)
	denied(t, e, a, "take a reservation", `select app_ai_take($1::uuid)`, his)
}

// Mails and the documents that came with them, also in other archives.
func TestMailsStayInTheirArchive(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	bill, private, bens := e.Document(anna.Tenant, "Rechnung"), e.Document(anna.Tenant, "Befund"), e.Document(ben.Tenant, "Rechnung")
	join := func(p dbtest.Person, doc model.ID, from ...model.ID) error {
		_, err := inTx(e.DB, e.As(p.ID), `select app_join_mails($1::uuid, '{m1}', $2::uuid[])`, doc, append([]model.ID{}, from...))
		return err
	}
	if err := errors.Join(join(anna, bill), join(anna, private), join(ben, bens)); err != nil {
		t.Fatal(err)
	}
	if err := join(ben, bill); !db.IsCode(err, "42501") {
		t.Errorf("Ben joins Anna's document to a mail: %v", err)
	}
	closed := func(p dbtest.Person, doc model.ID) bool {
		return query[bool](t, e.DB, e.As(p.ID), `select app_mail_closed($1::uuid)`, doc)
	}
	e.Exec(`update documents set ai_policy = 'none' where id = $1`, private)
	if !closed(anna, bill) || closed(ben, bens) || closed(ben, bill) {
		t.Errorf("Anna's: %v, Ben's: %v, Anna's for Ben: %v", closed(anna, bill), closed(ben, bens), closed(ben, bill))
	}
	if got := query[[]model.ID](t, e.DB, e.As(anna.ID), `select app_closed_mails()`); len(got) != 1 || got[0] != bill {
		t.Errorf("Anna's list: %v", got)
	}
	// The mail stays the same one after a handover.
	e.Exec(`update documents set tenant_id = $1 where id = $2`, ben.Tenant, private)
	if !closed(anna, bill) || closed(ben, bens) {
		t.Errorf("after the handover: %v, %v", closed(anna, bill), closed(ben, bens))
	}
	denied(t, e, e.As(anna.ID), "read the list", `select * from document_mails`)
}

// Whoever stores the vectors of a mail and whoever closes it at this moment.
func TestClosingAMailRacesWithItsVectors(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna := e.User("Anna")
	bill, private := e.Document(anna.Tenant, "Rechnung"), e.Document(anna.Tenant, "Befund")
	e.Exec(`insert into document_mails (archive, mail, document_id) values ($1, 'key:m', $2), ($1, 'key:m', $3)`, anna.Tenant, bill, private)
	e.Exec(`insert into chunks (tenant_id, document_id, idx, page_from, page_to, text, owner_only) select $2, $1, n, 1, 1, 'x', n < 5 from generate_series(0, 9) n`, bill, anna.Tenant)
	vector := `update chunks set embedding = array_fill(0.1, array[1024])::vector, embed_model = 'm' where document_id = $1 and (not owner_only or not app_mail_closed($1::uuid))`
	for range 25 {
		e.Exec(`update documents set ai_policy = 'standard' where id = $1`, private)
		var wg sync.WaitGroup
		wg.Go(func() {
			if err := e.DB.Tx(e.AsTenant(anna.Tenant), func(ctx context.Context, tx pgx.Tx) error {
				for _, sql := range []string{`select 1 from documents where id = $1 for update`, `select app_lock_mails($1::uuid, true)`, vector} {
					if _, err := tx.Exec(ctx, sql, bill); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Error(err)
			}
		})
		wg.Go(func() {
			if _, err := inTx(e.DB, e.As(anna.ID), `update documents set ai_policy = 'none' where id = $1`, private); err != nil {
				t.Error(err)
			}
		})
		wg.Wait()
		if got := dbtest.Get[string](e, `select count(*) filter (where owner_only) || ' ' || count(*) filter (where not owner_only) from chunks where embedding is not null`); got != "0 5" {
			t.Fatalf("vectors of the mail and of the document: %s", got)
		}
	}
	// A worker that does not look is refused. If it got nothing without an error,
	// it would ask the AI for the same vectors again and again.
	e.Exec(`update documents set ai_policy = 'none' where id = $1`, private)
	if _, err := inTx(e.DB, e.AsTenant(anna.Tenant), `update chunks set embedding = array_fill(0.1, array[1024])::vector where document_id = $1 and owner_only`, bill); err == nil {
		t.Error("a vector for a closed mail vanishes without an error")
	}
	// One that comes later closes the mail as well.
	third := e.Document(anna.Tenant, "Noch einer")
	e.Exec(`update documents set ai_policy = 'standard' where id = $1`, private)
	e.Exec(vector, bill)
	e.Exec(`update documents set ai_policy = 'none' where id = $1`, third)
	if n := dbtest.Get[int](e, `select count(*) from chunks where embedding is not null`); n != 10 {
		t.Fatalf("%d vectors", n)
	}
	e.Exec(`insert into document_mails (archive, mail, document_id) values ($1, 'key:m', $2)`, anna.Tenant, third)
	if n := dbtest.Get[int](e, `select count(*) from chunks where embedding is not null`); n != 5 {
		t.Errorf("%d vectors after a private one has come", n)
	}
}

// The indexes of these functions span all archives. Without the documents to look
// in, the time they take tells how much of something others have.
func TestTextSearchNamesItsDocuments(t *testing.T) {
	t.Parallel()
	calls := 0
	call := regexp.MustCompile(`app_(?:trgm|fts)_\w+\(`)
	if err := filepath.WalkDir("..", func(path string, _ fs.DirEntry, err error) error {
		if err != nil || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		source, err := os.ReadFile(path)
		for _, at := range call.FindAllIndex(source, -1) {
			calls++
			arguments, depth := 1, 0
			for _, c := range source[at[1]:] {
				if c == '(' {
					depth++
				} else if c == ')' {
					depth--
				} else if c == ',' && depth == 0 {
					arguments++
				}
				if depth < 0 {
					break
				}
			}
			if arguments < 3 {
				t.Errorf("%s: %s...) does not say in which documents", path, source[at[0]:at[1]])
			}
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if calls < 5 {
		t.Errorf("only %d calls found", calls)
	}
}
