package db_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/db"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/migrations"
)

// Somebody reads a table for long, such as a backup. No migration may stand in
// the queue for its lock without an end, because everybody else stands behind it.
func TestMigrationsLetGoOfLocks(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	ctx := context.Background()
	files := fstest.MapFS{"9999_test.sql": {Data: []byte(`alter table document_files add column test integer`)}}
	reader, err := e.Super.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Rollback(ctx) }()
	if _, err := reader.Exec(ctx, `select count(*) from document_files`); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := db.Migrate(ctx, e.MigrateDSN, files); done <- err }()
	time.Sleep(500 * time.Millisecond) // now it stands in the queue
	if err := e.DB.Current(ctx, files); err == nil || !strings.Contains(err.Error(), "9999_test.sql") {
		t.Errorf("before the migration: %v", err)
	}
	wait, cancel := context.WithTimeout(ctx, 9*time.Second)
	defer cancel()
	if err := e.DB.System(wait, db.Metrics, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `select * from metrics_files`)
		return err
	}); err != nil {
		t.Errorf("a reader behind the migration: %v", err)
	}
	if err := reader.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Errorf("the migration does not go on afterwards: %v", err)
	}
	if err := e.DB.Current(ctx, files); err != nil {
		t.Errorf("after the migration: %v", err)
	}
	if err := e.DB.Current(ctx, migrations.Files); err != nil {
		t.Errorf("more than the own files: %v", err)
	}
}

// The database of the version in production, up to 0016, gets everything since.
func TestUpdateFromProduction(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t) // for its server
	ctx := context.Background()
	old := fstest.MapFS{}
	names, err := fs.Glob(migrations.Files, "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		if n < "0017" {
			b, err := fs.ReadFile(migrations.Files, n)
			if err != nil {
				t.Fatal(err)
			}
			old[n] = &fstest.MapFile{Data: b}
		}
	}
	name := fmt.Sprintf("aft_%d_update", time.Now().UnixNano())
	config := e.Super.Config().ConnConfig
	admin := fmt.Sprintf("postgres://%s:%s@%s:%d/postgres?sslmode=disable", config.User, config.Password, config.Host, config.Port)
	p, err := db.Provision(ctx, admin, name, old, db.ProvisionOptions{Owner: "aktenfuchs_test_owner", Login: "aktenfuchs_test_login", Password: "aktenfuchs-test"})
	t.Cleanup(func() { _, _ = e.Super.Exec(ctx, `drop database if exists `+name+` with (force)`) })
	if err != nil {
		t.Fatal(err)
	}
	d, err := db.Open(ctx, p.DSN, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if d.Current(ctx, migrations.Files) == nil {
		t.Error("the new version starts to work on the old schema")
	}
	// A mailbox belongs to the person of the archive only if nobody else can have
	// signed in to it: the parent of a child is an admin there, too.
	super, err := pgx.Connect(ctx, fmt.Sprintf("postgres://%s:%s@%s:%d/%s?sslmode=disable", config.User, config.Password, config.Host, config.Port, name))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = super.Close(ctx) }()
	if _, err := super.Exec(ctx, `do $$
		declare parent uuid := gen_random_uuid(); child uuid := gen_random_uuid(); own uuid := gen_random_uuid(); shared uuid := gen_random_uuid();
		begin
			insert into users (id, name, email) values (parent, 'Mara', 'mara@example.org'), (child, 'Lotte', 'lotte@example.org');
			insert into tenants (id, kind, name, user_id) values (own, 'person', 'Mara', parent), (shared, 'person', 'Lotte', null);
			insert into memberships (tenant_id, user_id, role, state) values (own, parent, 'admin', 'active'), (shared, parent, 'admin', 'active') on conflict do nothing;
			update tenants set user_id = child where id = shared; -- the child gets a login
			insert into memberships (tenant_id, user_id, role, state) values (shared, child, 'admin', 'active') on conflict do nothing;
			insert into channels (tenant_id, kind, name, config) values (own, 'imap', 'eigenes', '{}'), (shared, 'imap', 'geteiltes', '{}');
		end $$`); err != nil {
		t.Fatal(err)
	}
	// Two at once, as with two pods that migrate when they start.
	other := make(chan error, 1)
	go func() {
		_, err := db.Migrate(ctx, p.MigrateDSN, migrations.Files, "aktenfuchs_test_login")
		other <- err
	}()
	_, err = db.Migrate(ctx, p.MigrateDSN, migrations.Files, "aktenfuchs_test_login")
	if err := errors.Join(err, <-other); err != nil {
		t.Fatal(err)
	}
	if err := d.Current(ctx, migrations.Files); err != nil {
		t.Error(err)
	}
	var owners string
	if err := super.QueryRow(ctx, `select string_agg(c.name || '=' || coalesce(u.name, 'nobody'), ' ' order by c.name) from channels c left join users u on u.id = c.connected_by where c.kind = 'imap'`).Scan(&owners); err != nil || owners != "eigenes=Mara geteiltes=nobody" {
		t.Errorf("mailboxes: %s %v", owners, err)
	}
}
