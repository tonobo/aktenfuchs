package db_test

import (
	"context"
	"io/fs"
	"net/url"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/db"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/migrations"
)

// before makes a database as it was before a migration. migrate brings it up to
// date.
func before(t *testing.T, e *dbtest.Env, migration string) (c *pgx.Conn, migrate func()) {
	t.Helper()
	u, err := url.Parse(e.DSN)
	if err != nil {
		t.Fatal(err)
	}
	owner, _ := url.Parse(e.MigrateDSN)
	secret, _ := u.User.Password()
	name := strings.TrimPrefix(u.Path, "/") + "_old"
	old := fstest.MapFS{}
	files, _ := fs.Glob(migrations.Files, "*.sql")
	for _, f := range files {
		if f < migration {
			b, _ := fs.ReadFile(migrations.Files, f)
			old[f] = &fstest.MapFile{Data: b}
		}
	}
	// The lock that keeps two of these apart holds within one database.
	admin, err := url.Parse(e.Super.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	admin.Path = "/postgres"
	p, err := db.Provision(t.Context(), admin.String(), name, old, db.ProvisionOptions{Owner: owner.User.Username(), Login: u.User.Username(), Password: secret})
	t.Cleanup(func() {
		_, _ = e.Super.Exec(context.Background(), `drop database if exists `+pgx.Identifier{name}.Sanitize()+` with (force)`)
	})
	if err != nil {
		t.Fatal(err)
	}
	if c, err = pgx.Connect(t.Context(), p.MigrateDSN); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	return c, func() {
		t.Helper()
		if _, err := db.Migrate(t.Context(), p.MigrateDSN, migrations.Files, u.User.Username()); err != nil {
			t.Fatal(err)
		}
	}
}

// Who is there when approval comes is let in, who was blocked stays blocked, and
// an account that the version before makes afterwards waits.
func TestApprovalMigrationKeepsAccounts(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	c, migrate := before(t, e, "0021")
	if _, err := c.Exec(t.Context(), `insert into users (name, email, disabled_at) values ('Anna', 'anna@example.org', null), ('Ben', 'ben@example.org', now())`); err != nil {
		t.Fatal(err)
	}
	migrate()
	if _, err := c.Exec(t.Context(), `insert into users (name, email) values ('Carl', 'carl@example.org')`); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(column(t, c, `select name || case when waiting_since is not null then ' waits' when disabled_at is not null then ' blocked' else ' in' end from users order by name`), ", ")
	if want := "Anna in, Ben blocked, Carl waits"; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
	if got := column(t, c, `select new_accounts from access_settings`); len(got) != 1 || got[0] != "wait" {
		t.Errorf("setting: %v", got)
	}
}

// What had come before anybody noted which documents came with the same mail.
func TestMailsOfOldDocumentsAreFound(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	c, migrate := before(t, e, "0027")
	do := func(sql string, args ...any) {
		t.Helper()
		if _, err := c.Exec(t.Context(), sql, args...); err != nil {
			t.Fatalf("%v: %s", err, sql)
		}
	}
	do(`insert into tenants (kind, name) values ('person', 'Anna'), ('person', 'Ben')`)
	// Pairs: an open document, and one that is without AI.
	add := func(title, tenant, mime, source, policy string) {
		do(`insert into documents (tenant_id, title, mime, source_kind, source, ai_policy, status) select id, $1, $3, 'mail', $4::jsonb, $5, 'filed' from tenants where name = $2`, title, tenant, mime, source, policy)
	}
	text := func(title, text string) {
		do(`insert into pages (document_id, n, text, source) select id, 1, $2, 'mail' from documents where title = $1`, title, text)
		do(`insert into chunks (tenant_id, document_id, idx, page_from, page_to, text, owner_only, embedding) select tenant_id, id, n, 1, 1, $2, n = 0 and mime = '', array_fill(0.1, array[1024])::vector
			from documents, generate_series(0, 1) n where title = $1`, title, text)
	}
	const pdf, eml = "", "message/rfc822"
	add("id", "Anna", pdf, `{"messageId":"1@x"}`, "standard")
	add("id closed", "Anna", pdf, `{"messageId":"1@x"}`, "none")
	add("elsewhere", "Ben", pdf, `{"messageId":"1@x"}`, "standard")
	add("moved", "Anna", pdf, `{"messageId":"2@x"}`, "standard")
	add("moved closed", "Ben", pdf, `{"messageId":"2@x"}`, "none")
	do(`insert into audit_log (tenant_id, document_id, action) select t.id, d.id, 'moved' from tenants t, documents d where d.title = 'moved closed'`)
	add("text", "Anna", pdf, `{}`, "standard")
	add("text closed", "Anna", pdf, `{}`, "none")
	add("kept", "Anna", eml, `{}`, "standard")
	add("kept closed", "Anna", pdf, `{}`, "none")
	do(`insert into links (document_id, kind, target_document_id) select a.id, 'document', b.id from documents a, documents b where a.title = 'kept' and b.title = 'kept closed'`)
	add("open", "Anna", pdf, `{"messageId":"3@x"}`, "standard")
	for _, title := range []string{"id", "elsewhere", "moved", "open"} {
		text(title, "Text von "+title)
	}
	text("text", "Ohne Nummer")
	do(`insert into pages (document_id, n, text, source) select id, 1, 'Ohne Nummer', 'mail' from documents where title = 'text closed'`)
	text("kept", "Die Mail")
	migrate()
	got := strings.Join(column(t, c, `select d.title || ' ' || count(*) from chunks c join documents d on d.id = c.document_id where c.embedding is not null group by d.title order by 1`), ", ")
	if want := "elsewhere 2, id 1, moved 1, open 2, text 1"; got != want {
		t.Errorf("vectors: %s, want %s", got, want)
	}
	if got := strings.Join(column(t, c, `select title from documents where ai_policy = 'standard' and app_mail_none(id) order by 1`), ", "); got != "id, kept, moved, text" {
		t.Errorf("closed: %s", got)
	}
}
