package export

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/events"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/iso9660"
	"aktenfuchs/internal/jobs"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/tenancy"
)

const (
	jobKind = "export"

	jobTimeout  = 6 * time.Hour
	jobAttempts = 3
	keep        = 7 * 24 * time.Hour
	giveUp      = 2 * 24 * time.Hour // a job that never ended

	minVolume  = 1_000_000
	defaultISO = 4_700_000_000 // a DVD
	// maxInDatabase limits exports kept in the database, where there is no
	// directory for them.
	maxInDatabase = 2 << 30

	noDirectory = "This export needs AKTENFUCHS_EXPORT_DIR, a directory that web and worker share."
)

type payload struct {
	Export model.ID `json:"export"`
}

// module is the export as part of the server.
type module struct {
	app           *app.App
	maxInDatabase int64
	now           func() time.Time
}

func (m *module) register() {
	m.app.Handle("GET /exports", m.list)
	m.app.Handle("POST /exports", m.create)
	m.app.Handle("GET /exports/{id}/volumes/{n}", m.download, app.Streaming())
	m.app.Jobs.Handle(jobKind, jobs.HandlerOpts{Concurrency: 1, Timeout: jobTimeout, MaxAttempts: jobAttempts, OnDead: m.failed}, m.run)
	m.app.Jobs.Every("export.cleanup", time.Hour, m.cleanup)
}

// Whoever manages a tenant can take all of it away, so only they do exports.
func managed(ctx context.Context) []model.ID {
	a, _ := tenancy.For(ctx)
	return a.Admin
}

func (m *module) list(w http.ResponseWriter, r *http.Request) error {
	items := []model.Export{}
	err := m.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) (err error) {
		items, err = readExports(ctx, tx, `e.tenant_id = any ($1::uuid[])`, managed(ctx))
		return err
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, model.Page[model.Export]{Items: items, Total: len(items)})
}

func readExports(ctx context.Context, tx pgx.Tx, where string, args ...any) ([]model.Export, error) {
	rows, err := tx.Query(ctx, `select e.id, e.tenant_id, e.format, e.state, coalesce(e.error, ''), e.created_at, e.finished_at
		from exports e where `+where+` order by e.created_at desc, e.id limit 200`, args...)
	if err != nil {
		return nil, err
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (e model.Export, err error) {
		err = row.Scan(&e.ID, &e.TenantID, &e.Format, &e.State, &e.Error, &e.CreatedAt, &e.FinishedAt)
		return e, err
	})
	if err != nil {
		return nil, err
	}
	for i := range items {
		if items[i].Volumes, err = list[model.ExportVolume](ctx, tx, `select n, filename, size, from_year, to_year from export_volumes where export_id = $1 order by n`, items[i].ID); err != nil {
			return nil, err
		}
	}
	return items, nil
}

func (m *module) create(w http.ResponseWriter, r *http.Request) error {
	in, err := httpx.Decode[struct {
		TenantID   model.ID `json:"tenantId"`
		Format     string   `json:"format"`
		VolumeSize *int64   `json:"volumeSize"`
		ByYear     bool     `json:"byYear"`
	}](r)
	if err != nil {
		return err
	}
	var bad []string
	if in.TenantID == "" {
		bad = append(bad, "tenantId", "required")
	}
	if in.Format != formatZIP && in.Format != formatTar && in.Format != formatISO {
		bad = append(bad, "format", "invalid")
	}
	if in.VolumeSize != nil && *in.VolumeSize < minVolume {
		bad = append(bad, "volumeSize", "invalid")
	}
	if len(bad) > 0 {
		return httpx.Invalid(bad...)
	}
	actor, _ := tenancy.For(r.Context())
	if !actor.CanAdmin(in.TenantID) {
		return httpx.ErrNotFound
	}
	if in.VolumeSize == nil && in.Format == formatISO {
		in.VolumeSize = new(int64(defaultISO))
	}
	var out model.Export
	err = m.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		// One at a time per tenant; the lock ends with the transaction.
		if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended('aktenfuchs.export.' || $1, 0))`, string(in.TenantID)); err != nil {
			return err
		}
		var busy bool
		if err := tx.QueryRow(ctx, `select exists (select 1 from exports where tenant_id = $1 and state in ('queued', 'running'))`, in.TenantID).Scan(&busy); err != nil {
			return err
		}
		if busy {
			return httpx.ErrConflict.With("An export is being made already.")
		}
		id := model.NewID()
		if _, err := tx.Exec(ctx, `insert into exports (id, tenant_id, created_by, format, volume_size, by_year) values ($1, $2, $3, $4, $5, $6)`,
			id, in.TenantID, actor.UserID, in.Format, in.VolumeSize, in.ByYear); err != nil {
			return err
		}
		if err := jobs.Enqueue(ctx, tx, jobs.Spec{Kind: jobKind, Tenant: in.TenantID, Payload: payload{id}, DedupeKey: string(id)}); err != nil {
			return err
		}
		found, err := readExports(ctx, tx, `e.id = $1`, id)
		if err == nil {
			out = found[0]
		}
		return err
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusCreated, out)
}

func (m *module) download(w http.ResponseWriter, r *http.Request) error {
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return err
	}
	n, err := strconv.ParseInt(r.PathValue("n"), 10, 32)
	if err != nil {
		return httpx.ErrNotFound
	}
	var tenant model.ID
	var name, sum, path string
	var at time.Time
	err = m.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select v.tenant_id, v.filename, coalesce(v.sha256, ''), coalesce(v.path, ''), e.finished_at
			from export_volumes v join exports e on e.id = v.export_id
			where v.export_id = $1 and v.n = $2 and e.state = 'done' and v.tenant_id = any ($3::uuid[])`, id, n, managed(ctx)).Scan(&tenant, &name, &sum, &path, &at)
	})
	if err != nil {
		return err
	}
	var content io.ReadSeekCloser
	if sum != "" {
		content, err = m.app.Blobs.Open(r.Context(), tenant, sum)
	} else {
		content, err = m.openFile(path)
	}
	if err != nil {
		return err
	}
	defer func() { _ = content.Close() }()
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	h.Set("Cache-Control", "private, no-store")
	h.Set("ETag", fmt.Sprintf(`"%s-%d"`, id, n))
	http.ServeContent(w, r, name, at, content)
	return nil
}

func (m *module) openFile(path string) (io.ReadSeekCloser, error) {
	if m.app.Config.ExportDir == "" {
		return nil, httpx.ErrUnavailable.With("%s", noDirectory)
	}
	root, err := os.OpenRoot(m.app.Config.ExportDir)
	if err != nil {
		return nil, fmt.Errorf("AKTENFUCHS_EXPORT_DIR: %w", err)
	}
	defer func() { _ = root.Close() }()
	f, err := root.Open(filepath.FromSlash(path))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, httpx.ErrUnavailable.With("The file is not here. %s", noDirectory)
	}
	return f, err
}

// setState changes the export and tells the browsers. It returns false if the
// export is gone.
func (m *module) setState(ctx context.Context, tx pgx.Tx, id, tenant model.ID, state, problem string) (bool, error) {
	tag, err := tx.Exec(ctx, `update exports set state = $3, error = nullif($4, ''),
			finished_at = case when $3 in ('done', 'failed') then now() end where id = $1 and tenant_id = $2`, id, tenant, state, problem)
	if err != nil || tag.RowsAffected() == 0 {
		return false, err
	}
	shown := map[string]model.JobState{"running": model.JobRunning, "done": model.JobDone, "failed": model.JobDead}[state]
	return true, events.Publish(ctx, tx, events.Event{Type: events.TypeJob, Tenant: tenant, Data: model.JobEvent{ID: id, State: shown}})
}

// run writes all volumes. After a crash it starts from the beginning.
func (m *module) run(ctx context.Context, j jobs.Job) error {
	var in payload
	if err := j.Decode(&in); err != nil {
		return err
	}
	r := request{tenant: j.Tenant}
	err := m.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `select format, coalesce(volume_size, 0), by_year from exports where id = $1 and state <> 'done'`, in.Export).Scan(&r.format, &r.volumeSize, &r.byYear); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `delete from export_volumes where export_id = $1`, in.Export); err != nil {
			return err
		}
		_, err := m.setState(ctx, tx, in.Export, j.Tenant, "running", "")
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // deleted, or finished just before a crash
	}
	if err != nil {
		return err
	}
	err = m.write(ctx, in.Export, r)
	if errors.Is(err, errTooSmall) || errors.Is(err, errTooLarge) || errors.Is(err, iso9660.ErrFileTooLarge) || errors.Is(err, syscall.ENOSPC) || errors.Is(err, fs.ErrPermission) {
		return jobs.Permanent(err)
	}
	return err
}

var errTooLarge = errors.New("the export is too large for the database")

func (m *module) write(ctx context.Context, id model.ID, r request) error {
	p, err := newPlan(ctx, m.app, r)
	if err != nil {
		return err
	}
	defer p.close()

	dir := m.app.Config.TempDir
	inDatabase := m.app.Config.ExportDir == ""
	if inDatabase {
		var total int64
		for _, v := range p.volumes {
			total += v.size
		}
		if total > m.maxInDatabase {
			return fmt.Errorf("%w: %d MB, at most %d MB. %s The command \"aktenfuchs export\" works without it", errTooLarge, total/1e6, m.maxInDatabase/1e6, noDirectory)
		}
		if dir, err = os.MkdirTemp(dir, "aktenfuchs-export-*"); err != nil {
			return err
		}
		defer func() { _ = os.RemoveAll(dir) }()
	} else {
		dir = filepath.Join(m.app.Config.ExportDir, string(r.tenant), string(id))
		// There may be files of an attempt that crashed.
		if err := errors.Join(os.RemoveAll(dir), os.MkdirAll(dir, 0o700)); err != nil {
			return fmt.Errorf("AKTENFUCHS_EXPORT_DIR: %w", err)
		}
	}
	kept := false
	defer func() {
		if !kept && !inDatabase {
			_ = os.RemoveAll(dir)
		}
	}()
	for _, v := range p.volumes {
		if err := p.writeFile(ctx, v, dir); err != nil {
			return err
		}
		if err := m.store(ctx, id, p, v, dir, inDatabase); err != nil {
			return err
		}
	}
	problem := ""
	if n := len(p.damaged); n > 0 {
		m.app.Log.ErrorContext(ctx, "the export has damaged files; run aktenfuchs check", "export", id, "files", n)
		problem = fmt.Sprintf("%d stored files are damaged", n)
	}
	return m.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		ok, err := m.setState(ctx, tx, id, r.tenant, "done", problem)
		kept = ok && err == nil
		return err
	})
}

func (m *module) store(ctx context.Context, id model.ID, p *plan, v *volume, dir string, inDatabase bool) error {
	name := p.filename(v)
	var f *os.File
	if inDatabase {
		var err error
		if f, err = os.Open(filepath.Join(dir, name)); err != nil {
			return err
		}
		defer func() { _ = f.Close(); _ = os.Remove(f.Name()) }()
	}
	return m.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		sum := ""
		if f != nil {
			ref, err := m.app.Blobs.Put(ctx, tx, p.tenant, f)
			if err != nil {
				return err
			}
			sum = ref.SHA256
		}
		_, err := tx.Exec(ctx, `insert into export_volumes (tenant_id, export_id, n, filename, size, sha256, from_year, to_year)
			values ($1, $2, $3, $4, $5, nullif($6, ''), nullif($7, '')::smallint, nullif($8, '')::smallint)`,
			p.tenant, id, v.n, name, v.size, sum, v.from, v.to)
		return err
	})
}

func (m *module) failed(ctx context.Context, j jobs.Job, cause error) error {
	var in payload
	if err := j.Decode(&in); err != nil {
		return err
	}
	return m.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := m.setState(ctx, tx, in.Export, j.Tenant, "failed", cause.Error())
		return err
	})
}

// cleanup deletes exports after a week and those of deleted users, with their
// files, and what crashed attempts have left behind. With a deleted tenant its
// exports have gone from the database already.
func (m *module) cleanup(ctx context.Context) error {
	// The disk is read first: an export is in the database before it has a
	// directory, so whatever is found here and not there belongs to nobody.
	dirs, err := m.directories()
	if err != nil {
		return err
	}
	known := map[model.ID]bool{}
	pruned := false
	err = m.app.EachTenant(ctx, func(ctx context.Context, tenant model.ID) error {
		return m.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			now := m.now()
			if !pruned { // for all tenants at once
				if _, err := tx.Exec(ctx, `select app_prune_document_changes()`); err != nil {
					return err
				}
				pruned = true
			}
			if _, err := tx.Exec(ctx, `update exports set state = 'failed', error = 'the export has not ended', finished_at = now()
				where tenant_id = $1 and state in ('queued', 'running') and created_at < $2`, tenant, now.Add(-giveUp)); err != nil {
				return err
			}
			// Every export has a user until that user is deleted.
			gone, err := tx.Exec(ctx, `delete from exports where tenant_id = $1 and (finished_at < $2 or created_by is null)`, tenant, now.Add(-keep))
			if err != nil {
				return err
			}
			if gone.RowsAffected() > 0 { // the volumes in the database
				if _, err := tx.Exec(ctx, `select app_delete_orphan_blobs($1, '1 hour')`, tenant); err != nil {
					return err
				}
			}
			ids, err := list1(ctx, tx, `select id::text from exports where tenant_id = $1`, tenant)
			for _, id := range ids {
				known[model.ID(id)] = true
			}
			return err
		})
	})
	if err != nil {
		return err // without a complete list nothing is deleted from the disk
	}
	var errs []error
	for id, dir := range dirs {
		if !known[id] {
			errs = append(errs, os.RemoveAll(dir))
			_ = os.Remove(filepath.Dir(dir)) // only if it is empty
		}
	}
	return errors.Join(errs...)
}

// directories finds <tenant>/<export> on the disk. Everything with another name
// belongs to somebody else.
func (m *module) directories() (map[model.ID]string, error) {
	found := map[model.ID]string{}
	if m.app.Config.ExportDir == "" {
		return found, nil
	}
	tenants, err := os.ReadDir(m.app.Config.ExportDir)
	if errors.Is(err, fs.ErrNotExist) {
		return found, nil // e.g. on a process that never writes exports
	}
	if err != nil {
		return nil, err
	}
	for _, t := range tenants {
		if _, err := model.ParseID(t.Name()); err != nil || !t.IsDir() {
			continue
		}
		dir := filepath.Join(m.app.Config.ExportDir, t.Name())
		list, err := os.ReadDir(dir)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		for _, e := range list {
			if id, err := model.ParseID(e.Name()); err == nil && e.IsDir() {
				found[id] = filepath.Join(dir, e.Name())
			}
		}
	}
	return found, nil
}
