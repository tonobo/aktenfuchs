package integrity

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/blob"
	"aktenfuchs/internal/export/files"
	"aktenfuchs/internal/model"
)

const (
	// Values of the label "check" in the metrics.
	checkHash    = "hash"
	checkOrphan  = "orphan"
	checkMissing = "missing"

	sweepAge  = "24 hours" // a file without a document is kept for so long
	orphanAge = "7 days"   // it should be gone by then

)

// The derived files a document should have, as package ingest makes them. A
// document that is still on its way, or has a known problem, is not one of ours.
const missingSQL = `
	select d.id, case
		when not exists (select 1 from document_files f where f.document_id = d.id and f.role = 'original') then 'original'
		when a.version is null and d.mime = 'application/pdf' then 'archive'
		when a.version is not null and not exists (select 1 from document_files f where f.document_id = d.id and f.role = 'thumbnail' and f.version = a.version) then 'thumbnail'
		when d.mime in ('message/rfc822', 'text/html') and not exists (select 1 from document_files f where f.document_id = d.id and f.role = 'rendered') then 'rendered'
		when not exists (select 1 from chunks c where c.document_id = d.id)
			and exists (select 1 from pages p where p.document_id = d.id and p.text ~ '\w') then 'index'
		end as what
	from documents d
	left join lateral (select max(f.version) as version from document_files f where f.document_id = d.id and f.role = 'archive') a on true
	where d.tenant_id = $1 and d.status in ('inbox', 'filed') and d.processing_step is null and d.processing_error is null
		and d.original_sha256 is not null and d.added_at < now() - interval '1 day' and d.updated_at < now() - interval '1 hour'
		and not exists (select 1 from jobs j where j.document_id = d.id and j.state in ('queued', 'running'))`

// options say how much a run looks at.
type options struct {
	files int   // per tenant, 0: all
	bytes int64 // per tenant, 0: all
	sweep bool  // delete files that belong to nothing
	// repair makes missing derivatives again. Originals cannot be repaired.
	repair bool
	// repairFrom are exports to take the content of damaged files from.
	repairFrom []*files.Archive
}

// problem is something wrong, by ids only.
type problem struct {
	check  string
	text   string
	repair model.ID // document to process again
}

type result struct {
	files    int
	bytes    int64
	swept    int64
	repaired int
	restored []string // files whose content came from an export
	counts   map[string]int
	problems []problem
}

func (r *result) add(p problem) {
	r.counts[p.check]++
	r.problems = append(r.problems, p)
}

type checker struct{ app *app.App }

// all checks every tenant. If one cannot be checked, the others still are.
func (c *checker) all(ctx context.Context, o options) (*result, error) {
	r := &result{counts: map[string]int{}}
	err := c.app.EachTenant(ctx, func(ctx context.Context, tenant model.ID) error { return c.tenant(ctx, tenant, o, r) })
	return r, err
}

func (c *checker) tenant(ctx context.Context, tenant model.ID, o options, r *result) error {
	if o.sweep {
		if err := c.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			var n int64
			err := tx.QueryRow(ctx, `select app_delete_orphan_blobs($1, $2::interval)`, tenant, sweepAge).Scan(&n)
			r.swept += n
			return err
		}); err != nil {
			return fmt.Errorf("sweep: %w", err)
		}
	}
	if err := c.hashes(ctx, tenant, o, r); err != nil {
		return fmt.Errorf("files: %w", err)
	}
	if err := c.orphans(ctx, tenant, r); err != nil {
		return fmt.Errorf("orphans: %w", err)
	}
	if err := c.missing(ctx, tenant, o, r); err != nil {
		return fmt.Errorf("derivatives: %w", err)
	}
	return nil
}

type file struct {
	sha  string
	size int64
}

// hashes compares files with their checksums. Those known to be damaged come
// first, then the ones that have waited longest, so every file has its turn.
func (c *checker) hashes(ctx context.Context, tenant model.ID, o options, r *result) error {
	var left []file
	if err := c.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select b.sha256, b.size from blobs b left join blob_checks k on k.tenant_id = b.tenant_id and k.sha256 = b.sha256
			where b.tenant_id = $1 order by coalesce(k.ok, true), k.checked_at nulls first, b.sha256 limit nullif($2, 0)`, tenant, o.files)
		if err != nil {
			return err
		}
		left, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (f file, err error) { return f, row.Scan(&f.sha, &f.size) })
		return err
	}); err != nil {
		return err
	}
	var bytes int64
	for i, f := range left {
		// At least one, so that a very large file does not block the queue.
		if i > 0 && o.bytes > 0 && bytes+f.size > o.bytes {
			break
		}
		ok, err := c.intact(ctx, tenant, f)
		if err != nil {
			return err
		}
		restored := false
		if !ok && len(o.repairFrom) > 0 {
			if ok, err = c.restore(ctx, tenant, f, o.repairFrom); err != nil {
				return err
			}
			restored = ok
		}
		bytes += f.size
		r.files++
		r.bytes += f.size
		var users []string
		if err := c.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			// Nothing is stored for a file that was deleted meanwhile.
			tag, err := tx.Exec(ctx, `insert into blob_checks (tenant_id, sha256, ok) select tenant_id, sha256, $3 from blobs where tenant_id = $1 and sha256 = $2
				on conflict (tenant_id, sha256) do update set ok = excluded.ok, checked_at = now()`, tenant, f.sha, ok)
			if err != nil || ok && !restored || tag.RowsAffected() == 0 {
				return err
			}
			rows, err := tx.Query(ctx, `select 'document ' || document_id || ' (' || role || ')' from document_files where tenant_id = $1 and sha256 = $2
				union all select 'export ' || export_id from export_volumes where tenant_id = $1 and sha256 = $2 order by 1`, tenant, f.sha)
			if err != nil {
				return err
			}
			if users, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
				return err
			}
			if len(users) == 0 {
				users = []string{"nothing"}
			}
			return nil
		}); err != nil {
			return err
		}
		switch {
		case restored:
			r.restored = append(r.restored, fmt.Sprintf("file %s of tenant %s, used by %v", f.sha, tenant, users))
		case len(users) > 0:
			r.add(problem{check: checkHash, text: fmt.Sprintf("damaged file %s of tenant %s, used by %v", f.sha, tenant, users)})
		}
	}
	return nil
}

// restore looks for the content of a damaged file in exports. The checksum
// proves that it is the same, whoever made the export. It returns whether the
// file can be read again.
func (c *checker) restore(ctx context.Context, tenant model.ID, f file, from []*files.Archive) (bool, error) {
	for _, a := range from {
		found, ok := a.Find(f.sha)
		if !ok {
			continue
		}
		// Read it once before, to tell a damaged export or disc, where the next
		// one may help, from a problem with the database.
		if err := a.Read(found, func(in io.Reader) error { _, err := io.Copy(io.Discard, in); return err }); err != nil {
			if ctx.Err() != nil {
				return false, ctx.Err()
			}
			continue
		}
		// Put sees that the stored content is damaged and replaces it.
		if err := c.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			return a.Read(found, func(in io.Reader) error { _, err := c.app.Blobs.Put(ctx, tx, tenant, in); return err })
		}); err != nil {
			return false, err
		}
		if ok, err := c.intact(ctx, tenant, f); ok || err != nil {
			return ok, err
		}
	}
	return false, nil
}

func (c *checker) intact(ctx context.Context, tenant model.ID, f file) (bool, error) {
	in, err := c.app.Blobs.Open(ctx, tenant, f.sha)
	if errors.Is(err, blob.ErrNotFound) {
		return false, nil // deleted meanwhile, see hashes
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = in.Close() }()
	h := sha256.New()
	n, err := io.Copy(h, in)
	if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, blob.ErrNotFound) {
		return false, nil
	}
	return n == f.size && hex.EncodeToString(h.Sum(nil)) == f.sha, err
}

func (c *checker) orphans(ctx context.Context, tenant model.ID, r *result) error {
	return c.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select b.sha256 from blobs b where b.tenant_id = $1 and b.touched_at < now() - $2::interval
			and not exists (select 1 from document_files f where f.tenant_id = b.tenant_id and f.sha256 = b.sha256)
			and not exists (select 1 from export_volumes v where v.tenant_id = b.tenant_id and v.sha256 = b.sha256) order by 1`, tenant, orphanAge)
		if err != nil {
			return err
		}
		var sha string
		_, err = pgx.ForEachRow(rows, []any{&sha}, func() error {
			r.add(problem{check: checkOrphan, text: fmt.Sprintf("file %s of tenant %s belongs to nothing", sha, tenant)})
			return nil
		})
		return err
	})
}

func (c *checker) missing(ctx context.Context, tenant model.ID, o options, r *result) error {
	var found []problem
	if err := c.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select id, what from (`+missingSQL+`) x where what is not null order by id`, tenant)
		if err != nil {
			return err
		}
		var id model.ID
		var what string
		_, err = pgx.ForEachRow(rows, []any{&id, &what}, func() error {
			p := problem{check: checkMissing, text: fmt.Sprintf("document %s has no %s", id, what)}
			if what != "original" {
				p.repair = id
			}
			found = append(found, p)
			return nil
		})
		return err
	}); err != nil {
		return err
	}
	for _, p := range found {
		r.add(p)
		if !o.repair || p.repair == "" {
			continue
		}
		if err := c.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			return c.app.Services.Ingestor().Reprocess(ctx, tx, p.repair, model.ReprocessOptions{})
		}); err != nil {
			return fmt.Errorf("document %s: %w", p.repair, err)
		}
		r.repaired++
	}
	return nil
}
