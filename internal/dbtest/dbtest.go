// Package dbtest gives every test its own migrated database.
//
// The first caller migrates a template database, named after the content of all
// migrations; each test clones it, which takes some milliseconds, and drops
// the clone at the end. Migrations run as a role without superuser rights and
// tests connect as another plain role, as in production. AKTENFUCHS_TEST_DSN
// names the server and needs a superuser.
package dbtest

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"aktenfuchs/internal/db"
	"aktenfuchs/internal/outbound"
	"aktenfuchs/migrations"
)

const (
	defaultDSN = "postgres://postgres:dev@127.0.0.1:55432/postgres?sslmode=disable"
	ownerRole  = "aktenfuchs_test_owner"
	loginRole  = "aktenfuchs_test_login"
	password   = "aktenfuchs-test"

	setupLock = 0x616b7401 // roles and template
	slotLock  = 0x616b7402 // first key of the slot locks
	// Databases in use at once across all test processes. Each needs up to six
	// of the server's 300 connections.
	slots = 30

	staleClone    = time.Hour
	staleTemplate = 2 * time.Hour
)

var server struct {
	sync.Mutex
	pool     *pgxpool.Pool // superuser, database "postgres"
	slotConn *pgx.Conn     // holds the slot locks of this process
	held     map[int]bool
	template string
}

// The stand-ins for other services run on this machine.
func init() { outbound.LoopbackForTests.Store(true) }

// Env is one test database.
type Env struct {
	DB         *db.DB        // what the code under test uses
	Super      *pgxpool.Pool // superuser: sees everything, bypasses RLS
	DSN        string        // for db.Open, plain login
	MigrateDSN string        // owner of the database
	t          testing.TB
}

// New returns a migrated, empty database for the test.
func New(t testing.TB) *db.DB { return NewEnv(t).DB }

// NewEnv is New with superuser access and fixtures.
func NewEnv(t testing.TB) *Env {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	if err := connect(ctx); err != nil {
		t.Fatalf("dbtest: %v (is the test database running?)", err)
	}
	acquireSlot(ctx, t)

	var name string
	var err error
	for range 5 { // another process may drop an old template in between
		var template string
		if template, err = ensureTemplate(ctx); err != nil {
			t.Fatalf("dbtest: template: %v", err)
		}
		name = fmt.Sprintf("aft_%d_%s", time.Now().Unix(), strings.ToLower(rand.Text()[:10]))
		_, err = server.pool.Exec(ctx, fmt.Sprintf(`create database %s template %s owner %s`, name, template, ownerRole))
		if err == nil {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("dbtest: clone: %v", err)
	}
	t.Cleanup(func() {
		if _, err := server.pool.Exec(context.Background(), fmt.Sprintf(`drop database if exists %s with (force)`, name)); err != nil {
			t.Errorf("dbtest: drop: %v", err)
		}
	})

	e := &Env{t: t, DSN: dsn(loginRole, name), MigrateDSN: dsn(ownerRole, name)}
	e.DB, err = db.Open(ctx, e.DSN, 4)
	if err != nil {
		t.Fatalf("dbtest: %v", err)
	}
	t.Cleanup(e.DB.Close)
	cfg, err := pgxpool.ParseConfig(superDSN(name))
	if err != nil {
		t.Fatalf("dbtest: %v", err)
	}
	cfg.MaxConns = 2
	cfg.AfterConnect = func(_ context.Context, c *pgx.Conn) error { db.RegisterTypes(c.TypeMap()); return nil }
	e.Super, err = pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("dbtest: %v", err)
	}
	t.Cleanup(e.Super.Close)
	return e
}

func serverURL() *url.URL {
	s := os.Getenv("AKTENFUCHS_TEST_DSN")
	if s == "" {
		s = defaultDSN
	}
	u, err := url.Parse(s)
	if err != nil {
		panic(fmt.Sprintf("dbtest: AKTENFUCHS_TEST_DSN: %v", err))
	}
	return u
}

func superDSN(database string) string {
	u := serverURL()
	u.Path = "/" + database
	return u.String()
}

func dsn(role, database string) string {
	u := serverURL()
	u.User = url.UserPassword(role, password)
	u.Path = "/" + database
	return u.String()
}

func connect(ctx context.Context) error {
	server.Lock()
	defer server.Unlock()
	if server.pool != nil {
		return nil
	}
	cfg, err := pgxpool.ParseConfig(superDSN("postgres"))
	if err != nil {
		return err
	}
	cfg.MaxConns = 2
	cfg.MaxConnIdleTime = 5 * time.Second
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		return err
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return err
	}
	conn, err := pgx.ConnectConfig(ctx, cfg.ConnConfig.Copy())
	if err != nil {
		pool.Close()
		return err
	}
	server.pool, server.slotConn, server.held = pool, conn, map[int]bool{}
	return nil
}

// acquireSlot waits until fewer than slots databases are in use on the server.
// The locks belong to the session, so a killed test process frees its slots.
func acquireSlot(ctx context.Context, t testing.TB) {
	t.Helper()
	for {
		server.Lock()
		for i := range slots {
			if server.held[i] {
				continue
			}
			var ok bool
			if err := server.slotConn.QueryRow(ctx, `select pg_try_advisory_lock($1, $2)`, slotLock, i).Scan(&ok); err != nil {
				server.Unlock()
				t.Fatalf("dbtest: wait for a free slot: %v", err)
			}
			if ok {
				server.held[i] = true
				server.Unlock()
				t.Cleanup(func() {
					server.Lock()
					defer server.Unlock()
					delete(server.held, i)
					if _, err := server.slotConn.Exec(context.Background(), `select pg_advisory_unlock($1, $2)`, slotLock, i); err != nil {
						t.Errorf("dbtest: free slot: %v", err)
					}
				})
				return
			}
		}
		server.Unlock()
		select {
		case <-ctx.Done():
			t.Fatal("dbtest: no free slot; too many tests run at once")
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func templateName() (string, error) {
	h := sha256.New()
	names, err := fs.Glob(migrations.Files, "*.sql")
	if err != nil {
		return "", err
	}
	for _, n := range names {
		b, err := fs.ReadFile(migrations.Files, n)
		if err != nil {
			return "", err
		}
		_, _ = fmt.Fprintf(h, "%s %d\n%s", n, len(b), b)
	}
	return "aftpl_" + hex.EncodeToString(h.Sum(nil))[:16], nil
}

func ensureTemplate(ctx context.Context) (string, error) {
	server.Lock()
	defer server.Unlock()
	name, err := templateName()
	if err != nil {
		return "", err
	}
	if server.template == name {
		if ok, err := templateReady(ctx, name); err != nil || ok {
			return name, err
		}
	}
	conn, err := server.pool.Acquire(ctx)
	if err != nil {
		return "", err
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `select pg_advisory_lock($1)`, setupLock); err != nil {
		return "", err
	}
	defer func() { _, _ = conn.Exec(context.Background(), `select pg_advisory_unlock($1)`, setupLock) }()

	if ok, err := templateReady(ctx, name); err != nil || ok {
		server.template = name
		return name, err
	}
	sweep(ctx, conn)
	if err := buildTemplate(ctx, conn, name); err != nil {
		return "", err
	}
	server.template = name
	return name, nil
}

// A template carries a comment once its migrations are through.
func templateReady(ctx context.Context, name string) (ok bool, err error) {
	err = server.pool.QueryRow(ctx, `select exists (select 1 from pg_database
		where datname = $1 and shobj_description(oid, 'pg_database') is not null)`, name).Scan(&ok)
	return ok, err
}

func buildTemplate(ctx context.Context, conn *pgxpool.Conn, name string) error {
	if _, err := conn.Exec(ctx, fmt.Sprintf(`drop database if exists %s with (force)`, name)); err != nil {
		return err
	}
	if _, err := db.Provision(ctx, superDSN("postgres"), name, migrations.Files,
		db.ProvisionOptions{Owner: ownerRole, Login: loginRole, Password: password}); err != nil {
		return err
	}
	_, err := conn.Exec(ctx, fmt.Sprintf(`comment on database %s is '%d'`, name, time.Now().Unix()))
	return err
}

// sweep drops what killed test runs left behind. It only touches databases this
// package created and nobody is connected to.
func sweep(ctx context.Context, conn *pgxpool.Conn) {
	rows, err := conn.Query(ctx, `select datname, coalesce(shobj_description(oid, 'pg_database'), '') from pg_database d
		where (datname like 'aft\_%' or datname like 'aftpl\_%')
		and not exists (select 1 from pg_stat_activity a where a.datid = d.oid)`)
	if err != nil {
		return
	}
	type entry struct{ Name, Comment string }
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[entry])
	if err != nil {
		return
	}
	for _, d := range list {
		stamp, limit := d.Comment, staleTemplate
		if rest, ok := strings.CutPrefix(d.Name, "aft_"); ok {
			stamp, _, _ = strings.Cut(rest, "_")
			limit = staleClone
		}
		unix, err := strconv.ParseInt(stamp, 10, 64)
		if err != nil || time.Since(time.Unix(unix, 0)) < limit {
			continue
		}
		_, _ = conn.Exec(ctx, fmt.Sprintf(`drop database if exists %s`, pgx.Identifier{d.Name}.Sanitize()))
	}
}

// Migrations returns the files the template was built from.
func Migrations() fs.FS { return migrations.Files }
