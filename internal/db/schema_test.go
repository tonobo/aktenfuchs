package db_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/db"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
)

const sha = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

func inTx(d *db.DB, ctx context.Context, sql string, args ...any) (affected int64, err error) {
	err = d.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, sql, args...)
		affected = tag.RowsAffected()
		return err
	})
	return affected, err
}

func query[T any](t *testing.T, d *db.DB, ctx context.Context, sql string, args ...any) (v T) {
	t.Helper()
	if err := d.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error { return tx.QueryRow(ctx, sql, args...).Scan(&v) }); err != nil {
		t.Fatalf("%v\n%s", err, sql)
	}
	return v
}

func sees(t *testing.T, e *dbtest.Env, ctx context.Context, doc model.ID) bool {
	t.Helper()
	return query[int](t, e.DB, ctx, `select count(*) from documents where id = $1`, doc) == 1
}

func wantCode(t *testing.T, err error, codes ...string) {
	t.Helper()
	if !db.IsCode(err, codes...) {
		t.Errorf("err = %v, want SQLSTATE %v", err, codes)
	}
}

func TestSchemaRules(t *testing.T) {
	t.Parallel()
	dbtest.CheckSchema(dbtest.NewEnv(t))
}

// seedEverything gives Anna at least one row in every table.
func seedEverything(e *dbtest.Env) (anna dbtest.Person, doc model.ID) {
	anna = e.User("Anna")
	carl := e.Tenant("person", "Carl")
	e.Member(carl, anna.ID, "admin", "active")
	doc = e.Document(anna.Tenant, "Stromrechnung")
	tag := e.Tag(anna.Tenant, "typ:rechnung")
	msg, chat, export := model.NewID(), model.NewID(), model.NewID()
	a, u := anna.Tenant, anna.ID
	for _, s := range []struct {
		sql  string
		args []any
	}{
		{`insert into document_tags (tenant_id, document_id, tag_id) values ($1, $2, $3)`, []any{a, doc, tag}},
		{`insert into document_categories select tenant_id, $2::uuid, id from categories where tenant_id = $1 limit 1`, []any{a, doc}},
		{`update documents set correspondent_name = 'Stadtwerke' where id = $1`, []any{doc}},
		{`insert into blobs (tenant_id, sha256, size) values ($1, $2, 1)`, []any{a, sha}},
		{`insert into blob_chunks values ($1, $2, 0, '\x00')`, []any{a, sha}},
		{`insert into document_files (tenant_id, document_id, role, sha256, mime, size) values ($1, $2, 'original', $3, 'application/pdf', 1)`, []any{a, doc, sha}},
		{`insert into document_origins (document_id, source_kind) values ($1, 'upload')`, []any{doc}},
		{`insert into document_suggestions (document_id, kind) values ($1, 'auto_file_skipped')`, []any{doc}},
		{`insert into pages values ($1, 1, 'Strom 89,90 EUR', 'pdf_text')`, []any{doc}},
		{`insert into chunks (tenant_id, document_id, idx, text) values ($1, $2, 0, 'Strom 89,90 EUR')`, []any{a, doc}},
		{`insert into facts (document_id, key, type, value, source) values ($1, 'gross', 'money', '89.90', 'ai')`, []any{doc}},
		{`insert into links (document_id, kind, url) values ($1, 'url', 'https://example.org')`, []any{doc}},
		{`insert into shares (owner_tenant, document_id, target_tenant) values ($1, $2, $3)`, []any{a, doc, carl}},
		{`insert into handovers (document_id, title, from_tenant, to_tenant) values ($1, 'Stromrechnung', $2, $3)`, []any{doc, a, carl}},
		{`insert into jobs (kind, tenant_id, document_id) values ('process', $1, $2)`, []any{a, doc}},
		{`insert into periodic (name) values ('sweep')`, nil},
		{`insert into events (type, tenant_id, audience) values ('document', $1, array[$1::uuid])`, []any{a}},
		{`insert into audit_log (tenant_id, action) values ($1, 'created')`, []any{a}},
		{`insert into chats (id, user_id) values ($1, $2)`, []any{chat, u}},
		{`insert into chat_messages (id, chat_id, role) values ($1, $2, 'assistant')`, []any{msg, chat}},
		{`insert into chat_actions (chat_id, message_id, kind, summary) values ($1, $2, 'create_reminder', 'x')`, []any{chat, msg}},
		{`insert into deadlines (tenant_id, document_id, kind, derived, date) values ($1, $2, 'due', true, '2026-01-31')`, []any{a, doc}},
		{`insert into push_subscriptions (user_id, endpoint, p256dh, auth) values ($1, 'https://push.example.org', '', '')`, []any{u}},
		{`insert into dismissed_tips (user_id, key) values ($1, 'tip')`, []any{u}},
		{`insert into pdf_passwords (tenant_id, label, secret) values ($1, 'x', '\x00')`, []any{a}},
		{`insert into webhooks (tenant_id, url, secret) values ($1, 'https://hook.example.org', '\x00')`, []any{a}},
		{`insert into integrations (tenant_id, kind) values ($1, 'firefly')`, []any{a}},
		{`insert into api_tokens (user_id, name, token_hash) values ($1, 'x', 'h')`, []any{u}},
		{`insert into calendar_tokens (user_id, token_hash, secret) values ($1, 'h', '\x00')`, []any{u}},
		{`insert into exports (id, tenant_id, format) values ($1, $2, 'tar')`, []any{export, a}},
		{`insert into export_volumes (tenant_id, export_id, n, filename, size) values ($1, $2, 1, 'x.tar', 1)`, []any{a, export}},
		{`insert into ai_usage (tenant_id, provider, model, operation) values ($1, 'p', 'm', 'chat')`, []any{a}},
		{`insert into mail_seen (tenant_id, channel_id, mail_key) select tenant_id, id, 'k' from channels where tenant_id = $1`, []any{a}},
		{`insert into user_passwords (user_id, hash) values ($1, 'h')`, []any{u}},
		{`insert into user_identities (issuer, subject, user_id) values ('i', 's', $1)`, []any{u}},
		{`insert into sessions (token_hash, user_id, expires_at) values ('h', $1, now())`, []any{u}},
		{`insert into login_attempts (key) values ('k')`, nil},
		{`insert into oauth_clients (client_id, document, name, redirect_uris) values ('c', false, 'x', array['https://app.example.org'])`, nil},
		{`insert into oauth_grants (user_id, client_id, app_name, app_host, resource, redirect_uri, code_hash, code_challenge, code_expires_at)
			values ($1, 'c', 'x', 'app.example.org', 'r', 'https://app.example.org', 'h', 'x', now())`, []any{u}},
		{`insert into blob_checks (tenant_id, sha256, ok) values ($1, $2, true)`, []any{a, sha}},
		{`insert into chat_turns (chat_id, user_id, expires_at) values ($1, $2, now() + interval '1 hour')`, []any{chat, u}},
		{`insert into document_ingest (document_id) values ($1)`, []any{doc}},
		{`insert into firefly_suggestions (tenant_id, document_id, transaction_id, title, amount, currency, date, confidence)
			values ($1, $2, '1', 'x', 1, 'EUR', '2026-01-31', 0.5)`, []any{a, doc}},
		{`insert into import_items (tenant_id, source, external_id, sha256) values ($1, 'paperless', '1', $2)`, []any{a, sha}},
		{`insert into ingest_mails (tenant_id, mail_key, document_id) values ($1, $2, $3)`, []any{a, sha, doc}},
		{`insert into mail_clients (issuer, redirect_uri, client) values ('https://mail.example.org', 'r', '\x00')`, nil},
		{`insert into mail_signins (user_id, token) values ($1, '\x00')`, []any{u}},
		{`insert into mailbox_logins (user_id, kind, config, secret, expires_at) values ($1, 'imap', '{}', '\x00', now() + interval '1 hour')`, []any{u}},
		{`insert into search_usage (user_id, at) values ($1, array[now()])`, []any{u}},
		{`insert into mailbox_mails (tenant_id, channel_id, mail_key, uid, sent_at, sign) select tenant_id, id, 'k', 1, now(), 'likely' from channels where tenant_id = $1`, []any{a}},
		{`insert into mailbox_senders (tenant_id, channel_id, sender, kind) select tenant_id, id, 'post@example.org', 'mixed' from channels where tenant_id = $1`, []any{a}},
		{`insert into mailbox_rules (tenant_id, channel_id, sender, action) select tenant_id, id, 'post@example.org', 'never' from channels where tenant_id = $1`, []any{a}},
		{`insert into stack_proposals (tenant_id, documents) values ($1, array[$2, gen_random_uuid()])`, []any{a, doc}},
		{`insert into stack_refusals (refusal, document_id, size) values (gen_random_uuid(), $1, 2)`, []any{doc}},
		{`insert into document_prints values ($1, 1, '{1}', '{2}')`, []any{doc}},
		{`insert into duplicate_proposals (tenant_id, documents) values ($1, array[$2, 'ffffffff-ffff-ffff-ffff-ffffffffffff'::uuid])`, []any{a, doc}},
		{`insert into duplicate_refusals (refusal, document_id) values (gen_random_uuid(), $1)`, []any{doc}},
		{`insert into duplicate_gifts (copy_id, main_id, gifts) values ($1, $1, '{}')`, []any{doc}},
		{`insert into oauth_tokens (token_hash, grant_id, kind, expires_at) select 'h', id, 'access', now() from oauth_grants`, nil},
	} {
		e.Exec(s.sql, s.args...)
	}
	return anna, doc
}

func TestStrangersAndMissingContextSeeNothing(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna, doc := seedEverything(e)
	if !sees(t, e, e.As(anna.ID), doc) {
		t.Fatal("the owner does not see the document, so this test proves nothing")
	}

	if empty := dbtest.CheckIsolation(e); len(empty) > 0 {
		t.Errorf("these have no rows, so nobody has checked who sees them. Add some to seedEverything: %v", empty)
	}

	conn, err := pgx.Connect(t.Context(), e.DSN)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	if _, err := conn.Exec(t.Context(), `select count(*) from documents`); !db.IsCode(err, "42501") {
		t.Errorf("a statement outside Tx must fail, got %v", err)
	}
}

func TestSystemRolesAreNarrow(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	seedEverything(e)
	may := map[db.SystemRole][]string{
		db.Jobs:    {"jobs", "periodic"},
		db.Ingress: {"channels"},
		db.Auth: {"users", "user_passwords", "user_identities", "sessions", "login_attempts", "tenants",
			"memberships", "api_tokens", "calendar_tokens", "oauth_clients", "oauth_grants", "oauth_tokens"},
		db.Events: {"events"},
		db.Metrics: {"metrics_jobs", "metrics_documents", "metrics_blobs", "metrics_backup", "metrics_channel_states", "metrics_library", "metrics_files",
			"metrics_connections", "metrics_counts", "metrics_user_archive", "metrics_ai_usage",
			"metrics_mcp_connections"},
	}
	e.Exec(`insert into backup_targets (name, config, secret) values ('x', '{}', '')`)
	for role, tables := range may {
		for _, table := range tables {
			var n int
			err := e.DB.System(t.Context(), role, func(ctx context.Context, tx pgx.Tx) error {
				return tx.QueryRow(ctx, `select count(*) from `+table).Scan(&n)
			})
			if err != nil || n == 0 {
				t.Errorf("%s on %s: %d rows, err %v", role, table, n, err)
			}
		}
		for _, table := range []string{"documents", "pages", "blob_chunks", "chat_messages", "ai_usage", "audit_log"} {
			err := e.DB.System(t.Context(), role, func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `select count(*) from `+table)
				return err
			})
			if !db.IsCode(err, "42501") {
				t.Errorf("%s may read %s", role, table)
			}
		}
	}
}

func TestDocumentShare(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	doc := e.Document(anna.Tenant, "Mietvertrag")
	e.Exec(`insert into pages values ($1, 1, 'text', 'pdf_text')`, doc)
	e.Exec(`insert into blobs (tenant_id, sha256, size) values ($1, $2, 0)`, anna.Tenant, sha)
	e.Exec(`insert into document_files (tenant_id, document_id, role, sha256, mime, size) values ($1, $2, 'original', $3, 'x', 0)`, anna.Tenant, doc, sha)

	if sees(t, e, e.As(ben.ID), doc) {
		t.Fatal("visible before sharing")
	}
	share := model.NewID()
	if _, err := inTx(e.DB, e.As(anna.ID), `insert into shares (id, owner_tenant, document_id, target_tenant) values ($1, $2, $3, $4)`,
		share, anna.Tenant, doc, ben.Tenant); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"documents", "pages", "document_files", "blobs", "shares"} {
		if n := query[int](t, e.DB, e.As(ben.ID), `select count(*) from `+table); n != 1 {
			t.Errorf("the recipient sees %d rows of %s, want 1", n, table)
		}
	}
	e.Exec(`update documents set status = 'trashed' where id = $1`, doc)
	if sees(t, e, e.As(ben.ID), doc) {
		t.Error("the recipient sees the owner's trash")
	}
	e.Exec(`update documents set status = 'filed' where id = $1`, doc)
	if _, err := inTx(e.DB, e.As(anna.ID), `update shares set revoked_at = now() where id = $1`, share); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"documents", "pages", "document_files", "blobs"} {
		if n := query[int](t, e.DB, e.As(ben.ID), `select count(*) from `+table); n != 0 {
			t.Errorf("after revoking, %d rows of %s are visible", n, table)
		}
	}
}

func TestSharePermissionChanges(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	doc := e.Document(anna.Tenant, "Rechnung")
	share := e.ShareDocument(anna.Tenant, doc, ben.Tenant, "read")
	set := `update shares set permission = $1 where id = $2`
	denied(t, e, e.As(ben.ID), "the recipient changes the share", set, "edit", share)
	for permission, want := range map[string]int64{"edit": 1, "read": 0} {
		if n, err := inTx(e.DB, e.As(anna.ID), set, permission, share); err != nil || n != 1 {
			t.Fatalf("%d, %v", n, err)
		}
		if n, err := inTx(e.DB, e.As(ben.ID), `update documents set title = 'Neu' where id = $1`, doc); err != nil || n != want {
			t.Errorf("with %s: %d changed, err %v", permission, n, err)
		}
	}
}

func TestOnlyConfirmedTagsShare(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	tag := e.Tag(anna.Tenant, "haushalt")
	doc := e.Document(anna.Tenant, "Rechnung")
	e.Exec(`insert into shares (owner_tenant, tag_id, target_tenant) values ($1, $2, $3)`, anna.Tenant, tag, ben.Tenant)

	must := func(sql string, args ...any) {
		t.Helper()
		if _, err := inTx(e.DB, e.As(anna.ID), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	must(`insert into document_tags (tenant_id, document_id, tag_id, state, source) values ($1, $2, $3, 'suggested', 'ai')`, anna.Tenant, doc, tag)
	if sees(t, e, e.As(ben.ID), doc) {
		t.Fatal("a suggested tag shared the document")
	}
	must(`update document_tags set state = 'confirmed' where document_id = $1`, doc)
	if !sees(t, e, e.As(ben.ID), doc) {
		t.Fatal("the confirmed tag did not share the document")
	}
	if n := query[string](t, e.DB, e.As(ben.ID), `select name from tags where id = $1`, tag); n != "haushalt" {
		t.Errorf("the recipient does not see the owner's tag: %q", n)
	}
	must(`delete from document_tags where document_id = $1`, doc)
	if sees(t, e, e.As(ben.ID), doc) {
		t.Fatal("visible after removing the tag")
	}
	// Existing documents join when the share comes later, and leave with the tag.
	must(`insert into document_tags (tenant_id, document_id, tag_id) values ($1, $2, $3)`, anna.Tenant, doc, tag)
	must(`delete from tags where id = $1`, tag)
	if sees(t, e, e.As(ben.ID), doc) {
		t.Fatal("visible after deleting the tag")
	}
}

// Filing marks what it confirms, so that unfile reverts exactly that.
func TestUnfileRevertsOnlyWhatFilingConfirmed(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	shared, own := e.Tag(anna.Tenant, "haushalt"), e.Tag(anna.Tenant, "steuer")
	doc := e.Document(anna.Tenant, "Rechnung")
	e.Exec(`insert into shares (owner_tenant, tag_id, target_tenant) values ($1, $2, $3)`, anna.Tenant, shared, ben.Tenant)
	e.Exec(`insert into document_tags (tenant_id, document_id, tag_id, state, source) values ($1, $2, $3, 'suggested', 'ai'), ($1, $2, $4, 'confirmed', 'user')`,
		anna.Tenant, doc, shared, own)
	must := func(sql string) {
		t.Helper()
		if _, err := inTx(e.DB, e.As(anna.ID), sql, doc); err != nil {
			t.Fatal(err)
		}
	}
	must(`update document_tags set state = 'confirmed', confirmed_by_filing = true where document_id = $1 and state = 'suggested'`)
	if !sees(t, e, e.As(ben.ID), doc) {
		t.Fatal("filing did not share the document")
	}
	must(`update document_tags set state = 'suggested', confirmed_by_filing = false where document_id = $1 and confirmed_by_filing`)
	if sees(t, e, e.As(ben.ID), doc) {
		t.Error("still shared after unfile")
	}
	if got := query[string](t, e.DB, e.As(anna.ID), `select string_agg(state, ',' order by state) from document_tags where document_id = $1`, doc); got != "confirmed,suggested" {
		t.Errorf("states = %s", got)
	}
}

func TestOverlayTagsNeverShare(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna, ben, cleo := e.User("Anna"), e.User("Ben"), e.User("Cleo")
	doc := e.Document(anna.Tenant, "Rechnung")
	e.ShareDocument(anna.Tenant, doc, ben.Tenant, "edit")
	tag := e.Tag(ben.Tenant, "steuer")
	e.Exec(`insert into shares (owner_tenant, tag_id, target_tenant) values ($1, $2, $3)`, ben.Tenant, tag, cleo.Tenant)
	if _, err := inTx(e.DB, e.As(ben.ID), `insert into document_tags (tenant_id, document_id, tag_id) values ($1, $2, $3)`, ben.Tenant, doc, tag); err != nil {
		t.Fatal(err)
	}
	if sees(t, e, e.As(cleo.ID), doc) {
		t.Error("a recipient passed the document on with their own tag")
	}
	if n := query[int](t, e.DB, e.As(anna.ID), `select count(*) from document_tags`); n != 0 {
		t.Error("the owner sees the recipient's tag")
	}
	if n := query[int](t, e.DB, e.As(ben.ID), `select count(*) from document_tags`); n != 1 {
		t.Error("the recipient does not see their own tag")
	}
	_, err := inTx(e.DB, e.As(ben.ID), `insert into shares (owner_tenant, document_id, target_tenant) values ($1, $2, $3)`, ben.Tenant, doc, cleo.Tenant)
	wantCode(t, err, "42501")
}

func TestChannelAndVirtualTenantShare(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna, ben, cleo := e.User("Anna"), e.User("Ben"), e.User("Cleo")
	parents := e.Tenant("virtual", "Eltern")
	e.Member(parents, anna.ID, "admin", "active")
	e.Member(parents, ben.ID, "viewer", "active")
	e.Member(parents, cleo.ID, "viewer", "pending")
	channel := dbtest.Get[model.ID](e, `select id from channels where tenant_id = $1`, anna.Tenant)
	if _, err := inTx(e.DB, e.As(anna.ID), `insert into shares (owner_tenant, channel_id, target_tenant) values ($1, $2, $3)`,
		anna.Tenant, channel, parents); err != nil {
		t.Fatal(err)
	}
	doc := model.NewID()
	if _, err := inTx(e.DB, e.As(anna.ID), `insert into documents (id, tenant_id, channel_id, title) values ($1, $2, $3, 'Brief')`,
		doc, anna.Tenant, channel); err != nil {
		t.Fatal(err)
	}
	if !sees(t, e, e.As(ben.ID), doc) {
		t.Error("an active member does not see the document")
	}
	if sees(t, e, e.As(cleo.ID), doc) {
		t.Error("a pending member sees the document")
	}
	if _, err := inTx(e.DB, e.As(cleo.ID), `update memberships set state = 'active' where user_id = $1 and tenant_id = $2`, cleo.ID, parents); err != nil {
		t.Fatal(err)
	}
	if !sees(t, e, e.As(cleo.ID), doc) {
		t.Error("an accepted member does not see the document")
	}
	if _, err := inTx(e.DB, e.As(ben.ID), `delete from memberships where user_id = $1 and tenant_id = $2`, ben.ID, parents); err != nil {
		t.Fatal(err)
	}
	if sees(t, e, e.As(ben.ID), doc) {
		t.Error("a former member still sees the document")
	}
	e.Exec(`update documents set channel_id = null where id = $1`, doc)
	if sees(t, e, e.As(cleo.ID), doc) {
		t.Error("visible after leaving the channel")
	}
}

func TestEditGrantee(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	doc := e.Document(anna.Tenant, "Rechnung")
	share := e.ShareDocument(anna.Tenant, doc, ben.Tenant, "edit")
	ctx := e.As(ben.ID)

	if _, err := inTx(e.DB, ctx, `update documents set title = 'Neu', doc_date = '2025-01-31', correspondent_name = 'Stadtwerke' where id = $1`, doc); err != nil {
		t.Fatal(err)
	}
	if id := dbtest.Get[model.ID](e, `select d.correspondent_id from documents d join correspondents c on c.id = d.correspondent_id
		and c.tenant_id = d.tenant_id and c.name = 'Stadtwerke' where d.id = $1`, doc); id == "" {
		t.Error("the correspondent was not created in the owner's tenant")
	}
	if n := query[int](t, e.DB, ctx, `select count(*) from correspondents`); n != 0 {
		t.Error("the recipient sees the owner's correspondents")
	}
	if _, err := inTx(e.DB, ctx, `insert into facts (document_id, key, type, value, source) values ($1, 'gross', 'money', '10.00', 'user')`, doc); err != nil {
		t.Errorf("facts: %v", err)
	}
	for _, set := range []string{
		`tenant_id = '` + string(ben.Tenant) + `'`, `ai_policy = 'none'`, `channel_id = gen_random_uuid()`, `status = 'trashed'`,
		`category_id = gen_random_uuid()`, `original_sha256 = repeat('0', 64)`,
	} {
		_, err := inTx(e.DB, ctx, `update documents set `+set+` where id = $1`, doc)
		wantCode(t, err, "42501")
	}
	if n, err := inTx(e.DB, ctx, `delete from documents where id = $1`, doc); err != nil || n != 0 {
		t.Errorf("deleted %d, err %v", n, err)
	}
	_, err := inTx(e.DB, ctx, `insert into pages values ($1, 1, 'x', 'import')`, doc)
	wantCode(t, err, "42501")

	e.Exec(`update shares set revoked_at = now() where id = $1`, share)
	e.ShareDocument(anna.Tenant, doc, ben.Tenant, "read")
	if n, err := inTx(e.DB, ctx, `update documents set title = 'x' where id = $1`, doc); err != nil || n != 0 {
		t.Errorf("a reader changed the title: %d, %v", n, err)
	}
}

func TestMoveDocument(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	shop := e.Tenant("business", "Laden")
	e.Member(shop, anna.ID, "editor", "active")
	doc := e.Document(anna.Tenant, "Rechnung")
	tag := e.Tag(anna.Tenant, "Büro")
	e.ShareDocument(anna.Tenant, doc, ben.Tenant, "read")
	e.Exec(`update documents set correspondent_name = 'Stadtwerke', category_id = (select id from categories where tenant_id = $1 and key = 'tax') where id = $2`, anna.Tenant, doc)
	e.Exec(`insert into document_tags (tenant_id, document_id, tag_id) values ($1, $2, $3)`, anna.Tenant, doc, tag)
	e.Exec(`insert into blobs (tenant_id, sha256, size) values ($1, $2, 1)`, anna.Tenant, sha)
	e.Exec(`insert into blob_chunks values ($1, $2, 0, '\x01')`, anna.Tenant, sha)
	e.Exec(`insert into document_files (tenant_id, document_id, role, sha256, mime, size) values ($1, $2, 'original', $3, 'x', 1)`, anna.Tenant, doc, sha)
	e.Exec(`insert into chunks (tenant_id, document_id, idx, text) values ($1, $2, 0, 'x')`, anna.Tenant, doc)

	e.Exec(`insert into links (document_id, kind, target_id, title, url) values ($1, 'firefly', '7', 'Firefly III · 2031-01-03 · 100.00 EUR', 'https://bank.example.org'), ($1, 'url', null, 'Portal', 'https://portal.example.org')`, doc)

	_, err := inTx(e.DB, e.As(anna.ID), `update documents set tenant_id = $1 where id = $2`, ben.Tenant, doc)
	wantCode(t, err, "42501") // no editor there
	// An edit grant to a group of one's own must not open the way.
	group := e.Tenant("virtual", "Eltern")
	e.Member(group, anna.ID, "admin", "active")
	e.ShareDocument(anna.Tenant, doc, group, "edit")
	for _, target := range []model.ID{ben.Tenant, group} {
		_, err = inTx(e.DB, e.As(anna.ID), `update documents set tenant_id = $1 where id = $2`, target, doc)
		wantCode(t, err, "42501", "23514")
	}
	if _, err := inTx(e.DB, e.As(anna.ID), `update documents set tenant_id = $1 where id = $2`, shop, doc); err != nil {
		t.Fatal(err)
	}
	if sees(t, e, e.As(ben.ID), doc) {
		t.Error("the old share survived the move")
	}
	if got := dbtest.Get[string](e, `select string_agg(kind, ',') from links where document_id = $1`, doc); got != "url" {
		t.Errorf("links after the move: %s, the bank's must not come along", got)
	}
	got := dbtest.Get[string](e, `select concat_ws('|', d.tenant_id = $2, c.tenant_id = $2, c.name, d.category_key, d.tag_names, ch.kind,
		(select count(*) from document_files f join blob_chunks b on b.tenant_id = $2 and b.sha256 = f.sha256 where f.document_id = d.id and f.tenant_id = $2),
		(select count(*) from chunks where document_id = d.id and tenant_id = $2),
		(select count(*) from document_tags dt join tags t on t.id = dt.tag_id where dt.document_id = d.id and t.tenant_id = $2))
		from documents d join correspondents c on c.id = d.correspondent_id join channels ch on ch.id = d.channel_id and ch.tenant_id = $2 where d.id = $1`, doc, shop)
	if want := "t|t|Stadtwerke|tax|Büro|upload|1|1|1"; got != want {
		t.Errorf("after the move: %s, want %s", got, want)
	}
}

func TestHandover(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	doc := e.Document(anna.Tenant, "Bens Zeugnis")
	id := model.NewID()
	offer := func(id model.ID) error {
		_, err := inTx(e.DB, e.As(anna.ID), `insert into handovers (id, document_id, title, from_tenant, to_tenant) values ($1, $2, 'Bens Zeugnis', $3, $4)`,
			id, doc, anna.Tenant, ben.Tenant)
		return err
	}
	if err := offer(id); err != nil {
		t.Fatal(err)
	}
	if sees(t, e, e.As(ben.ID), doc) {
		t.Error("visible before accepting")
	}
	_, err := inTx(e.DB, e.As(anna.ID), `select app_accept_handover($1)`, id)
	wantCode(t, err, "P0002") // the owner cannot accept for the recipient
	if _, err := inTx(e.DB, e.As(ben.ID), `update handovers set state = 'declined' where id = $1`, id); err != nil {
		t.Fatal(err)
	}
	id = model.NewID()
	if err := offer(id); err != nil {
		t.Fatal(err)
	}
	if _, err := inTx(e.DB, e.As(ben.ID), `select app_accept_handover($1)`, id); err != nil {
		t.Fatal(err)
	}
	if !sees(t, e, e.As(ben.ID), doc) || sees(t, e, e.As(anna.ID), doc) {
		t.Error("the document did not change hands")
	}
}

func TestVirtualTenantsOwnNothing(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	virtual := e.Tenant("virtual", "Familie")
	ctx := e.AsTenant(virtual)
	for _, sql := range []string{
		`insert into documents (tenant_id) values ($1)`,
		`insert into channels (tenant_id, kind, name) values ($1, 'smtp', 'x')`,
		`insert into tags (tenant_id, name) values ($1, 'x')`,
	} {
		_, err := inTx(e.DB, ctx, sql, virtual)
		wantCode(t, err, "23514")
	}
}

func TestMembershipRules(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	add := `insert into memberships (tenant_id, user_id, role, state) values ($1, $2, $3, 'active')`

	_, err := inTx(e.DB, e.As(anna.ID), add, anna.Tenant, ben.ID, "viewer")
	wantCode(t, err, "42501") // nobody else gets into a person's tenant
	_, err = inTx(e.DB, e.As(anna.ID), `delete from memberships where tenant_id = $1`, anna.Tenant)
	wantCode(t, err, "42501")

	virtual := query[model.ID](t, e.DB, e.As(anna.ID), `select app_create_tenant('virtual', 'Eltern', '', array[$1::uuid])`, ben.ID)
	state := func(u model.ID) string {
		return dbtest.Get[string](e, `select role || ' ' || state from memberships where tenant_id = $1 and user_id = $2`, virtual, u)
	}
	if a, b := state(anna.ID), state(ben.ID); a != "admin active" || b != "admin pending" {
		t.Errorf("creator %s, invited %s", a, b)
	}
	// An admin cannot accept for somebody else, and the last admin stays.
	_, err = inTx(e.DB, e.As(anna.ID), `update memberships set state = 'active' where tenant_id = $1 and user_id = $2`, virtual, ben.ID)
	wantCode(t, err, "42501")
	_, err = inTx(e.DB, e.As(anna.ID), `delete from memberships where tenant_id = $1 and user_id = $2`, virtual, anna.ID)
	wantCode(t, err, "23514")
	if n := query[int](t, e.DB, e.As(ben.ID), `select count(*) from tenants where id = $1`, virtual); n != 1 {
		t.Error("the invited user does not see the invitation")
	}
	cleo := e.User("Cleo")
	if _, err := inTx(e.DB, e.As(anna.ID), add, virtual, cleo.ID, "viewer"); err != nil {
		t.Fatal(err)
	}
	if s := state(cleo.ID); s != "viewer pending" {
		t.Errorf("added member is %s, want an invitation", s)
	}
	_, err = inTx(e.DB, e.As(cleo.ID), `update memberships set state = 'active', role = 'admin' where user_id = $1 and tenant_id = $2`, cleo.ID, virtual)
	wantCode(t, err, "42501")

	child := query[model.ID](t, e.DB, e.As(anna.ID), `select app_create_tenant('person', 'Carl', '', array[$1::uuid, $2::uuid])`, anna.ID, ben.ID)
	if a, err := e.DB.Actor(t.Context(), ben.ID); err != nil || a.CanRead(child) {
		t.Errorf("the second parent was not asked: %+v %v", a, err)
	}
	if _, err := inTx(e.DB, e.As(ben.ID), `update memberships set state = 'active' where tenant_id = $1 and user_id = $2`, child, ben.ID); err != nil {
		t.Fatal(err)
	}
	if a, err := e.DB.Actor(t.Context(), ben.ID); err != nil || !a.CanAdmin(child) {
		t.Errorf("the second parent does not manage the child: %+v %v", a, err)
	}
	if _, err := inTx(e.DB, e.As(anna.ID), `delete from tenants where id = $1`, virtual); err != nil {
		t.Errorf("delete the group: %v", err)
	}
}

func TestNoAIDropsEmbeddings(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna := e.User("Anna")
	doc := e.Document(anna.Tenant, "Befund")
	ctx := e.As(anna.ID)
	vec := db.Vector(make([]float32, 1024))
	if _, err := inTx(e.DB, ctx, `insert into chunks (tenant_id, document_id, idx, text, embedding) values ($1, $2, 0, 'Die Häuser', $3::vector)`, anna.Tenant, doc, vec); err != nil {
		t.Fatal(err)
	}
	have := func() int { return dbtest.Get[int](e, `select count(embedding) from chunks`) }
	if have() != 1 {
		t.Fatal("no embedding stored")
	}
	if _, err := inTx(e.DB, ctx, `update documents set ai_policy = 'none' where id = $1`, doc); err != nil {
		t.Fatal(err)
	}
	if have() != 0 {
		t.Error("the embedding survived")
	}
	if _, err := inTx(e.DB, ctx, `update chunks set embedding = $1::vector`, vec); err != nil {
		t.Fatal(err)
	}
	if have() != 0 {
		t.Error("a late job stored an embedding for a document without AI")
	}
	// Stemming follows the language of the document.
	match := func(q string) bool {
		return dbtest.Get[bool](e, `select tsv @@ to_tsquery('simple', $1) from chunks`, q)
	}
	if !match("haus") || !match("häuser") {
		t.Error("german stem or exact word missing")
	}
	e.Exec(`update documents set lang = 'en' where id = $1`, doc)
	if match("haus") || !match("häuser") {
		t.Error("the search vector did not follow the language")
	}
}

// Revoking a share and tagging a document at the same time must not leave a
// grant behind, whichever commits first.
func TestRevokeRacesWithTagging(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	tag := e.Tag(anna.Tenant, "haushalt")
	doc := e.Document(anna.Tenant, "Rechnung")
	e.Exec(`insert into shares (owner_tenant, tag_id, target_tenant) values ($1, $2, $3)`, anna.Tenant, tag, ben.Tenant)

	tagged, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		done <- e.DB.Tx(e.AsTenant(anna.Tenant), func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `insert into document_tags (tenant_id, document_id, tag_id) values ($1, $2, $3)`, anna.Tenant, doc, tag)
			close(tagged)
			<-release
			return err
		})
	}()
	<-tagged
	revoked := make(chan error, 1)
	go func() {
		_, err := inTx(e.DB, e.AsTenant(anna.Tenant), `update shares set revoked_at = now() where owner_tenant = $1`, anna.Tenant)
		revoked <- err
	}()
	time.Sleep(100 * time.Millisecond) // let the revocation run into the lock
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := <-revoked; err != nil {
		t.Fatal(err)
	}
	if n := dbtest.Get[int](e, `select count(*) from document_grants`); n != 0 {
		t.Errorf("%d stale grants", n)
	}
}

func TestPushTargets(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna, ben, cleo := e.User("Anna"), e.User("Ben"), e.User("Cleo")
	for _, p := range []dbtest.Person{anna, ben, cleo} {
		e.Exec(`insert into push_subscriptions (user_id, endpoint, p256dh, auth) values ($1, $2, '', '')`, p.ID, "https://push.example.org/"+p.Email)
	}
	count := func(ctx context.Context, user, tenant model.ID) int {
		return query[int](t, e.DB, ctx, `select count(*) from app_push_targets($1::uuid, $2::uuid)`, user, tenant)
	}
	job := e.AsTenant(anna.Tenant)
	if n := count(job, "", anna.Tenant); n != 1 {
		t.Errorf("own members: %d", n)
	}
	if n := count(job, ben.ID, "") + count(job, "", ben.Tenant); n != 0 {
		t.Errorf("strangers: %d", n)
	}
	e.ShareDocument(anna.Tenant, e.Document(anna.Tenant, "Brief"), ben.Tenant, "read")
	if a, b := count(job, ben.ID, ""), count(job, "", ben.Tenant); a != 1 || b != 1 {
		t.Errorf("after sharing: %d, %d", a, b)
	}
	group := e.Tenant("virtual", "Eltern")
	e.Member(group, cleo.ID, "viewer", "pending")
	if a, b := count(e.AsTenant(group), cleo.ID, ""), count(e.AsTenant(group), "", group); a != 1 || b != 0 {
		t.Errorf("invited: %d, as member: %d", a, b)
	}
	if n := count(e.As(anna.ID), "", anna.Tenant); n != 0 {
		t.Errorf("a person sees %d devices", n)
	}
}

func TestOrphanBlobs(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna := e.User("Anna")
	e.Exec(`insert into blobs (tenant_id, sha256, size, touched_at) values ($1, $2, 0, now() - interval '2 days'), ($1, $3, 0, now())`,
		anna.Tenant, sha, strings.Repeat("0", 64))
	if n := query[int](t, e.DB, e.As(anna.ID), `select app_delete_orphan_blobs($1, '1 day')`, anna.Tenant); n != 1 {
		t.Errorf("deleted %d, want only the old one", n)
	}
	_, err := inTx(e.DB, e.As(e.User("Ben").ID), `select app_delete_orphan_blobs($1, '1 day')`, anna.Tenant)
	wantCode(t, err, "42501")
}
