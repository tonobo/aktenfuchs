package backup

import (
	"bytes"
	"encoding/base64"
	"errors"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/backup/cli"
	"aktenfuchs/internal/backup/s3/s3test"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/db"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
	"aktenfuchs/migrations"
)

func (d database) count(t *testing.T, sql string) (n int) {
	t.Helper()
	if err := d.conn.QueryRow(t.Context(), sql).Scan(&n); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return n
}

// The store fails once in the middle, and somebody just tries again.
func TestRestoreCanBeRepeated(t *testing.T) {
	t.Parallel()
	w := newReady(t)
	w.must(w.run())
	s, d := w.newest(w.keys[0].Text), w.emptyDatabase()
	var n atomic.Int64
	w.store.Fail(func(r *http.Request) int {
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/objects/") && n.Add(1) > 12 {
			return http.StatusInternalServerError
		}
		return 0
	})
	if res, err := w.restore(s, d); err == nil || res.Done {
		t.Fatalf("the first attempt was meant to fail: %+v", res)
	}
	w.store.Fail(nil)
	if n := d.count(t, `select count(*) from documents`); n != 0 {
		t.Errorf("%d documents are left", n)
	}
	if _, err := w.restore(s, d); err != nil {
		t.Errorf("the second attempt: %v", err)
	}
}

// The job that migrates has run, as with GitOps. A migration that adds rows by
// itself must not be in the way.
func TestRestoreIntoMigratedDatabase(t *testing.T) {
	t.Parallel()
	w := newReady(t)
	w.must(w.run())
	d := w.emptyDatabase()
	if _, err := db.Migrate(t.Context(), d.dsn, migrations.Files); err != nil {
		t.Fatal(err)
	}
	if _, err := w.restore(w.newest(w.keys[0].Text), d); err != nil {
		t.Error(err)
	}
	// But nothing of somebody else is overwritten.
	foreign := w.emptyDatabase()
	owner, err := pgx.Connect(t.Context(), foreign.dsn)
	w.must(err)
	defer func() { _ = owner.Close(t.Context()) }()
	if _, err := owner.Exec(t.Context(), `create table recipes (name text); insert into recipes values ('Kuchen')`); err != nil {
		t.Fatal(err)
	}
	if _, err := w.restore(w.newest(w.keys[0].Text), foreign); !errors.Is(err, ErrNotEmpty) {
		t.Errorf("the database of another program: %v", err)
	}
}

// Whatever was ended after the snapshot: secrets do not work again by
// themselves, and an admin sees who has rights.
func TestWhatWasEndedStaysOff(t *testing.T) {
	t.Parallel()
	w := newReady(t)
	w.fillRest()
	eve := w.User("Eve")
	w.Member(w.firm, eve.ID, "viewer", "active")
	w.must(w.run())
	for _, sql := range []string{`delete from api_tokens`, `delete from calendar_tokens`, `delete from webhooks`, `delete from push_subscriptions`, `delete from integrations`,
		`update shares set revoked_at = now()`, `delete from memberships where role = 'viewer'`, `update users set disabled_at = now() where name = 'Eve'`} {
		w.Exec(sql)
	}
	d := w.emptyDatabase()
	res, err := w.restore(w.newest(w.keys[0].Text), d)
	w.must(err)
	for sql, want := range map[string]int{
		`select count(*) from api_tokens where not off`:                                                               0,
		`select count(*) from api_tokens where off`:                                                                   1,
		`select count(*) from calendar_tokens where not off`:                                                          0,
		`select count(*) from calendar_tokens where off`:                                                              1,
		`select count(*) from webhooks where enabled`:                                                                 0,
		`select count(*) from webhooks`:                                                                               1,
		`select count(*) from integrations where config->>'enabled' = 'true'`:                                         0,
		`select count(*) from integrations where secret is not null`:                                                  1,
		`select count(*) from push_subscriptions`:                                                                     0,
		`select count(*) from oauth_grants`:                                                                           0,
		`select count(*) from sessions`:                                                                               0,
		`select count(*) from restore_state where snapshot like to_char(now() at time zone 'UTC', 'YYYYMMDD') || '%'`: 1,
	} {
		if n := d.count(t, sql); n != want {
			t.Errorf("%s: %d, want %d", sql, n, want)
		}
	}
	r := res.Review
	if !r.To.Equal(w.now()) || !slices.ContainsFunc(r.People, func(p reviewPerson) bool { return p.Name == "Eve" && !p.Blocked }) ||
		!slices.Contains(r.Members, reviewMember{"Fuchs & Söhne", "Eve", "viewer", false}) || !slices.Contains(r.Shares, reviewShare{"Anna", "Ben", 1, 0}) {
		t.Errorf("the list for the admin: %+v", r)
	}
	if slices.ContainsFunc(r.Members, func(m reviewMember) bool { return m.Archive == m.Name }) {
		t.Errorf("everybody's own archive is no news: %+v", r.Members)
	}
}

// Snapshots of older versions lack tables and columns that a restore looks at.
func TestSwitchOffInOldSchema(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	files, err := fs.Glob(migrations.Files, "*.sql")
	w.must(err)
	for _, last := range []string{"0014", "0028"} {
		old := only{migrations.Files, map[string]bool{}}
		m := fstest.MapFS{}
		for _, f := range files {
			if old.names[f] = f < last+"~"; old.names[f] {
				b, err := fs.ReadFile(migrations.Files, f)
				w.must(err)
				m[f] = &fstest.MapFile{Data: b}
			}
		}
		d := w.emptyDatabase()
		_, err := db.Migrate(t.Context(), d.dsn, m)
		w.must(err)
		_, err = d.conn.Exec(t.Context(), `insert into users (id, name, email) values ('01a00000-0000-7000-8000-000000000001', 'Anna', 'anna@example.org');
			insert into api_tokens (user_id, name, token_hash) select id, 'x', 'h' from users;
			insert into calendar_tokens (user_id, token_hash, secret) select id, 'h', '' from users`)
		w.must(err)
		w.must(pgx.BeginFunc(t.Context(), d.conn, func(tx pgx.Tx) error {
			if err := switchOff(t.Context(), tx); err != nil {
				return err
			}
			_, err := review(t.Context(), tx, time.Now())
			return err
		}))
		if n := d.count(t, `select (select count(*) from api_tokens) + (select count(*) from calendar_tokens)`); n != 0 {
			t.Errorf("%s: %d secrets still work", last, n)
		}
	}
}

// The data is there, but the login of the server does not exist. Nobody can
// restore a second time, so the old key must not be lost with the error.
func TestKeyIsShownAfterAFailedUpdate(t *testing.T) {
	t.Parallel()
	w := newReady(t).small()
	w.must(w.run())
	d := w.emptyDatabase()
	login, err := url.Parse(d.app)
	w.must(err)
	login.User = url.UserPassword("aktenfuchs_missing", "x")
	var out, errOut bytes.Buffer
	file := filepath.Join(t.TempDir(), "secret")
	cfg := &config.Config{DatabaseURL: login.String(), MigrateDatabaseURL: d.dsn}
	c := &commandLine{&cli.Console{In: strings.NewReader(""), Out: &out, Err: &errOut}, app.Env{App: w.App, Config: cfg}, w.s}
	err = c.run(t.Context(), []string{"restore", "--endpoint", w.store.URL, "--region", s3test.Region, "--bucket", s3test.Bucket, "--prefix", "fuchs",
		"--access-key-file", write(t, "read", s3test.ReadKey+"\n"+s3test.ReadSecret), "--recovery-key-file", write(t, "key", w.keys[0].Text), "--secret-key-file", file})
	if err == nil || !strings.Contains(err.Error(), "aktenfuchs migrate") {
		t.Errorf("error: %v", err)
	}
	if b, err := os.ReadFile(file); err != nil || strings.TrimSpace(string(b)) != base64.StdEncoding.EncodeToString(w.App.Config.SecretKey) {
		t.Errorf("the old key is lost: %v\n%s", err, out.String())
	}
	if n := d.count(t, `select count(*) from documents`); n == 0 {
		t.Error("nothing was restored")
	}
	for _, want := range []string{"Anna <anna@example.org>", "Anna shares with Ben: 1 documents", "backup resume"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in\n%s", want, out.String())
		}
	}
}

// An admin hears of a missing or old backup until it is solved.
func TestNotice(t *testing.T) {
	t.Parallel()
	w := newWorld(t).small()
	want := func(when, notice string) {
		t.Helper()
		st, err := w.s.status(t.Context())
		w.must(err)
		if st.Notice != notice {
			t.Errorf("%s: %q, want %q", when, st.Notice, notice)
		}
	}
	want("never set up", noticeNone)
	w.must(w.s.end(t.Context()))
	want("no backup is wanted", "")
	w.setup()
	w.must(w.run())
	want("a new snapshot", "")
	w.later(35 * time.Hour)
	want("the next one may still come", "")
	w.later(2 * time.Hour)
	want("too old", noticeLate)
	w.must(w.run())
	want("made up for", "")
	w.Exec(`update backup_targets set problems = '[{"check": "hidden", "detail": "x"}]'`)
	want("something is wrong", noticeProblem)
	w.Exec(`update backup_targets set problems = '[]', enabled = false`)
	want("switched off", noticeNone)
	w.must(w.s.end(t.Context()))
	want("switched off for good", "")
	w.Exec(`insert into restore_state (snapshot) values ('20260503T101112Z-0a')`)
	want("restored", noticeRestored)
	w.must(w.s.resume(t.Context()))
	want("resumed", "")
}

// Everybody hears once that the server went back in time. The list of members
// and shares is for admins.
func TestPeopleHearOfARestore(t *testing.T) {
	t.Parallel()
	w := newWorldWith(t, true).small()
	w.Exec(`update users set is_admin = true where id = $1`, w.ben.ID)
	restoredTo := func(p dbtest.Person) *time.Time {
		t.Helper()
		var me model.Me
		if status, code := w.As(p).JSON("GET", "/me", nil, &me); status != http.StatusOK {
			t.Fatal(status, code)
		}
		return me.RestoredTo
	}
	if at := restoredTo(w.anna); at != nil {
		t.Errorf("never restored, but to %v", at)
	}
	if status, _ := w.As(w.ben).JSON("GET", "/admin/backup/restored", nil, nil); status != http.StatusNotFound {
		t.Errorf("a list without a restore: %d", status)
	}
	w.Exec(`insert into restore_state (snapshot) values ('20260503T101112Z-0a')`)
	if at := restoredTo(w.anna); at == nil || !at.Equal(time.Date(2026, 5, 3, 10, 11, 12, 0, time.UTC)) {
		t.Errorf("restored to %v", at)
	}
	if status, _ := w.As(w.anna).JSON("POST", "/me/restored", nil, nil); status != http.StatusNoContent {
		t.Error(status)
	}
	if restoredTo(w.anna) != nil || restoredTo(w.ben) == nil {
		t.Error("it ends for the person who has seen it, and for nobody else")
	}
	if at := restoredTo(w.User("Neu")); at != nil {
		t.Error("somebody who came later has nothing to look through")
	}
	var r Review
	if status, _ := w.As(w.ben).JSON("GET", "/admin/backup/restored", nil, &r); status != http.StatusOK || len(r.People) != 3 || len(r.Shares) != 1 || r.To.Year() != 2026 {
		t.Errorf("%d %+v", status, r)
	}
	w.Exec(`update restore_state set restored_at = now() + interval '1 second'`) // the next one
	if restoredTo(w.anna) == nil {
		t.Error("nothing about the next restore")
	}
}

// Restored with pg_restore or from an archive of the database: the same is off
// as after our own restore, and the same waits.
func TestRestoredInAnotherWay(t *testing.T) {
	t.Parallel()
	w := newWorld(t).small()
	w.fillRest()
	w.Exec(`delete from restore_state`)
	w.Exec(`insert into restore_state (snapshot, resumed_at) values ('20200101T000000Z-0a', now())`) // an earlier restore
	w.Exec(`insert into jobs (kind, tenant_id, payload) values ('webhook', $1, '{}')`, w.anna.Tenant)
	run := func(args ...string) (string, error) {
		var out bytes.Buffer
		c := &commandLine{&cli.Console{In: strings.NewReader(""), Out: &out, Err: &out}, app.Env{App: w.App, Config: &config.Config{MigrateDatabaseURL: w.MigrateDSN}}, w.s}
		err := c.run(t.Context(), append([]string{"restored"}, args...))
		return out.String(), err
	}
	for _, args := range [][]string{nil, {"--to", "gestern"}, {"--to", time.Now().Add(time.Hour).Format(time.RFC3339)}} {
		if _, err := run(args...); err == nil {
			t.Errorf("%v: no error", args)
		}
	}
	if _, err := WentBack(t.Context(), w.emptyDatabase().dsn, time.Now()); err == nil || !strings.Contains(err.Error(), "aktenfuchs migrate") {
		t.Errorf("an empty database: %v", err)
	}
	if n := dbtest.Get[int](w.Env, `select count(*) from sessions`); n == 0 {
		t.Fatal("a wrong call changed something")
	}
	out, err := run("--to", "2026-05-03T10:11:12Z")
	w.must(err)
	for table, d := range restored {
		if d.what == off {
			if n := dbtest.Get[int](w.Env, `select count(*) from `+table+` where `+d.on); n != 0 {
				t.Errorf("%s: %d still work", table, n)
			}
		}
	}
	for _, table := range []string{"sessions", "oauth_grants", "oauth_tokens", "push_subscriptions", "mailbox_logins"} {
		if n := dbtest.Get[int](w.Env, `select count(*) from `+table); n != 0 {
			t.Errorf("%s: %d rows", table, n)
		}
	}
	if !dbtest.Get[bool](w.Env, `select app_paused() and not exists (select 1 from jobs where kind = 'webhook')`) {
		t.Error("the server fetches and sends at once")
	}
	r, err := w.s.restored(t.Context())
	w.must(err)
	if !r.To.Equal(time.Date(2026, 5, 3, 10, 11, 12, 0, time.UTC)) || !strings.Contains(out, "Anna shares with Ben") {
		t.Errorf("%+v\n%s", r, out)
	}
}

// restore.sh has to do it before the server starts.
func TestScriptSwitchesOff(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("../../deploy/compose/restore.sh")
	if err != nil {
		t.Fatal(err)
	}
	fill, off, start := strings.Index(string(b), "pg_restore -U"), strings.Index(string(b), "backup restored --to"), strings.LastIndex(string(b), "\ndocker compose up -d --wait app")
	if fill < 0 || off < fill || start < off {
		t.Errorf("pg_restore at %d, backup restored at %d, the server at %d", fill, off, start)
	}
}
