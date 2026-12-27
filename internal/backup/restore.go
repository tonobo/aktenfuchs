package backup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/backup/format"
	"aktenfuchs/internal/backup/reader"
	"aktenfuchs/internal/blob"
	"aktenfuchs/internal/db"
	"aktenfuchs/internal/model"
)

const (
	aheadFiles = 8       // downloaded while others are written
	aheadSize  = 8 << 20 // larger files go straight into the database
)

// ErrNotEmpty means that a database has data already.
var ErrNotEmpty = errors.New("the database is not empty; restore only into a new one, before the server runs for the first time")

var errUpdate = errors.New("everything is restored, but the update to this version failed. Do not restore again: solve the problem and run \"aktenfuchs migrate\" before you start the server")

// Everything belongs to somebody, or is about backups. The other tables may have
// rows that the migrations and an idle server write by themselves; a restore
// replaces them.
var owners = []string{"users", "tenants", "backup_targets", "backup_recovery_keys"}

// ended is what a restore switches off. Nobody knows which of it was ended after
// the snapshot, and unlike a member or a share it lets in whoever holds a
// secret, or sends documents away. The owners switch it on again. A snapshot
// can be older than a table or a column: needs names what has to be there, or
// with a ! what must not.
var ended = []struct{ needs, sql string }{
	{"sessions", `delete from sessions`},
	{"mailbox_logins", `delete from mailbox_logins`},
	{"oauth_grants", `delete from oauth_grants`}, // oauth_tokens go with them
	{"oauth_clients", `delete from oauth_clients`},
	{"api_tokens.off", `update api_tokens set off = true`},
	{"!api_tokens.off", `delete from api_tokens`},
	{"calendar_tokens.off", `update calendar_tokens set off = true`},
	{"!calendar_tokens.off", `delete from calendar_tokens`},
	{"push_subscriptions", `delete from push_subscriptions`}, // messages name documents, and a device may be lost
	{"webhooks", `update webhooks set enabled = false`},
	{"handovers", `update handovers set state = 'withdrawn', decided_at = now() where state = 'open'`}, // whoever accepts one owns the document
	{"integrations", `update integrations set config = config || '{"enabled": false}' where config->>'enabled' = 'true'`},
}

// Restore says what to restore where.
type Restore struct {
	Snapshot   reader.Snapshot
	DSN        string // of the owner of the empty database
	Logins     []string
	Migrations fs.FS
	Log        func(msg string, args ...any)
}

// restoreResult says what was restored.
type restoreResult struct {
	Done      bool   // the data is there, also if something failed afterwards
	SecretKey string // in base64
	Proof     string
	Review    Review
	Rows      int64
	Files     int
	Damaged   int
}

// Run writes everything in one transaction: after an error the database has no
// data, and the next attempt can use it, unless the result is Done.
func (o Restore) Run(ctx context.Context) (res restoreResult, err error) {
	c, err := o.Snapshot.Contents(ctx)
	if err != nil {
		return res, err
	}
	then, err := o.migrationsOf(c)
	if err != nil {
		return res, err
	}
	conn, err := open(ctx, o.DSN)
	if err != nil {
		return res, err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	if err := checkEmpty(ctx, conn, c); err != nil {
		return res, err
	}
	o.Log("creating the tables", "schema", o.Snapshot.Schema)
	if _, err := db.Migrate(ctx, o.DSN, then); err != nil {
		return res, err
	}
	if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error { return o.load(ctx, tx, c, &res) }); err != nil {
		return res, err
	}
	res.Done, res.SecretKey, res.Proof = true, c.SecretKey, c.Proof
	if _, err := db.Migrate(ctx, o.DSN, o.Migrations, o.Logins...); err != nil {
		return res, fmt.Errorf("%w: %w", errUpdate, err)
	}
	if _, err := conn.Exec(ctx, `analyze`); err != nil { // the database does it by itself later
		o.Log("the statistics of the database are not up to date yet", "err", err)
	}
	return res, nil
}

// migrationsOf returns the migrations the database of the snapshot had.
func (o Restore) migrationsOf(c format.Contents) (fs.FS, error) {
	files := only{o.Migrations, map[string]bool{}}
	for _, m := range c.Migrations {
		b, err := fs.ReadFile(o.Migrations, m.Name)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("this version does not have migration %s of the snapshot; restore it with version %s, which made the snapshot, or a later one", m.Name, o.Snapshot.App)
		}
		if err != nil {
			return nil, err
		}
		if format.Checksum(b) != m.Checksum {
			return nil, fmt.Errorf("migration %s of this version differs from that of the snapshot; restore it with version %s", m.Name, o.Snapshot.App)
		}
		files.names[m.Name] = true
	}
	return files, nil
}

// only shows some files of a file system.
type only struct {
	fs.FS
	names map[string]bool
}

// ReadDir implements fs.ReadDirFS.
func (o only) ReadDir(name string) ([]fs.DirEntry, error) {
	list, err := fs.ReadDir(o.FS, name)
	return slices.DeleteFunc(list, func(e fs.DirEntry) bool { return !o.names[e.Name()] }), err
}

func checkEmpty(ctx context.Context, conn *pgx.Conn, c format.Contents) error {
	list := func(sql string) ([]string, error) {
		rows, err := conn.Query(ctx, sql)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowTo[string])
	}
	tables, err := list(`select relname::text from pg_class where relnamespace = 'public'::regnamespace and relkind in ('r', 'p')`)
	if err != nil {
		return err
	}
	ours := slices.Contains(tables, "schema_migrations")
	for _, t := range tables {
		if ours && !slices.Contains(owners, t) {
			continue
		}
		var filled bool
		if err := conn.QueryRow(ctx, `select exists (select 1 from `+pgx.Identifier{t}.Sanitize()+`)`).Scan(&filled); err != nil {
			return err
		}
		if filled {
			return fmt.Errorf("%w (there are rows in %s)", ErrNotEmpty, t)
		}
	}
	if !ours {
		return nil
	}
	have, err := list(`select name from schema_migrations`)
	if err != nil {
		return err
	}
	for _, name := range have {
		if !slices.ContainsFunc(c.Migrations, func(m format.Migration) bool { return m.Name == name }) {
			return fmt.Errorf("the database has a migration that the snapshot does not have (%s); create a new empty database", name)
		}
	}
	return nil
}

func switchOff(ctx context.Context, tx pgx.Tx) error {
	for _, e := range ended {
		var ok bool
		if err := tx.QueryRow(ctx, `with n as (select ltrim($1::text, '!') as name)
			select (to_regclass('public.' || split_part(name, '.', 1)) is not null and (position('.' in name) = 0 or exists (select 1 from pg_attribute
				where attrelid = to_regclass('public.' || split_part(name, '.', 1)) and attname = split_part(name, '.', 2) and not attisdropped))) <> ($1::text like '!%') from n`, e.needs).Scan(&ok); err != nil {
			return err
		}
		if !ok {
			continue
		}
		if _, err := tx.Exec(ctx, e.sql); err != nil {
			return fmt.Errorf("%s: %w", e.sql, err)
		}
	}
	return nil
}

type constraint struct{ table, name, def string }

func (o Restore) load(ctx context.Context, tx pgx.Tx, c format.Contents, res *restoreResult) error {
	exec := func(sql string, args ...any) error {
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			return fmt.Errorf("%s: %w", strings.SplitN(sql, "\n", 2)[0], err)
		}
		return nil
	}
	if err := exec(`select set_config('TimeZone', 'UTC', true), set_config('DateStyle', 'ISO, YMD', true), set_config('IntervalStyle', 'postgres', true),
		set_config('statement_timeout', '0', true), set_config('idle_in_transaction_session_timeout', '0', true)`); err != nil {
		return err
	}
	// Foreign keys come back at the end, so the order of tables does not matter,
	// and all rows are checked then.
	rows, err := tx.Query(ctx, `select conrelid::regclass::text, quote_ident(conname), pg_get_constraintdef(oid) from pg_constraint
		where contype = 'f' and connamespace = 'public'::regnamespace and conparentid = 0 order by 1, 2`)
	if err != nil {
		return err
	}
	keys, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (k constraint, err error) { return k, r.Scan(&k.table, &k.name, &k.def) })
	if err != nil {
		return err
	}
	for _, k := range keys {
		if err := exec(`alter table ` + k.table + ` drop constraint ` + k.name); err != nil {
			return err
		}
	}
	tables := []string{"blob_chunks"}
	for _, t := range c.Tables {
		tables = append(tables, t.Name)
	}
	for _, t := range tables {
		name := pgx.Identifier{t}.Sanitize()
		if err := exec(`alter table ` + name + ` no force row level security, disable trigger user`); err != nil {
			return err
		}
	}
	for _, t := range c.Tables {
		if err := exec(`delete from ` + pgx.Identifier{t.Name}.Sanitize()); err != nil { // what a server wrote by itself
			return err
		}
		n, err := o.loadTable(ctx, tx, t)
		if err != nil {
			return fmt.Errorf("table %s: %w", t.Name, err)
		}
		if n != t.Rows {
			return fmt.Errorf("table %s: %d rows instead of %d", t.Name, n, t.Rows)
		}
		res.Rows += n
	}
	o.Log("tables restored", "rows", res.Rows)
	if err := o.loadFiles(ctx, tx, c, res); err != nil {
		return fmt.Errorf("files: %w", err)
	}
	for _, t := range tables {
		if err := exec(`alter table ` + pgx.Identifier{t}.Sanitize() + ` force row level security, enable trigger user`); err != nil {
			return err
		}
	}
	o.Log("checking references")
	for _, k := range keys {
		if err := exec(`alter table ` + k.table + ` add constraint ` + k.name + ` ` + k.def); err != nil {
			return err
		}
	}
	if err := exec(`do $$
		declare c record;
		begin
			for c in select a.attrelid::regclass as tbl, quote_ident(a.attname) as col, a.attname as name from pg_attribute a join pg_class t on t.oid = a.attrelid
					where t.relnamespace = 'public'::regnamespace and a.attidentity <> '' and not a.attisdropped loop
				execute format('select setval(pg_get_serial_sequence(%L, %L), coalesce(max(%s), 0) + 1, false) from %s', c.tbl, c.name, c.col, c.tbl);
			end loop;
		end $$`); err != nil {
		return err
	}
	if err := wentBack(ctx, tx, o.Snapshot.ID); err != nil {
		return err
	}
	// Files of exports are not in a backup.
	for _, sql := range []string{
		`delete from exports`,
		`delete from blobs b where not exists (select 1 from document_files f where f.tenant_id = b.tenant_id and f.sha256 = b.sha256)`,
	} {
		if err := exec(sql); err != nil {
			return err
		}
	}
	res.Review, err = review(ctx, tx, o.Snapshot.CreatedAt)
	return err
}

// wentBack is for a database that is back at an earlier moment, whatever brought
// it there. What was ended since stays off, what was about to be sent is not sent
// twice, and everything that fetches or sends waits until somebody resumes.
func wentBack(ctx context.Context, tx pgx.Tx, snapshot string) error {
	if err := switchOff(ctx, tx); err != nil {
		return err
	}
	for _, sql := range []string{
		`delete from login_attempts`, `delete from periodic`, `delete from events`,
		`delete from jobs where kind in ('webhook', 'firefly.match', 'push.send', 'export') and state in ('queued', 'running')`,
		`update jobs set state = 'queued', locked_until = null, worker = null where state = 'running' and not exists (select 1 from jobs q where q.state = 'queued'
			and q.kind = jobs.kind and q.tenant_id is not distinct from jobs.tenant_id and q.dedupe_key = jobs.dedupe_key)`,
		`delete from jobs where state = 'running'`,
		`update channel_polls set locked_until = null, worker = null`,
	} {
		if _, err := tx.Exec(ctx, sql); err != nil {
			return fmt.Errorf("%s: %w", strings.SplitN(sql, "\n", 2)[0], err)
		}
	}
	_, err := tx.Exec(ctx, `insert into restore_state (snapshot) values ($1)
		on conflict (only_one) do update set snapshot = excluded.snapshot, restored_at = now(), resumed_at = null`, snapshot)
	return err
}

// WentBack does the same for a database that was not filled by Restore, but with
// a dump or from the archive of the database server.
func WentBack(ctx context.Context, dsn string, to time.Time) (r Review, err error) {
	conn, err := open(ctx, dsn)
	if err != nil {
		return r, err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	var ready bool
	if err := conn.QueryRow(ctx, `select to_regclass('public.restore_state') is not null`).Scan(&ready); err != nil {
		return r, err
	}
	if !ready {
		return r, errors.New("the database is empty or of an older version; restore it first, then run \"aktenfuchs migrate\", then this")
	}
	err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if err := wentBack(ctx, tx, format.IDTime(to)+"-database"); err != nil {
			return err
		}
		r, err = review(ctx, tx, to)
		return err
	})
	return r, err
}

func open(ctx context.Context, dsn string) (*pgx.Conn, error) {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, errors.New("the address of the database cannot be read") // err quotes it
	}
	cfg.DefaultQueryExecMode = pgx.QueryExecModeExec
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("connect to the database: %w", err)
	}
	db.RegisterTypes(conn.TypeMap())
	return conn, nil
}

func (o Restore) loadTable(ctx context.Context, tx pgx.Tx, t format.Table) (rows int64, err error) {
	columns := make([]string, len(t.Columns))
	for i, c := range t.Columns {
		columns[i] = pgx.Identifier{c}.Sanitize()
	}
	sql := fmt.Sprintf(`copy %s (%s) from stdin (format csv, header match)`, pgx.Identifier{t.Name}.Sanitize(), strings.Join(columns, ", "))
	for _, p := range t.Parts {
		in, err := o.Snapshot.Open(ctx, p)
		if err != nil {
			return rows, err
		}
		tag, err := tx.Conn().PgConn().CopyFrom(ctx, in, sql)
		_ = in.Close()
		if err != nil {
			return rows, err
		}
		rows += tag.RowsAffected()
	}
	return rows, nil
}

type fetched struct {
	file format.File
	data []byte // nil: too large, open it
	err  error
}

func (o Restore) loadFiles(ctx context.Context, tx pgx.Tx, c format.Contents, res *restoreResult) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// Small files are fetched ahead, or every one would cost a round trip.
	queue := make(chan chan fetched, aheadFiles)
	listed := make(chan error, 1)
	go func() {
		defer close(queue)
		listed <- o.Snapshot.Files(ctx, c, func(f format.File) error {
			slot := make(chan fetched, 1)
			select {
			case queue <- slot:
			case <-ctx.Done():
				return ctx.Err()
			}
			go func() {
				got := fetched{file: f}
				if f.Blob.PlainSize <= aheadSize {
					got.data, got.err = o.fetch(ctx, f.Blob)
				}
				slot <- got
			}()
			return nil
		})
	}()
	for slot := range queue {
		got := <-slot
		if got.err != nil {
			return got.err
		}
		if err := o.loadFile(ctx, tx, got); err != nil {
			return fmt.Errorf("%s: %w", got.file.SHA256, err)
		}
		if res.Files++; got.file.Damaged {
			res.Damaged++
		}
		if res.Files%1000 == 0 {
			o.Log("files restored", "files", res.Files, "of", c.Totals.Files)
		}
	}
	if err := <-listed; err != nil {
		return err
	}
	if res.Files != c.Totals.Files {
		return fmt.Errorf("%d files instead of %d", res.Files, c.Totals.Files)
	}
	return nil
}

func (o Restore) fetch(ctx context.Context, b format.Blob) ([]byte, error) {
	in, err := o.Snapshot.Open(ctx, b)
	if err != nil {
		return nil, err
	}
	defer func() { _ = in.Close() }()
	data, err := io.ReadAll(in)
	if data == nil {
		data = []byte{}
	}
	return data, err
}

func (o Restore) loadFile(ctx context.Context, tx pgx.Tx, f fetched) error {
	rows, err := tx.Query(ctx, `select tenant_id from blobs where sha256 = $1 order by tenant_id`, f.file.SHA256)
	if err != nil {
		return err
	}
	tenants, err := pgx.CollectRows(rows, pgx.RowTo[model.ID])
	if err != nil {
		return err
	}
	if len(tenants) == 0 {
		return errors.New("the file belongs to nobody")
	}
	var in io.Reader = bytes.NewReader(f.data)
	if f.data == nil {
		body, err := o.Snapshot.Open(ctx, f.file.Blob)
		if err != nil {
			return err
		}
		defer func() { _ = body.Close() }()
		in = body
	}
	for idx, buf := 0, make([]byte, min(blob.ChunkSize, f.file.Blob.PlainSize+1)); ; idx++ {
		n, err := io.ReadFull(in, buf)
		if n > 0 {
			if _, err := tx.Exec(ctx, `insert into blob_chunks (tenant_id, sha256, idx, data) values ($1, $2, $3, $4)`, pgx.QueryExecModeDescribeExec,
				tenants[0], f.file.SHA256, idx, buf[:n]); err != nil {
				return err
			}
		}
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			break
		}
		if err != nil {
			return err
		}
	}
	if len(tenants) == 1 {
		return nil
	}
	_, err = tx.Exec(ctx, `insert into blob_chunks (tenant_id, sha256, idx, data) select t::uuid, c.sha256, c.idx, c.data
		from blob_chunks c cross join unnest($3::text[]) t where c.tenant_id = $1 and c.sha256 = $2`, tenants[0], f.file.SHA256, texts(tenants[1:]))
	return err
}

func texts(ids []model.ID) []string {
	s := make([]string, len(ids))
	for i, id := range ids {
		s[i] = string(id)
	}
	return s
}
