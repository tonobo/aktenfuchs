package backup

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"io"
	"math/rand/v2"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/backup/format"
	"aktenfuchs/internal/backup/keys"
	"aktenfuchs/internal/backup/reader"
	"aktenfuchs/internal/backup/s3"
	"aktenfuchs/internal/backup/s3/s3test"
	"aktenfuchs/internal/backup/target"
	"aktenfuchs/internal/blob"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/export"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/tenancy"
	"aktenfuchs/migrations"
)

// world is an installation with some tenants and a target.
type world struct {
	*apptest.Server
	t         *testing.T
	s         *service
	store     *s3test.Server
	target    Target
	keys      []NewKey
	anna, ben dbtest.Person
	firm      model.ID
	docs      map[string]model.ID

	mu    sync.Mutex
	clock time.Time
}

func (w *world) now() time.Time { w.mu.Lock(); defer w.mu.Unlock(); return w.clock }

// later moves the clock of the server and of the target.
func (w *world) later(d time.Duration) { w.mu.Lock(); defer w.mu.Unlock(); w.clock = w.clock.Add(d) }

func newWorld(t *testing.T) *world { t.Helper(); return newWorldWith(t, false) }

// newWorldWith adds the routes to the server; without them the test has none.
func newWorldWith(t *testing.T, routes bool) *world {
	t.Helper()
	w := &world{t: t, clock: time.Now().UTC().Truncate(time.Second), store: s3test.New(t), docs: map[string]model.ID{}}
	w.Server = apptest.New(t, apptest.Options{Modules: []func(*app.App) error{export.Register, func(a *app.App) error {
		if w.s = newService(a); routes {
			w.s.routes(a)
		}
		return nil
	}}})
	w.App.Config.AllowPrivateHooks = true
	w.s.now, w.s.loc = w.now, time.UTC
	w.s.partSize = 5 << 20 // the least that a store takes, for tests that are quick
	w.s.pause = time.Millisecond
	w.store.SetClock(w.now)
	w.fill()
	return w
}

// newReady is a world with two confirmed keys and a tested target.
func newReady(t *testing.T) *world {
	t.Helper()
	w := newWorld(t)
	w.setup()
	return w
}

func (w *world) must(err error) {
	w.t.Helper()
	if err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) setup() {
	w.t.Helper()
	ctx := w.t.Context()
	made, err := w.s.addKeys(ctx, addition{names: []string{"Tresor", "Vaultwarden"}})
	w.must(err)
	w.keys = made
	for _, k := range made {
		w.must(w.s.confirmKey(ctx, k.ID, k.Text))
	}
	in := defaults()
	in.Name, in.AccessKeyID, in.SecretAccessKey = "S3", s3test.AccessKey, s3test.Secret
	in.Place = Place{Endpoint: w.store.URL, Region: s3test.Region, Bucket: s3test.Bucket, Prefix: "fuchs", Private: true}
	w.target, err = w.s.addTarget(ctx, in)
	w.must(err)
}

func (w *world) run() error {
	w.t.Helper()
	t, err := w.s.target(w.t.Context(), w.target.ID)
	w.must(err)
	w.target = t
	err = w.s.backup(w.t.Context(), t, func(msg string, args ...any) { w.App.Log.Info(msg, args...) })
	w.target, _ = w.s.target(w.t.Context(), t.ID)
	return err
}

func random(seed, n int) []byte {
	b := make([]byte, n)
	_, _ = rand.NewChaCha8([32]byte{byte(seed), byte(seed >> 8)}).Read(b)
	return b
}

// file adds a file to a document as the pipeline does.
func (w *world) file(tenant, doc model.ID, role string, data []byte) string {
	w.t.Helper()
	var ref blob.Ref
	ctx := tenancy.With(w.t.Context(), tenancy.TenantActor(tenant))
	w.must(w.App.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) (err error) {
		if ref, err = w.App.Blobs.Put(ctx, tx, tenant, bytes.NewReader(data)); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `insert into document_files (tenant_id, document_id, role, sha256, mime, size, filename) values ($1, $2, $3, $4, 'application/pdf', $5, 'scan.pdf')`,
			tenant, doc, role, ref.SHA256, ref.Size)
		return err
	}))
	return ref.SHA256
}

func (w *world) doc(tenant model.ID, title string, data []byte) model.ID {
	w.t.Helper()
	id := w.Document(tenant, title)
	w.file(tenant, id, "original", data)
	w.docs[title] = id
	return id
}

const nasty = "Zeile 1\n\"Zeile\" 2,\\N;\r\n\tÄÖ 🦊 ''"

func (w *world) fill() {
	w.anna, w.ben, w.firm = w.User("Anna"), w.User("Ben"), w.Tenant("business", "Fuchs & Söhne")
	w.Member(w.firm, w.anna.ID, "admin", "active")
	a := w.doc(w.anna.Tenant, "Stromrechnung", random(1, 300_000))
	w.file(w.anna.Tenant, a, "archive", random(2, 200_000))
	w.file(w.anna.Tenant, a, "thumbnail", random(3, 3_000))
	w.doc(w.anna.Tenant, "Großer Scan", random(4, 21<<20))
	w.doc(w.ben.Tenant, "Die gleiche Rechnung", random(1, 300_000)) // both tenants have this file
	secret := w.doc(w.ben.Tenant, "Arztbrief", random(5, 1<<20))    // exactly one chunk
	w.doc(w.firm, nasty, random(6, 1<<20+1))
	trash := w.doc(w.firm, "Weg damit", random(7, 100))
	w.doc(w.firm, "Leer", nil)

	w.Exec(`update documents set ai_policy = 'none' where id = $1`, secret)
	w.Exec(`update documents set status = 'trashed', trashed_at = now() where id = $1`, trash)
	w.Exec(`update documents set correspondent_name = 'Stadtwerke Beispiel', doc_date = '2025-03-14' where id = $1`, a)
	w.ShareDocument(w.anna.Tenant, a, w.ben.Tenant, "read")
	parent, child := w.Tag(w.anna.Tenant, "haushalt"), w.Tag(w.anna.Tenant, "strom")
	w.Exec(`update tags set parent_id = $1 where id = $2`, child, parent) // an older row names a newer one
	w.Exec(`insert into document_tags (tenant_id, document_id, tag_id) values ($1, $2, $3)`, w.anna.Tenant, a, child)
	w.Exec(`insert into pages values ($1, 1, $2, 'pdf_text')`, a, nasty)
	w.Exec(`insert into chunks (tenant_id, document_id, idx, text, embedding) select $1, $2, g, 'Text ' || g, (select array_agg(sin(g * i))::vector from generate_series(1, 1024) i)
		from generate_series(0, 40) g`, w.anna.Tenant, a)
	w.Exec(`insert into facts (document_id, key, type, value, source) values ($1, 'gross', 'money', '89.90', 'ai')`, a)
	w.Exec(`insert into webhooks (tenant_id, url, secret) values ($1, 'https://hook.example.org', '\x00ff')`, w.anna.Tenant)
	w.Exec(`insert into channels (tenant_id, kind, name, config) values ($1, 'imap', 'Post', '{"host": "imap.example.org"}')`, w.anna.Tenant)
	for _, kind := range []string{"webhook", "process"} {
		w.Exec(`insert into jobs (kind, tenant_id, document_id) values ($1, $2, $3)`, kind, w.anna.Tenant, a)
	}
	w.Exec(`insert into sessions (token_hash, user_id, expires_at) values ('h', $1, now() + interval '1 day')`, w.anna.ID)
	w.Exec(`insert into oauth_clients (client_id, document, name, redirect_uris) values ('c', false, 'App', array['https://app.example.org'])`)
	w.Exec(`insert into oauth_grants (user_id, client_id, app_name, app_host, resource, redirect_uri, code_hash, code_challenge, code_expires_at, connected_at)
		values ($1, 'c', 'App', 'app.example.org', 'r', 'https://app.example.org', 'h', 'x', now(), now())`, w.anna.ID)
	w.Exec(`insert into oauth_tokens (token_hash, grant_id, kind, expires_at) select 'h', id, 'refresh', now() + interval '1 day' from oauth_grants`)
	w.Exec(`insert into user_passwords (user_id, hash) values ($1, 'h')`, w.anna.ID)
	w.Exec(`insert into events (type, tenant_id) values ('document', $1)`, w.anna.Tenant)
	w.Exec(`insert into chats (user_id, title) values ($1, '')`, w.anna.ID) // empty is not missing
	exp := model.NewID()
	w.Exec(`insert into blobs (tenant_id, sha256, size) values ($1, repeat('a', 64), 1)`, w.anna.Tenant)
	w.Exec(`insert into blob_chunks values ($1, repeat('a', 64), 0, '\x00')`, w.anna.Tenant)
	w.Exec(`insert into exports (id, tenant_id, format) values ($1, $2, 'zip')`, exp, w.anna.Tenant)
	w.Exec(`insert into export_volumes (tenant_id, export_id, n, filename, size, sha256) values ($1, $2, 1, 'x.zip', 1, repeat('a', 64))`, w.anna.Tenant, exp)
}

// fillRest gives every table a row that fill leaves empty, so that a round trip
// compares all of them.
func (w *world) fillRest() {
	w.t.Helper()
	a, u, doc := w.anna.Tenant, w.anna.ID, w.docs["Stromrechnung"]
	pages := []model.ID{w.doc(a, "Blatt eins", random(8, 100)), w.doc(a, "Blatt zwei", random(9, 100))} // older than what they are parts of
	w.Exec(`update documents set part_from = status, status = 'part', part_of = $1, part_no = array_position($2::uuid[], id) where id = any ($2::uuid[])`, w.doc(a, "Brief", random(10, 200)), pages)
	sha := `(select sha256 from document_files where document_id = '` + string(doc) + `' and role = 'original')`
	for _, s := range []struct {
		sql  string
		args []any
	}{
		{`insert into ai_accounts (user_id, kind, secret, cap) values ($1, 'hetzner', '\x0102', 5)`, []any{u}},
		{`insert into ai_tenants (tenant_id, own, account_id, others) select $1, true, id, true from ai_accounts`, []any{a}},
		{`insert into ai_reservations (payer_id, purpose, eur, expires_at) values ($1, 'chat', 0.5, now() + interval '1 hour')`, []any{u}},
		{`insert into ai_usage (tenant_id, provider, model, operation, cost) values ($1, 'p', 'm', 'chat', 1.23)`, []any{a}},
		{`insert into ai_user_caps (user_id, cap) values ($1, 3)`, []any{u}},
		{`update ai_settings set new_users_allowed = true, user_cap = 7, total_cap = 20, own_allowed = false`, nil},
		{`update access_settings set new_accounts = 'start'`, nil},
		{`update users set ai_allowed = true where id = $1`, []any{u}},
		{`insert into api_tokens (user_id, name, token_hash) values ($1, 'x', 'h')`, []any{u}},
		{`insert into audit_log (tenant_id, action) values ($1, 'created')`, []any{a}},
		{`insert into blob_checks (tenant_id, sha256, ok) select $1, ` + sha + `, true`, []any{a}},
		{`insert into calendar_tokens (user_id, token_hash, secret) values ($1, 'h', '\x00')`, []any{u}},
		{`insert into chat_messages (chat_id, role, content) select id, 'assistant', 'Hallo' from chats`, nil},
		{`insert into chat_actions (chat_id, message_id, kind, summary) select chat_id, id, 'create_reminder', 'x' from chat_messages`, nil},
		{`insert into chat_turns (chat_id, user_id, expires_at) select id, user_id, now() + interval '1 hour' from chats`, nil},
		{`insert into chat_turns (chat_id, user_id, expires_at) select id, user_id, now() + interval '1 hour' from chats`, nil},
		{`delete from chat_turns where ticket = (select max(ticket) from chat_turns)`, nil},
		{`insert into deadlines (tenant_id, document_id, kind, derived, date) values ($1, $2, 'due', true, '2026-01-31')`, []any{a, doc}},
		{`insert into dismissed_tips (user_id, key) values ($1, 'tip')`, []any{u}},
		{`insert into document_categories select tenant_id, $2::uuid, id from categories where tenant_id = $1 limit 1`, []any{a, doc}},
		{`insert into document_ingest (document_id, waits_for) values ($1, 'own_off') on conflict (document_id) do update set waits_for = 'own_off'`, []any{doc}},
		{`insert into document_origins (document_id, source_kind) values ($1, 'upload')`, []any{doc}},
		{`insert into document_suggestions (document_id, kind) values ($1, 'auto_file_skipped')`, []any{doc}},
		{`insert into firefly_suggestions (tenant_id, document_id, transaction_id, title, amount, currency, date, confidence) values ($1, $2, '1', 't', 1, 'EUR', '2026-01-01', 0.5)`, []any{a, doc}},
		{`insert into handovers (document_id, title, from_tenant, to_tenant) values ($1, 'Stromrechnung', $2, $3)`, []any{doc, a, w.ben.Tenant}},
		{`insert into import_items (tenant_id, source, external_id, sha256) values ($1, 'paperless', '1', repeat('b', 64))`, []any{a}},
		{`insert into ingest_mails (tenant_id, mail_key, document_id) values ($1, repeat('c', 64), $2)`, []any{a, doc}},
		{`insert into integrations (tenant_id, kind, config, secret) values ($1, 'firefly', '{"enabled": true}', '\x01')`, []any{a}},
		{`insert into links (document_id, kind, url) values ($1, 'url', 'https://example.org')`, []any{doc}},
		{`insert into mail_seen (tenant_id, channel_id, mail_key) select tenant_id, id, 'k' from channels where tenant_id = $1`, []any{a}},
		{`insert into mail_clients (issuer, redirect_uri, client) values ('https://mail.example.org', 'r', '\x00')`, nil},
		{`insert into mail_signins (user_id, token) values ($1, '\x00')`, []any{u}},
		{`insert into mailbox_logins (user_id, kind, config, secret, expires_at) values ($1, 'imap', '{}', '\x00', now() + interval '1 hour')`, []any{u}},
		{`insert into pdf_passwords (tenant_id, label, secret, sender) values ($1, 'Lohn', '\x00', '@example.org')`, []any{a}},
		{`update document_files set protection = 'password' where document_id = $1 and role = 'original'`, []any{doc}},
		{`insert into push_subscriptions (user_id, endpoint, p256dh, auth) values ($1, 'https://push.example.org', '', '')`, []any{u}},
		{`insert into search_usage (user_id, at) values ($1, array[now()])`, []any{u}},
		{`insert into sent (user_id, n) values ($1, 3)`, []any{u}},
		{`insert into user_identities (issuer, subject, user_id) values ('i', 's', $1)`, []any{u}},
		{`insert into login_attempts (key) values ('k')`, nil},
		{`insert into channel_addresses (address_hash, tenant_id) values ('\x01', $1)`, []any{a}},
		{`insert into document_mails (archive, mail, document_id) values ($1, 'm', $2)`, []any{a, doc}},
		{`insert into left_mails (document_id, tenant_id, content) values ($1, $2, '{}')`, []any{doc, a}},
		{`insert into mailbox_mails (tenant_id, channel_id, mail_key, uid, sent_at, sign) select tenant_id, id, 'k', 1, now(), 'likely' from channels where tenant_id = $1`, []any{a}},
		{`insert into mailbox_senders (tenant_id, channel_id, sender, kind) select tenant_id, id, 'post@example.org', 'mixed' from channels where tenant_id = $1`, []any{a}},
		{`insert into mailbox_rules (tenant_id, channel_id, sender, action) select tenant_id, id, 'post@example.org', 'always' from channels where tenant_id = $1`, []any{a}},
		{`insert into stack_proposals (tenant_id, documents) values ($1, array[$2, gen_random_uuid()])`, []any{a, doc}},
		{`insert into stack_refusals (refusal, document_id, size) values (gen_random_uuid(), $1, 2)`, []any{doc}},
		{`insert into document_prints values ($1, 1, '{1}', '{2}')`, []any{doc}},
		{`insert into duplicate_proposals (tenant_id, documents) values ($1, array[$2, 'ffffffff-ffff-ffff-ffff-ffffffffffff'::uuid])`, []any{a, doc}},
		{`insert into duplicate_refusals (refusal, document_id) values (gen_random_uuid(), $1)`, []any{doc}},
		{`insert into duplicate_gifts (copy_id, main_id, gifts) values ($1, $1, '{}')`, []any{doc}},
		{`insert into periodic (name) values ('sweep') on conflict do nothing`, nil},
	} {
		w.Exec(s.sql, s.args...)
	}
}

// filled fails for a table without a row.
func (w *world) filled() {
	w.t.Helper()
	rows, err := w.Super.Query(w.t.Context(), `select relname::text from pg_class where relnamespace = 'public'::regnamespace and relkind in ('r', 'p') and relname <> 'restore_state' order by 1`)
	w.must(err)
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	w.must(err)
	for _, t := range tables {
		if dbtest.Get[int](w.Env, `select count(*) from `+t) == 0 {
			w.t.Errorf("table %s is empty, so nobody notices what a restore does with it: give it a row in fillRest", t)
		}
	}
}

// remote is the target for somebody without the server.
func (w *world) remote() target.Target {
	w.t.Helper()
	c := w.store.Config(w.target.Place.Prefix)
	c.AccessKeyID, c.SecretAccessKey = s3test.ReadKey, s3test.ReadSecret
	cl, err := s3.New(c)
	w.must(err)
	return cl
}

func (w *world) open(key string) *reader.Backup {
	w.t.Helper()
	r, err := keys.ParseRecovery(key)
	w.must(err)
	b, err := reader.Open(w.t.Context(), w.remote(), r)
	w.must(err)
	return b
}

func (w *world) found(key string) reader.Found {
	w.t.Helper()
	f, err := w.open(key).Snapshots(w.t.Context(), time.Time{})
	w.must(err)
	return f
}

func (w *world) newest(key string) reader.Snapshot {
	w.t.Helper()
	s, err := w.found(key).Pick("")
	w.must(err)
	return s
}

// database is a database that Postgres has just made.
type database struct {
	conn *pgx.Conn // superuser
	dsn  string    // owner
	app  string    // login of the server
}

func (w *world) emptyDatabase() database {
	w.t.Helper()
	owner, err := url.Parse(w.MigrateDSN)
	w.must(err)
	login, err := url.Parse(w.DSN)
	w.must(err)
	super, err := url.Parse(w.Super.Config().ConnString())
	w.must(err)
	name := strings.TrimPrefix(owner.Path, "/") + fmt.Sprintf("_r%d", rand.IntN(1e6))
	_, err = w.Super.Exec(w.t.Context(), fmt.Sprintf(`create database %s owner %s`, name, owner.User.Username()))
	w.must(err)
	owner.Path, login.Path, super.Path = "/"+name, "/"+name, "/"+name
	conn, err := pgx.Connect(w.t.Context(), super.String())
	w.must(err)
	w.t.Cleanup(func() {
		_ = conn.Close(context.Background())
		_, _ = w.Super.Exec(context.Background(), `drop database if exists `+name+` with (force)`)
	})
	_, err = conn.Exec(w.t.Context(), `create extension vector; create extension pg_trgm`)
	w.must(err)
	return database{conn, owner.String(), login.String()}
}

func (w *world) restore(s reader.Snapshot, d database) (restoreResult, error) {
	login, _ := url.Parse(d.app)
	return Restore{Snapshot: s, DSN: d.dsn, Logins: []string{login.User.Username()}, Migrations: migrations.Files,
		Log: func(string, ...any) {}}.Run(w.t.Context())
}

type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// state is a checksum of every table with what a restore keeps.
func (w *world) state(q querier) map[string]string {
	w.t.Helper()
	list := func(sql string) []string {
		rows, err := q.Query(w.t.Context(), sql)
		w.must(err)
		s, err := pgx.CollectRows(rows, pgx.RowTo[string])
		w.must(err)
		return s
	}
	const export = ` where sha256 <> repeat('a', 64)`
	where := map[string]string{"blobs": export, "blob_chunks": export, "jobs": ` where kind <> 'webhook'`}
	gone := []string{"sessions", "login_attempts", "mailbox_logins", "periodic", "events", "exports", "export_volumes", "restore_state", "schema_migrations",
		"oauth_clients", "oauth_grants", "oauth_tokens", "push_subscriptions"}
	// What a restore switches off, see ended in restore.go.
	content := map[string]string{"api_tokens": `(to_jsonb(x) - 'off')`, "calendar_tokens": `(to_jsonb(x) - 'off')`, "webhooks": `(to_jsonb(x) - 'enabled')`,
		"handovers": `(to_jsonb(x) - 'state' - 'decided_at')`, "integrations": `(to_jsonb(x) #- '{config,enabled}')`}
	out := map[string]string{}
	for _, t := range list(`select relname::text from pg_class where relnamespace = 'public'::regnamespace and relkind = 'r' and relname not like 'backup\_%'`) {
		if !slices.Contains(gone, t) {
			row := cmp.Or(content[t], "x")
			out[t] = list(`select count(*) || ' ' || coalesce(md5(string_agg(md5(` + row + `::text), '' order by md5(` + row + `::text))), '') from ` + t + ` x` + where[t])[0]
		}
	}
	return out
}

func (w *world) same(got, want map[string]string) {
	w.t.Helper()
	filled := 0
	for table, sum := range want {
		if got[table] != sum {
			w.t.Errorf("table %s: %s instead of %s", table, got[table], sum)
		}
		if !strings.HasPrefix(sum, "0 ") {
			filled++
		}
	}
	if len(got) != len(want) || filled < 20 {
		w.t.Errorf("%d and %d tables, %d with rows", len(got), len(want), filled)
	}
}

func contents(t *testing.T, s reader.Snapshot) format.Contents {
	t.Helper()
	c, err := s.Contents(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// memory collects extracted files.
type memory map[string][]byte

type memoryFile struct {
	bytes.Buffer
	done func([]byte)
}

func (f *memoryFile) Close() error { f.done(f.Bytes()); return nil }

func (m memory) create(path string) (io.WriteCloser, error) {
	if _, dup := m[path]; dup {
		return nil, fmt.Errorf("%s exists twice", path)
	}
	m[path] = nil
	return &memoryFile{done: func(b []byte) { m[path] = b }}, nil
}
