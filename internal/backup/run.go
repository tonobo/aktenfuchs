package backup

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/backup/format"
	"aktenfuchs/internal/backup/gfs"
	"aktenfuchs/internal/backup/keys"
	"aktenfuchs/internal/backup/target"
	"aktenfuchs/internal/db"
	"aktenfuchs/internal/export/names"
	"aktenfuchs/internal/model"
)

const (
	uploads      = 4 // at once
	filesPerPage = 200
	// The files that arrive while others are sent are copied to the disk within
	// the snapshot, up to this size.
	defaultDelta   = 512 << 20
	prepareRounds  = 5
	archiveVolume  = 2 << 30
	progressEvery  = 2 * time.Second
	proofBytes     = 8
	keepUnused     = 7 * 24 * time.Hour // uploads of runs that did not end
	readableTables = `select c.relname, has_table_privilege(c.oid, 'select') and exists (select 1 from pg_policy p where p.polrelid = c.oid
			and p.polname = 'backup_read' and p.polcmd = 'r' and pg_get_expr(p.polqual, p.polrelid) = 'true') and not exists (select 1 from pg_policy p
			where p.polrelid = c.oid and not p.polpermissive and p.polcmd in ('r', '*') and (p.polroles = '{0}' or $1::regrole = any (p.polroles))),
		array(select a.attname::text from pg_attribute a where a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped and a.attgenerated = '' order by a.attnum),
		array(select a.attname::text from pg_index i cross join lateral unnest(i.indkey) with ordinality k (n, at) join pg_attribute a on a.attrelid = c.oid and a.attnum = k.n
			where i.indrelid = c.oid and i.indisprimary order by k.at)
		from pg_class c where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p')
		and c.relname not in ('schema_migrations', 'restore_state') and c.relname not like 'backup\_%' order by c.relname`
)

// run makes one snapshot at one target.
type run struct {
	*service
	t      Target
	store  target.Target
	pair   keys.Public
	sign   ed25519.PrivateKey
	log    func(msg string, args ...any)
	known  map[string]object // parts and lists by their plain content
	added  atomic.Int64      // bytes sent
	keep   map[string]bool   // snapshots to keep, once there is a new one
	told   time.Time
	toldMu sync.Mutex
	// unlocked is set when the target did not lock something. Then the last test
	// is out of date.
	unlocked atomic.Bool
}

// step lets tests stop a run in the middle.
func (s *service) step(name string) error {
	if s.hook != nil {
		return s.hook(name)
	}
	return nil
}

func (r *run) lockUntil(yearly bool) time.Time {
	if !r.t.locks() {
		return time.Time{}
	}
	return r.now().UTC().Add(time.Duration(r.t.lockDays(yearly)) * 24 * time.Hour).Truncate(time.Second)
}

func (t Target) lockDays(yearly bool) int {
	if yearly && t.YearLockDays != nil {
		return max(t.LockDays, *t.YearLockDays)
	}
	return t.LockDays
}

// progress tells the status page how far the run is.
func (r *run) progress(ctx context.Context, phase string, done, total int64) {
	r.toldMu.Lock()
	defer r.toldMu.Unlock()
	if done != 0 && done != total && time.Since(r.told) < progressEvery {
		return
	}
	r.told = time.Now()
	if err := r.exec(ctx, `update backup_targets set progress = $2 where id = $1`, r.t.ID, db.JSON(Progress{phase, done, total, r.now().UTC()})); err != nil && ctx.Err() == nil {
		r.log("store progress", "err", err)
	}
}

// snapshot makes a snapshot. What was stored by a run that stopped in the middle
// is not sent again.
func (r *run) snapshot(ctx context.Context) error {
	if err := r.forgetUnfinished(ctx); err != nil {
		return err
	}
	if err := r.storeSlots(ctx); err != nil {
		return during("store the keys", err)
	}
	if err := r.loadKnown(ctx); err != nil {
		return err
	}
	var taken *copied
	for round := 1; taken == nil; round++ {
		if err := r.sendFiles(ctx); err != nil {
			return during("send files", err)
		}
		if err := r.step("files"); err != nil {
			return err
		}
		var err error
		if taken, err = r.copyDatabase(ctx, round == prepareRounds); err != nil {
			return err
		}
	}
	defer taken.spool.close()
	if err := r.step("copied"); err != nil {
		return err
	}
	return r.finish(ctx, taken)
}

// forgetUnfinished hides what a killed run may have left half done. A manifest
// stays until there is a new one, see hideOrphans.
func (r *run) forgetUnfinished(ctx context.Context) error {
	var left []string
	if err := r.system(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select name from backup_objects where target_id = $1 and stored_at is null and not starts_with(name, $2)`, r.t.ID, format.SnapshotDir)
		if err != nil {
			return err
		}
		left, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	}); err != nil {
		return err
	}
	for _, name := range left {
		if err := r.store.Hide(ctx, name); err != nil && !errors.Is(err, target.ErrNotFound) {
			return during("tidy up", err)
		}
		if err := r.exec(ctx, `delete from backup_objects where target_id = $1 and name = $2`, r.t.ID, name); err != nil {
			return err
		}
	}
	return nil
}

// send stores an object and remembers it. The row comes first, so that nothing
// is stored that nobody knows about. An object that the target did not lock is
// remembered, too: it is locked before a manifest names it, and not sent again
// if that takes more than one attempt.
func (r *run) send(ctx context.Context, name, file string, gz bool, until time.Time, open func() (io.Reader, func() format.Blob, error)) (o object, err error) {
	if err := r.system(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `insert into backup_objects (target_id, pair_id, name) values ($1, $2, $3) returning id`, r.t.ID, r.pair.ID(), name).Scan(&o.id)
	}); err != nil {
		return o, err
	}
	in, blob, err := open()
	if err != nil {
		return o, err
	}
	v, locked, err := target.Store(ctx, r.store, name, in, until)
	if err = r.noteUnlocked(name, err); err != nil {
		return o, err
	}
	o.blob, o.file, o.version, o.tag, o.until = blob(), file, v.ID, v.Tag, locked
	o.blob.Name = name
	if v.Size != o.blob.Size {
		return o, fmt.Errorf("%s: %d bytes were stored instead of %d", name, v.Size, o.blob.Size)
	}
	r.added.Add(v.Size)
	return o, r.exec(ctx, `update backup_objects set content = $2, file = nullif($3, ''), gzip = $4, size = $5, sha256 = $6, plain_size = $7, version = $8, tag = $9,
		locked_until = $10, lock_checked_at = $11, stored_at = now() where id = $1`, o.id, o.blob.PlainSHA256, file, o.blob.GZip, o.blob.Size, o.blob.SHA256, o.blob.PlainSize, v.ID, v.Tag,
		orNull(locked), r.now())
}

// noteUnlocked logs that something is stored without its lock. All other errors
// stay.
func (r *run) noteUnlocked(name string, err error) error {
	var le *target.LockError
	if !errors.As(err, &le) {
		return err
	}
	r.unlocked.Store(true)
	r.log("the target did not lock an object", "object", name, "err", le.Err)
	return nil
}

func orNull(t time.Time) *time.Time {
	if t.Unix() <= 0 { // the database gives 1970 for none
		return nil
	}
	return &t
}

// plain stores bytes as they are, for what must be readable without a key.
func (r *run) plain(ctx context.Context, name string, b []byte, until time.Time) (object, error) {
	return r.send(ctx, name, "", false, until, func() (io.Reader, func() format.Blob, error) {
		return bytes.NewReader(b), func() format.Blob {
			sum := format.Checksum(b)
			return format.Blob{Object: format.Object{Size: int64(len(b)), SHA256: sum}, PlainSize: int64(len(b)), PlainSHA256: sum}
		}, nil
	})
}

// storeSlots brings the sealed key pair to the target, for every recovery key.
func (r *run) storeSlots(ctx context.Context) error {
	type slot struct {
		pair, recovery string
		sealed         []byte
	}
	var missing []slot
	if err := r.system(ctx, func(ctx context.Context, tx pgx.Tx) error {
		// Older key pairs count as long as a snapshot uses them: a new recovery
		// key opens those, too.
		rows, err := tx.Query(ctx, `select pair_id, recovery_id, sealed from backup_slots s where (pair_id = $2
				or exists (select 1 from backup_snapshots b where b.target_id = $1 and b.pair_id = s.pair_id))
			and not exists (select 1 from backup_objects o where o.target_id = $1 and o.name = 'keys/' || s.pair_id || '/' || s.recovery_id || '.json' and not o.bad)
			order by 1, 2`, r.t.ID, r.pair.ID())
		if err != nil {
			return err
		}
		missing, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (s slot, err error) { return s, row.Scan(&s.pair, &s.recovery, &s.sealed) })
		return err
	}); err != nil || len(missing) == 0 {
		return err
	}
	pairs, err := r.pairs(ctx)
	if err != nil {
		return err
	}
	for _, s := range missing {
		b, err := json.Marshal(keys.NewSlot(pairs[s.pair], s.recovery, s.sealed))
		if err != nil {
			return err
		}
		name := format.SlotName(s.pair, s.recovery)
		if err := r.exec(ctx, `delete from backup_objects where target_id = $1 and name = $2 and bad`, r.t.ID, name); err != nil {
			return err
		}
		if _, err := r.plain(ctx, name, b, r.lockUntil(true)); err != nil {
			return err
		}
	}
	return nil
}

func (r *run) loadKnown(ctx context.Context) error {
	r.known = map[string]object{}
	return r.system(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select `+objectColumns+` from backup_objects o where o.target_id = $1 and o.pair_id = $2 and o.file is null
			and o.stored_at is not null and not o.bad and starts_with(o.name, $3) order by o.id`, r.t.ID, r.pair.ID(), format.ObjectDir)
		if err != nil {
			return err
		}
		var o object
		_, err = pgx.ForEachRow(rows, o.fields(), func() error { r.known[o.blob.PlainSHA256] = o; return nil })
		return err
	})
}

// fileSQL is the best object for a stored file f.sha256: with the right content
// if there is one.
const fileSQL = `select ` + objectColumns + ` from backup_objects o where o.target_id = $1 and o.pair_id = $2 and o.file = f.sha256
	and o.stored_at is not null and not o.bad order by (o.content = o.file) desc, o.id desc limit 1`

type missingFile struct {
	sha     string
	size    int64
	tenants []model.ID
	damaged string // content of the object there is, which was damaged
}

// missingFiles lists files without a sound object after a checksum.
func (r *run) missingFiles(ctx context.Context, tx pgx.Tx, after string, limit int) (list []missingFile, err error) {
	rows, err := tx.Query(ctx, `select f.sha256, max(b.size), array_agg(distinct f.tenant_id::text), coalesce(max(o.content), '')
		from document_files f join blobs b using (tenant_id, sha256)
		left join lateral (select o.content from backup_objects o where o.target_id = $1 and o.pair_id = $2 and o.file = f.sha256
			and o.stored_at is not null and not o.bad order by (o.content = o.file) desc, o.id desc limit 1) o on true
		where f.sha256 > $3 and o.content is distinct from f.sha256 group by f.sha256 order by f.sha256 limit $4`, r.t.ID, r.pair.ID(), after, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (m missingFile, err error) {
		var tenants []string
		err = row.Scan(&m.sha, &m.size, &tenants, &m.damaged)
		for _, t := range tenants {
			m.tenants = append(m.tenants, model.ID(t))
		}
		return m, err
	})
}

// sendFiles stores the files that are not at the target yet, outside of the
// snapshot. That may take hours the first time.
func (r *run) sendFiles(ctx context.Context) error {
	var total, done atomic.Int64
	if err := r.system(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var n int64
		err := tx.QueryRow(ctx, `select count(*) from (select distinct sha256 from document_files) f where not exists (select 1 from backup_objects o
			where o.target_id = $1 and o.pair_id = $2 and o.file = f.sha256 and o.stored_at is not null and not o.bad)`, r.t.ID, r.pair.ID()).Scan(&n)
		total.Store(n)
		return err
	}); err != nil {
		return err
	}
	for after := ""; ; {
		var list []missingFile
		if err := r.system(ctx, func(ctx context.Context, tx pgx.Tx) (err error) {
			list, err = r.missingFiles(ctx, tx, after, filesPerPage)
			return err
		}); err != nil {
			return err
		}
		if len(list) == 0 {
			return nil
		}
		after = list[len(list)-1].sha
		if err := parallel(ctx, uploads, list, func(ctx context.Context, m missingFile) error {
			defer func() { r.progress(ctx, "files", done.Add(1), total.Load()) }()
			return r.sendFile(ctx, m)
		}); err != nil {
			return err
		}
	}
}

func (r *run) sendFile(ctx context.Context, m missingFile) error {
	tenant, sound, err := r.soundCopy(ctx, nil, m.sha, m.tenants)
	if err != nil {
		return err
	}
	if !sound {
		if m.damaged != "" {
			return nil // it is there as it is
		}
		r.log("a stored file is damaged; it is backed up as it is", "sha256", m.sha, "tenant", tenant)
	}
	_, err = r.send(ctx, format.NewObjectName(), m.sha, false, r.lockUntil(false), func() (io.Reader, func() format.Blob, error) {
		in := &stored{ctx: ctx, s: r.service, tenant: tenant, sha: m.sha}
		if sound {
			in.whole = sha256.New()
		}
		e, err := format.Encrypt(r.pair, in)
		if err != nil {
			return nil, nil, err
		}
		return e, func() format.Blob { return e.Blob("") }, nil
	})
	if errors.Is(err, errCut) {
		// If somebody else has the file, it comes with the copy of the database.
		r.log("a file was deleted while it was sent", "sha256", m.sha)
		return nil
	}
	if err == nil {
		err = r.step("file")
	}
	return err
}

// copied is what the snapshot of the database has, partly in the spool.
type copied struct {
	spool    *spool
	at       time.Time
	contents format.Contents
	refs     map[string]format.Blob // everything the snapshot needs, by name
	schema   string
	trashed  int
	changed  int
	delta    int64
}

// copyDatabase reads everything at one moment and writes what is new to the
// spool, encrypted. It waits for nothing but the disk, because a long
// transaction keeps the database from cleaning up. If too many files have
// arrived since they were sent, it returns nil.
func (r *run) copyDatabase(ctx context.Context, last bool) (c *copied, err error) {
	sp, err := newSpool(r.app.Config.TempDir, r.pair)
	if err != nil {
		return nil, during("temporary file", err)
	}
	defer func() {
		if c == nil {
			sp.close()
		}
	}()
	r.progress(ctx, "tables", 0, 0)
	out := &copied{spool: sp, refs: map[string]format.Blob{}, at: r.now().UTC().Truncate(time.Microsecond)}
	start := time.Now()
	more := false
	err = r.app.DB.Snapshot(ctx, func(ctx context.Context, tx pgx.Tx) error {
		fresh, err := r.missingFiles(ctx, tx, "", 1<<30)
		if err != nil {
			return err
		}
		fresh = slices.DeleteFunc(fresh, func(m missingFile) bool { return m.damaged != "" })
		for _, m := range fresh {
			out.delta += m.size
		}
		if more = out.delta > r.maxDelta && !last; more {
			return nil
		}
		delta := map[string]format.File{}
		for _, m := range fresh {
			tenant, sound, err := r.soundCopy(ctx, tx, m.sha, m.tenants)
			if err != nil {
				return err
			}
			b, err := sp.add(&stored{ctx: ctx, s: r.service, tx: tx, tenant: tenant, sha: m.sha}, m.sha)
			if err != nil {
				return err
			}
			delta[m.sha] = format.File{SHA256: m.sha, Damaged: !sound, Blob: b}
		}
		if err := r.copyTables(ctx, tx, out); err != nil {
			return err
		}
		if err := r.copyFileList(ctx, tx, out, delta); err != nil {
			return during("list of files", err)
		}
		if err := r.copyIndex(ctx, tx, out, delta); err != nil {
			return during("list of documents", err)
		}
		return tx.QueryRow(ctx, `select count(*) filter (where status = 'trashed'), count(*) filter (where added_at <= p.at and updated_at > p.at)
			from documents, (select coalesce((select max(created_at) from backup_snapshots where target_id = $1), now()) as at) p`, r.t.ID).Scan(&out.trashed, &out.changed)
	})
	if err != nil {
		return nil, during("copy the database", err)
	}
	if more {
		r.log("many new files; sending them before the snapshot", "bytes", out.delta)
		return nil, nil //nolint:nilnil // not yet
	}
	r.log("database copied", "took", time.Since(start), "spool", sp.size)
	return out, nil
}

// part returns the object with this text, in the spool if it is new.
func (r *run) part(c *copied, plain []byte) (format.Blob, error) {
	sum := format.Checksum(plain)
	o, ok := r.known[sum]
	if !ok {
		b, err := c.spool.addText(plain)
		if err != nil {
			return b, err
		}
		o = object{blob: b}
		r.known[sum] = o
	}
	c.refs[o.blob.Name] = o.blob
	return o.blob, nil
}

func (r *run) copyTables(ctx context.Context, tx pgx.Tx, c *copied) error {
	type table struct {
		name     string
		readable bool
		columns  []string
		key      []string
	}
	rows, err := tx.Query(ctx, readableTables, string(db.Backup))
	if err != nil {
		return err
	}
	tables, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (t table, err error) {
		return t, row.Scan(&t.name, &t.readable, &t.columns, &t.key)
	})
	if err != nil {
		return err
	}
	for _, t := range tables {
		// A table that the role cannot read in full must never be missing in
		// silence.
		if !t.readable {
			return fmt.Errorf("table %s has no policy for backups; create tables with app_protect", t.name)
		}
		if t.name == "blob_chunks" {
			continue // these are the files
		}
		out := format.Table{Name: t.name, Columns: t.columns, Parts: []format.Blob{}}
		quoted := make([]string, len(t.columns))
		for i, col := range t.columns {
			quoted[i] = pgx.Identifier{col}.Sanitize()
		}
		order := make([]string, len(t.key))
		for i, col := range t.key {
			order[i] = pgx.Identifier{col}.Sanitize()
		}
		if len(order) == 0 {
			order = quoted
		}
		split := splitter{header: []byte(strings.Join(quoted, ",") + "\n"), csv: true, emit: func(plain []byte) error {
			b, err := r.part(c, plain)
			out.Parts = append(out.Parts, b)
			return err
		}}
		tag, err := tx.Conn().PgConn().CopyTo(ctx, &split, fmt.Sprintf(`copy (select %s from %s order by %s) to stdout (format csv)`,
			strings.Join(quoted, ", "), pgx.Identifier{t.name}.Sanitize(), strings.Join(order, ", ")))
		if err == nil {
			err = split.flush()
		}
		if err != nil {
			return during("table "+t.name, err)
		}
		if out.Rows = split.rows; out.Rows != tag.RowsAffected() {
			return fmt.Errorf("table %s: %d rows instead of %d", t.name, out.Rows, tag.RowsAffected())
		}
		c.contents.Tables = append(c.contents.Tables, out)
	}
	rows, err = tx.Query(ctx, `select name, checksum from schema_migrations order by name`)
	if err != nil {
		return err
	}
	c.contents.Migrations, err = pgx.CollectRows(rows, pgx.RowToStructByPos[format.Migration])
	if err == nil && len(c.contents.Migrations) > 0 {
		c.schema = c.contents.Migrations[len(c.contents.Migrations)-1].Name
	}
	return err
}

// list writes JSON lines to parts.
func (r *run) list(c *copied, into *[]format.Blob) (add func(v any) error, flush func() error) {
	split := &splitter{emit: func(plain []byte) error {
		b, err := r.part(c, plain)
		*into = append(*into, b)
		return err
	}}
	return func(v any) error {
		b, err := model.MarshalJSON(v)
		if err == nil {
			_, err = split.Write(append(b, '\n'))
		}
		return err
	}, split.flush
}

func (r *run) copyFileList(ctx context.Context, tx pgx.Tx, c *copied, delta map[string]format.File) error {
	c.contents.Files = []format.Blob{}
	add, flush := r.list(c, &c.contents.Files)
	rows, err := tx.Query(ctx, `select f.sha256, o.* from (select distinct sha256 from document_files) f left join lateral (`+fileSQL+`) o on true order by f.sha256`,
		r.t.ID, r.pair.ID())
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var sha string
		var f format.File
		values, err := rows.Values()
		if err != nil {
			return err
		}
		if sha, _ = values[0].(string); values[1] == nil {
			ok := false
			if f, ok = delta[sha]; !ok {
				return fmt.Errorf("file %s is not at the target", sha)
			}
		} else {
			var o object
			if err := rows.Scan(append([]any{&sha}, o.fields()...)...); err != nil {
				return err
			}
			f = format.File{SHA256: sha, Damaged: o.blob.PlainSHA256 != sha, Blob: o.blob}
		}
		c.refs[f.Blob.Name] = f.Blob
		if c.contents.Totals.Files++; f.Damaged {
			c.contents.Totals.Damaged++
		}
		if err := add(f); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return flush()
}

// copyIndex writes the list that finds documents without a database.
func (r *run) copyIndex(ctx context.Context, tx pgx.Tx, c *copied, delta map[string]format.File) error {
	c.contents.Documents = []format.Blob{}
	add, flush := r.list(c, &c.contents.Documents)
	rows, err := tx.Query(ctx, `select d.id::text, d.tenant_id::text, t.name, d.title, coalesce(d.doc_date::text, ''), d.added_at, (d.added_at at time zone $3)::date::text,
			coalesce(d.correspondent_name, ''), coalesce(d.category_name, ''), d.status, coalesce((select jsonb_agg(jsonb_build_object('role', f.role, 'version', f.version,
				'filename', f.filename, 'mime', f.mime, 'damaged', o.content <> f.sha256, 'protection', coalesce(nullif(f.protection, 'none'), ''), 'blob', case when o.name is null then jsonb_build_object('plainSha256', f.sha256)
				else jsonb_build_object('name', o.name, 'size', o.size, 'sha256', o.sha256, 'plainSize', o.plain_size, 'plainSha256', o.content) end)
				order by array_position(array['original', 'archive', 'rendered', 'thumbnail'], f.role))
			from (select distinct on (role) role, version, filename, mime, sha256, protection from document_files where document_id = d.id and role <> 'page_image'
				order by role, version desc) f
			left join lateral (select o.name, o.size, o.sha256, o.plain_size, o.content from backup_objects o where o.target_id = $1 and o.pair_id = $2
				and o.file = f.sha256 and o.stored_at is not null and not o.bad order by (o.content = o.file) desc, o.id desc limit 1) o on true), '[]')::text
		from documents d join tenants t on t.id = d.tenant_id order by d.id`, r.t.ID, r.pair.ID(), db.LocalZone())
	if err != nil {
		return err
	}
	var d format.Document
	var files string
	if _, err := pgx.ForEachRow(rows, []any{&d.ID, &d.TenantID, &d.Tenant, &d.Title, &d.Date, &d.AddedAt, &d.Added, &d.Sender, &d.Category, &d.Status, &files}, func() error {
		d.Files = nil
		if err := json.Unmarshal([]byte(files), &d.Files); err != nil {
			return err
		}
		for i, f := range d.Files {
			if f.Blob.Name == "" {
				d.Files[i].Blob, d.Files[i].Damaged = delta[f.Blob.PlainSHA256].Blob, delta[f.Blob.PlainSHA256].Damaged
			}
		}
		c.contents.Totals.Documents++
		return add(d)
	}); err != nil {
		return err
	}
	return flush()
}

// finish sends the spool and writes the manifest at the very end.
func (r *run) finish(ctx context.Context, c *copied) error {
	old, err := r.snapshots(ctx)
	if err != nil {
		return err
	}
	yearly := !slices.ContainsFunc(old, func(s snapshot) bool {
		return s.yearly && !s.bad && s.at.In(r.loc).Year() == c.at.In(r.loc).Year()
	})
	// An attempt can fail until the very end and is made again every hour. So
	// nothing gets the long lock of a yearly archive before the manifest is next.
	until := r.lockUntil(false)
	var done atomic.Int64
	if err := parallel(ctx, uploads, c.spool.items, func(ctx context.Context, i spooled) error {
		_, err := r.send(ctx, i.blob.Name, i.file, i.blob.GZip, until, func() (io.Reader, func() format.Blob, error) {
			return c.spool.open(i), func() format.Blob { return i.blob }, nil
		})
		r.progress(ctx, "upload", done.Add(1), int64(len(c.spool.items)))
		if err == nil {
			err = r.step("part")
		}
		return err
	}); err != nil {
		return during("send the database", err)
	}
	if yearly {
		if err := r.archives(ctx, c, until); err != nil {
			return during("yearly archive", err)
		}
	}

	proof := make([]byte, proofBytes)
	_, _ = rand.Read(proof)
	c.contents.Proof = fmt.Sprintf("%X-%X-%X-%X", proof[:2], proof[2:4], proof[4:6], proof[6:])
	c.contents.Address, c.contents.SecretKey = r.app.Config.BaseURL, base64.StdEncoding.EncodeToString(r.app.Config.SecretKey)
	raw, err := json.Marshal(c.contents)
	if err != nil {
		return err
	}
	contents, err := r.sendText(ctx, raw, until)
	if err != nil {
		return during("send the contents", err)
	}
	c.refs[contents.blob.Name] = contents.blob

	m := format.Manifest{ID: format.NewSnapshotID(c.at), CreatedAt: c.at, App: app.Version, Schema: c.schema, Pair: r.pair.ID(), Yearly: yearly,
		Kept: []format.Ref{}, ObjectCount: len(c.refs), Contents: contents.blob}
	ids, lists, bytes, err := r.objectLists(ctx, c, until)
	if err != nil {
		return during("list of objects", err)
	}
	m.Objects, m.Bytes = lists, bytes

	all := []gfs.Snapshot{{ID: m.ID, At: c.at}}
	for _, s := range old {
		all = append(all, gfs.Snapshot{ID: s.id, At: s.at, Damaged: s.bad})
	}
	keep := gfs.Keep(all, r.t.policy(), r.loc)
	keep[m.ID] = true
	for _, s := range old {
		if keep[s.id] {
			m.Kept = append(m.Kept, format.Ref{ID: s.id, SHA256: s.sha256})
		}
	}
	removed := 0
	if len(old) > 0 {
		last := old[len(old)-1]
		m.Previous = &format.Ref{ID: last.id, SHA256: last.sha256}
		if removed, err = r.removedFiles(ctx, last, ids); err != nil {
			return err
		}
	}
	if err := r.step("manifest"); err != nil {
		return err
	}
	if err := r.keepLocked(ctx, ids, r.t.lockDays(yearly)); err != nil {
		return during("make locks longer", err)
	}
	signed, err := format.Sign(m, r.sign)
	if err != nil {
		return err
	}
	head, err := r.plain(ctx, format.ManifestName(m.ID), signed, r.lockUntil(yearly))
	if err != nil {
		return during("store the manifest", err)
	}
	if err := r.step("stored"); err != nil {
		return err
	}
	now := snapshot{id: m.ID, at: c.at, files: c.contents.Totals.Files, documents: c.contents.Totals.Documents, trashed: c.trashed, removed: removed, changed: c.changed}
	unusual := unusual(now, old)
	if unusual != "" {
		r.log("far more changes than usual", "detail", unusual)
	}
	err = r.system(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into backup_snapshots (target_id, id, pair_id, created_at, yearly, sha256, size, version, locked_until, objects, bytes, added_bytes,
				documents, files, damaged, trashed, removed_files, changed_documents, unusual, proof_hash)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, nullif($19, ''), $20)`,
			r.t.ID, m.ID, m.Pair, c.at, yearly, head.blob.SHA256, head.blob.Size, head.version, orNull(head.until), ids, bytes, r.added.Load(),
			now.documents, now.files, c.contents.Totals.Damaged, now.trashed, now.removed, now.changed, unusual, format.Checksum([]byte(c.contents.Proof))); err != nil {
			return err
		}
		// From here on the row of the snapshot stands for its manifest.
		if _, err := tx.Exec(ctx, `delete from backup_objects where id = $1`, head.id); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update backup_targets set last_ok_at = $2, last_error = null, last_error_at = null, next_try_at = null, progress = null,
			requested_at = case when requested_at > started_at then requested_at end where id = $1`, r.t.ID, r.now())
		return err
	})
	if err == nil {
		r.keep = keep
	}
	return err
}

func (r *run) sendText(ctx context.Context, plain []byte, until time.Time) (object, error) {
	sp, err := newSpool(r.app.Config.TempDir, r.pair)
	if err != nil {
		return object{}, err
	}
	defer sp.close()
	b, err := sp.addText(plain)
	if err != nil {
		return object{}, err
	}
	return r.send(ctx, b.Name, "", true, until, func() (io.Reader, func() format.Blob, error) {
		return sp.open(sp.items[0]), func() format.Blob { return b }, nil
	})
}

// archives adds a readable export of every tenant.
func (r *run) archives(ctx context.Context, c *copied, until time.Time) error {
	ids, err := r.app.DB.TenantIDs(ctx)
	if err != nil {
		return err
	}
	tenants := map[model.ID]string{}
	if err := r.system(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select id, name from tenants`)
		if err != nil {
			return err
		}
		var id model.ID
		var name string
		_, err = pgx.ForEachRow(rows, []any{&id, &name}, func() error { tenants[id] = name; return nil })
		return err
	}); err != nil {
		return err
	}
	year := c.at.In(r.loc).Year()
	before, err := r.archivesBefore(ctx, year)
	if err != nil {
		return err
	}
	taken := map[string]bool{}
	for i, id := range ids {
		r.progress(ctx, "archive", int64(i), int64(len(ids)))
		dir := names.Cut(tenants[id], names.Normal.Title)
		if dir == "" || taken[strings.ToLower(dir)] {
			dir = strings.Trim(dir+"-"+string(id[max(0, len(id)-6):]), "-")
		}
		taken[strings.ToLower(dir)] = true
		parts := before[id]
		if len(parts) == 0 {
			if parts, err = r.archiveOf(ctx, id, year, until); err != nil {
				return err
			}
		}
		for _, a := range parts {
			c.refs[a.blob.Name] = a.blob
			c.contents.Archives = append(c.contents.Archives, format.Archive{TenantID: string(id), Tenant: tenants[id], Filename: dir + "/" + a.Filename, Blob: a.blob,
				Documents: a.Documents, Damaged: a.Damaged})
		}
		if err := r.step("archive"); err != nil {
			return err
		}
	}
	return nil
}

// archived is a part of the archive of one tenant, as its row describes it.
type archived struct {
	Year      int      `json:"year"`
	Tenant    model.ID `json:"tenant"`
	Filename  string   `json:"filename"`
	Documents int      `json:"documents"`
	Damaged   int      `json:"damaged"`

	id   int64
	blob format.Blob
}

// archivesBefore returns the archives of attempts that failed later. They are a
// few days old at most, and a tenant has all parts or none.
func (r *run) archivesBefore(ctx context.Context, year int) (byTenant map[model.ID][]archived, err error) {
	byTenant = map[model.ID][]archived{}
	err = r.system(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select `+objectColumns+`, o.archive::text from backup_objects o where o.target_id = $1 and o.pair_id = $2 and o.stored_at > $3 and not o.bad
			and (o.archive ->> 'year')::int = $4 and not exists (select 1 from backup_snapshots s where s.target_id = $1 and o.id = any (s.objects)) order by o.id`,
			r.t.ID, r.pair.ID(), r.now().Add(-keepUnused), year)
		if err != nil {
			return err
		}
		var o object
		var raw string
		_, err = pgx.ForEachRow(rows, append(o.fields(), &raw), func() error {
			var a archived
			if err := json.Unmarshal([]byte(raw), &a); err != nil {
				return err
			}
			a.blob = o.blob
			byTenant[a.Tenant] = append(byTenant[a.Tenant], a)
			return nil
		})
		return err
	})
	return byTenant, err
}

// archiveOf exports a tenant. Once everything is there, the parts are marked, so
// that the next attempt can use them.
func (r *run) archiveOf(ctx context.Context, id model.ID, year int, until time.Time) ([]archived, error) {
	w := &archiveWriter{r: r, ctx: ctx, until: until}
	res, err := r.app.Services.Exporter().Export(ctx, model.ExportRequest{Tenant: id, VolumeSize: archiveVolume}, w.create)
	if err != nil {
		w.abort()
		return nil, err
	}
	for i := range w.done {
		w.done[i].Year, w.done[i].Tenant = year, id
	}
	if len(w.done) > 0 {
		w.done[0].Documents, w.done[0].Damaged = res.Documents, res.Damaged
	}
	return w.done, r.system(ctx, func(ctx context.Context, tx pgx.Tx) error {
		for _, a := range w.done {
			if _, err := tx.Exec(ctx, `update backup_objects set archive = $2 where id = $1`, a.id, db.JSON(a)); err != nil {
				return err
			}
		}
		return nil
	})
}

// archiveWriter sends each part of an export while it is written.
type archiveWriter struct {
	r     *run
	ctx   context.Context
	until time.Time
	open  *archivePart
	done  []archived
}

type archivePart struct {
	*io.PipeWriter
	w    *archiveWriter
	name string
	res  chan error
	id   int64
	blob format.Blob
}

func (w *archiveWriter) create(name string) (io.WriteCloser, error) {
	in, out := io.Pipe()
	p := &archivePart{PipeWriter: out, w: w, name: name, res: make(chan error, 1)}
	w.open = p
	go func() {
		o, err := w.r.send(w.ctx, format.NewObjectName(), "", false, w.until, func() (io.Reader, func() format.Blob, error) {
			e, err := format.Encrypt(w.r.pair, in)
			if err != nil {
				return nil, nil, err
			}
			return e, func() format.Blob { return e.Blob("") }, nil
		})
		p.id, p.blob = o.id, o.blob
		_ = in.CloseWithError(errors.Join(err, io.ErrClosedPipe))
		p.res <- err
	}()
	return p, nil
}

func (p *archivePart) Close() error {
	_ = p.PipeWriter.Close()
	p.w.open = nil
	err := <-p.res
	if err == nil {
		p.w.done = append(p.w.done, archived{Filename: p.name, id: p.id, blob: p.blob})
	}
	return err
}

func (w *archiveWriter) abort() {
	if w.open != nil {
		_ = w.open.CloseWithError(errors.New("the export failed"))
		_ = <-w.open.res //nolint:staticcheck // the first error is the one that counts
	}
}

// objectLists writes the public lists of all objects. They are in the order in
// which the objects came, so most parts are those of the last snapshot.
func (r *run) objectLists(ctx context.Context, c *copied, until time.Time) (ids []int64, lists []format.Object, bytes int64, err error) {
	wanted := make([]string, 0, len(c.refs))
	for name := range c.refs {
		wanted = append(wanted, name)
	}
	var texts [][]byte
	split := splitter{emit: func(plain []byte) error { texts = append(texts, slices.Clone(plain)); return nil }}
	if err := r.system(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select `+objectColumns+` from backup_objects o where o.target_id = $1 and o.name = any ($2) and o.stored_at is not null order by o.id`, r.t.ID, wanted)
		if err != nil {
			return err
		}
		var o object
		_, err = pgx.ForEachRow(rows, o.fields(), func() error {
			if c.refs[o.blob.Name] != o.blob {
				return fmt.Errorf("%s has changed", o.blob.Name)
			}
			ids = append(ids, o.id)
			bytes += o.blob.Size
			line, err := json.Marshal(o.blob.Object)
			if err == nil {
				_, err = split.Write(append(line, '\n'))
			}
			return err
		})
		return err
	}); err != nil {
		return nil, nil, 0, err
	}
	if len(ids) != len(c.refs) {
		return nil, nil, 0, fmt.Errorf("%d of %d objects are not stored", len(c.refs)-len(ids), len(c.refs))
	}
	if err := split.flush(); err != nil {
		return nil, nil, 0, err
	}
	for _, text := range texts {
		o, ok := r.known[format.Checksum(text)]
		if !ok {
			if o, err = r.plain(ctx, format.NewObjectName(), text, until); err != nil {
				return nil, nil, 0, err
			}
		}
		ids = append(ids, o.id)
		bytes += o.blob.Size
		lists = append(lists, o.blob.Object)
	}
	slices.Sort(ids)
	return slices.Compact(ids), lists, bytes, nil
}

func parallel[T any](ctx context.Context, n int, list []T, fn func(context.Context, T) error) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	work := make(chan T)
	var wg sync.WaitGroup
	for range n {
		wg.Go(func() {
			for v := range work {
				if ctx.Err() != nil {
					continue
				}
				if err := fn(ctx, v); err != nil {
					cancel(err)
				}
			}
		})
	}
	for _, v := range list {
		if ctx.Err() != nil {
			break
		}
		work <- v
	}
	close(work)
	wg.Wait()
	return context.Cause(ctx)
}
