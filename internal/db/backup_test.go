package db_test

import (
	"context"
	"io/fs"
	"net/url"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/db"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
	"aktenfuchs/migrations"
)

const allTables = `select c.relname from pg_class c where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p') and c.relname <> 'schema_migrations' order by 1`

func column(t *testing.T, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, sql string) []string {
	t.Helper()
	rows, err := q.Query(t.Context(), sql)
	if err != nil {
		t.Fatal(err)
	}
	list, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return list
}

// The backup role sees every row of every tenant, as a superuser does, and can
// write nothing but its own tables.
func TestBackupRole(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	seedEverything(e)
	e.Document(e.User("Ben").Tenant, "Mietvertrag")
	tables := column(t, e.Super, allTables)
	if len(tables) < 50 {
		t.Fatalf("only %d tables", len(tables))
	}
	filled := 0
	if err := e.DB.Snapshot(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		for _, table := range tables {
			var n int
			if err := tx.QueryRow(ctx, `select count(*) from `+table).Scan(&n); err != nil {
				t.Fatalf("%s: %v", table, err)
			}
			if want := dbtest.Get[int](e, `select count(*) from `+table); n != want {
				t.Errorf("%s: sees %d of %d rows", table, n, want)
			}
			if n > 0 {
				filled++
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if filled < 35 {
		t.Errorf("only %d tables have rows, so this proves little", filled)
	}
	for _, table := range tables {
		err := e.DB.System(t.Context(), db.Backup, func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `delete from `+table)
			return err
		})
		own := strings.HasPrefix(table, "backup_") || table == "restore_state"
		if own && err != nil || !own && !db.IsCode(err, "42501") {
			t.Errorf("delete from %s: %v", table, err)
		}
	}
	if err := e.DB.Snapshot(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `delete from backup_lease`)
		return err
	}); !db.IsCode(err, "25006") {
		t.Errorf("a snapshot can write: %v", err)
	}
}

func TestSnapshotStandsStill(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna := e.User("Anna")
	e.Document(anna.Tenant, "Alt")
	if err := e.DB.Snapshot(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		for range 2 {
			var n int
			if err := tx.QueryRow(ctx, `select count(*) from documents`).Scan(&n); err != nil || n != 1 {
				t.Errorf("%d documents, %v", n, err)
			}
			e.Document(anna.Tenant, "Neu")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// After a restore nothing is fetched or sent until somebody resumes; all other
// work goes on.
func TestPause(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna := e.User("Anna")
	e.Exec(`insert into channels (id, tenant_id, kind, name) values ($1, $2, 'imap', 'Post')`, model.NewID(), anna.Tenant)
	for _, kind := range []string{"webhook", "firefly.match", "push.send", "process"} {
		e.Exec(`insert into jobs (kind, tenant_id) values ($1, $2)`, kind, anna.Tenant)
	}
	for _, name := range []string{"deadlines.remind", "firefly.scan", "backup"} {
		e.Exec(`insert into periodic (name) values ($1)`, name)
	}
	claimed := func(role db.SystemRole, sql string) (n int64) {
		t.Helper()
		if err := e.DB.System(t.Context(), role, func(ctx context.Context, tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, sql)
			n = tag.RowsAffected()
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	check := func(when string, polls, jobs, periodic int64) {
		t.Helper()
		if n := claimed(db.Ingress, `update channel_polls set worker = 'x' where channel_id in (select channel_id from channel_polls for update skip locked)`); n != polls {
			t.Errorf("%s: %d mailboxes are fetched, want %d", when, n, polls)
		}
		if n := claimed(db.Jobs, `update jobs set worker = 'x' where id in (select id from jobs for update skip locked)`); n != jobs {
			t.Errorf("%s: %d jobs run, want %d", when, n, jobs)
		}
		if n := claimed(db.Jobs, `update periodic set worker = 'x' where name in (select name from periodic for update skip locked)`); n != periodic {
			t.Errorf("%s: %d periodic tasks run, want %d", when, n, periodic)
		}
	}
	check("normally", 1, 4, 3)
	e.Exec(`insert into restore_state (snapshot) values ('x')`)
	check("after a restore", 0, 1, 1)
	e.Exec(`update restore_state set resumed_at = now()`)
	check("resumed", 1, 4, 3)
}

// The migration runs while people work. It waits for a reader, but others do
// not wait behind it for long, and it finishes when the reader is done.
func TestBackupMigrationWithReaders(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	u, err := url.Parse(e.DSN)
	if err != nil {
		t.Fatal(err)
	}
	admin := e.Super.Config().ConnString()
	secret, _ := u.User.Password()
	owner, _ := url.Parse(e.MigrateDSN)
	name := strings.TrimPrefix(u.Path, "/") + "_old"
	without := fstest.MapFS{}
	files, _ := fs.Glob(migrations.Files, "*.sql")
	for _, f := range files {
		if f < "0014" { // later ones may build on it
			b, _ := fs.ReadFile(migrations.Files, f)
			without[f] = &fstest.MapFile{Data: b}
		}
	}
	p, err := db.Provision(t.Context(), admin, name, without, db.ProvisionOptions{Owner: owner.User.Username(), Login: u.User.Username(), Password: secret})
	t.Cleanup(func() {
		_, _ = e.Super.Exec(context.Background(), `drop database if exists `+pgx.Identifier{name}.Sanitize()+` with (force)`)
	})
	if err != nil {
		t.Fatal(err)
	}
	conn := func() *pgx.Conn {
		c, err := pgx.Connect(t.Context(), p.MigrateDSN)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close(context.Background()) })
		return c
	}
	reader, other := conn(), conn()
	if _, err := other.Exec(t.Context(), `insert into tenants (kind, name) select 'business', 'Firma ' || g from generate_series(1, 200) g;
		insert into documents (tenant_id, title) select id, 'Brief ' || g from tenants, generate_series(1, 100) g`); err != nil {
		t.Fatal(err)
	}
	tx, err := reader.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `select count(*) from documents`); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() {
		_, err := db.Migrate(context.WithoutCancel(t.Context()), p.MigrateDSN, migrations.Files, u.User.Username())
		done <- err
	}()
	var longest time.Duration
	for end := time.Now().Add(4 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		start := time.Now()
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		if _, err := other.Exec(ctx, `select count(*) from documents where title = 'Brief 7'`); err != nil {
			t.Fatal(err)
		}
		longest = max(longest, time.Since(start))
	}
	if longest > 2500*time.Millisecond {
		t.Errorf("another reader waited %v", longest)
	}
	select {
	case err := <-done:
		t.Fatalf("the migration ended although a reader is in the way: %v", err)
	default:
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if missing := column(t, other, `select relname from pg_class c where relnamespace = 'public'::regnamespace and relkind in ('r', 'p')
		and relname <> 'schema_migrations' and not exists (select 1 from pg_policy where polrelid = c.oid and polname = 'backup_read')`); len(missing) > 0 {
		t.Errorf("tables without the policy: %v", missing)
	}
	t.Logf("the longest wait of another reader: %v", longest)
}
