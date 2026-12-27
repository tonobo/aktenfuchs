package export

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"path"
	"slices"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/db"
	"aktenfuchs/internal/events"
	"aktenfuchs/internal/export/files"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/tenancy"
)

// restoreReport says what a restore did, or with dryRun would do.
type restoreReport struct {
	Restored int
	Existing int // the owner has the file already
	Failed   []string
	Trashed  []string // only in the trash, not restored
	Remade   []string // derived files the export has no good copy of
	Shared   []string // tags that make restored documents visible to others
}

// restorer reads exports back into one tenant.
type restorer struct {
	app    *app.App
	tenant model.ID
	dryRun bool

	report restoreReport
	none   bool // the tenant's default is "no AI"
	links  []pendingLinks
	parts  []pendingPart
}

type pendingPart struct {
	document model.ID
	PartOf
}

type pendingLinks struct {
	document model.ID
	links    []Link
}

func readManifest(source fs.FS) (m Manifest, err error) {
	if err := files.ReadJSON(source, manifestName, "", &m); err != nil {
		return m, err
	}
	if m.Format != formatName {
		return m, fmt.Errorf("%s: this is not an export of aktenfuchs", manifestName)
	}
	if m.Version > formatVersion {
		return m, fmt.Errorf("%s: format %d is newer than this version of aktenfuchs", manifestName, m.Version)
	}
	return m, nil
}

func (r *restorer) context(ctx context.Context) context.Context {
	return tenancy.With(ctx, tenancy.TenantActor(r.tenant))
}

// volume restores one volume. Problems with single documents are in the report.
// Call finish after the last volume.
func (r *restorer) volume(ctx context.Context, source fs.FS) error {
	ctx = r.context(ctx)
	m, err := readManifest(source)
	if err != nil {
		return err
	}
	err = r.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `select ai_policy_default = 'none' from tenants where id = $1 and kind <> 'virtual'`, r.tenant).Scan(&r.none); err != nil {
			return fmt.Errorf("owner %s: %w", r.tenant, err)
		}
		if r.dryRun {
			return nil
		}
		return r.vocabulary(ctx, tx, m.Vocabulary)
	})
	if err != nil {
		return err
	}
	sums := make(map[string]string, len(m.Files))
	for _, f := range m.Files {
		sums[f.Path] = f.SHA256
	}
	for _, d := range m.Documents {
		if err := r.document(ctx, source, d, sums); err != nil {
			if ctx.Err() != nil || db.IsCode(err, "57P01", "53100", "53300") { // the server stops, its disk is full, no connection
				return err
			}
			r.report.Failed = append(r.report.Failed, fmt.Sprintf("%s: %v", d.Path, err))
		}
	}
	return nil
}

// vocabulary adds what the owner's lists do not have yet. What is there stays as
// it is.
func (r *restorer) vocabulary(ctx context.Context, tx pgx.Tx, v Vocabulary) error {
	for _, t := range v.Tags {
		if _, err := tx.Exec(ctx, `insert into tags (tenant_id, name, color) values ($1, $2, $3) on conflict do nothing`, r.tenant, t.Name, t.Color); err != nil {
			return err
		}
	}
	for _, t := range v.Tags {
		if t.Parent == "" {
			continue
		}
		// A loop could arise if the tags are arranged the other way round here.
		if _, err := tx.Exec(ctx, `with recursive p as (select id from tags where tenant_id = $1 and lower(name) = lower($3)),
				up as (select id, parent_id from tags where tenant_id = $1 and id = (select id from p)
					union select t.id, t.parent_id from tags t join up on t.id = up.parent_id)
			update tags set parent_id = (select id from p) where tenant_id = $1 and lower(name) = lower($2) and parent_id is null
				and exists (select 1 from p) and id not in (select id from up)`, r.tenant, t.Name, t.Parent); err != nil {
			return err
		}
	}
	for _, c := range v.Categories {
		if _, err := tx.Exec(ctx, `insert into categories (tenant_id, name, key, color) values ($1, $2, nullif($3, ''), $4) on conflict do nothing`,
			r.tenant, c.Name, c.Key, c.Color); err != nil {
			return err
		}
	}
	for _, c := range v.Correspondents {
		if _, err := tx.Exec(ctx, `insert into correspondents (tenant_id, name, aliases, email_domains, ibans)
			values ($1, $2, coalesce($3::text[], '{}'), coalesce($4::text[], '{}'), coalesce($5::text[], '{}')) on conflict do nothing`,
			r.tenant, c.Name, c.Aliases, c.EmailDomains, c.IBANs); err != nil {
			return err
		}
	}
	return nil
}

func (r *restorer) document(ctx context.Context, source fs.FS, d ManifestDocument, sums map[string]string) error {
	var m Metadata
	name := d.Path + "/" + metadataName
	if sums[name] == "" {
		return errors.New("the manifest has no checksum of metadata.json")
	}
	if err := files.ReadJSON(source, name, sums[name], &m); err != nil {
		return err
	}
	var original *File
	for i := range m.Files {
		if m.Files[i].Role == model.FileOriginal {
			original = &m.Files[i]
		}
	}
	if original == nil {
		return errors.New("the original is missing")
	}
	unasked := m.Status == model.StatusProcessing
	if m.Status == model.StatusPart && m.PartOf != nil { // it is put into the stack at the end
		m.Status = m.PartOf.Status
	}
	if m.Status != model.StatusFiled {
		m.Status = model.StatusInbox
	}
	if r.none {
		m.AIPolicy = model.AINone // the stricter rule wins
	}

	var existing model.ID
	var policy model.AIPolicy
	var status model.DocStatus
	err := r.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `select id, ai_policy, status from documents where tenant_id = $1 and original_sha256 = $2`, r.tenant, original.SHA256).Scan(&existing, &policy, &status)
		if err == nil && policy != model.AINone && m.AIPolicy == model.AINone && !r.dryRun {
			_, err = tx.Exec(ctx, `update documents set ai_policy = 'none', updated_at = now() where id = $1`, existing)
			if err == nil {
				err = events.Audit(ctx, tx, r.tenant, existing, model.HistoryPolicyChanged, map[string]any{"policy": string(model.AINone)})
			}
		}
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	})
	if err != nil {
		return err
	}
	if status == model.StatusTrashed {
		r.report.Trashed = append(r.report.Trashed, d.Path)
		return nil
	}
	if existing != "" {
		r.report.Existing++
		if !r.dryRun { // an earlier run may have stopped before the end
			r.later(existing, &m)
		}
		return nil
	}
	if err := r.check(ctx, source, d.Path, &m); err != nil {
		return err
	}
	if r.dryRun {
		r.report.Restored++
		return nil
	}
	if err := r.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return r.insert(ctx, tx, source, d.Path, &m, original, unasked)
	}); err != nil {
		return err
	}
	r.report.Restored++
	r.later(m.ID, &m)
	return nil
}

// later notes what can only be done when all documents are there.
func (r *restorer) later(id model.ID, m *Metadata) {
	if len(m.Links) > 0 {
		r.links = append(r.links, pendingLinks{id, m.Links})
	}
	if m.PartOf != nil && m.PartOf.SHA256 != "" {
		r.parts = append(r.parts, pendingPart{id, *m.PartOf})
	}
}

// check reads all files before anything is written. Only the original cannot be
// replaced: other files that are damaged or lost are left out, and processing
// makes them again.
func (r *restorer) check(ctx context.Context, source fs.FS, dir string, m *Metadata) error {
	good := m.Files[:0:0]
	for _, f := range m.Files {
		err := r.read(source, dir, f, func(in io.Reader) error { _, err := io.Copy(io.Discard, in); return err })
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case err != nil && f.Role == model.FileOriginal:
			return err
		case err != nil:
			r.report.Remade = append(r.report.Remade, fmt.Sprintf("%s/%v", path.Dir(files.PathOf(dir, f.Name, f.Path)), err))
		default:
			good = append(good, f)
		}
	}
	m.Files = good
	return nil
}

// read hands over the content of a file as it was stored and checks it.
func (r *restorer) read(source fs.FS, dir string, f File, use func(io.Reader) error) error {
	return files.Read(source, files.File{Path: files.PathOf(dir, f.Name, f.Path), SHA256: f.SHA256, Size: f.Size, Sealed: sealed(f)}, use)
}

// insert writes a document as it was. It is one transaction: a document comes
// back whole or not at all.
func (r *restorer) insert(ctx context.Context, tx pgx.Tx, source fs.FS, dir string, m *Metadata, original *File, unasked bool) error {
	add := func() (bool, error) {
		tag, err := tx.Exec(ctx, `insert into documents (id, tenant_id, title, doc_date, added_at, filed_at, updated_at, status, ai_policy, lang, page_count,
				mime, size, original_sha256, correspondent_name, category_id, has_einvoice, missing_attachment, processing_error, source_kind, source)
			values ($1, $2, $3, nullif($4, '')::date, $5, $6, $7, $8, $9, nullif($10, ''), $11, $12, $13, $14, nullif($15, ''),
				(select id from categories where tenant_id = $2 and (key = nullif($16, '') or lower(name) = lower($17))
					order by key = nullif($16, '') desc nulls last limit 1),
				$18, $19, nullif($20, ''), $21, $22::jsonb) on conflict (id) do nothing`,
			m.ID, r.tenant, m.Title, string(m.DocDate), m.AddedAt, m.FiledAt, m.UpdatedAt, string(m.Status), string(m.AIPolicy), m.Lang, m.PageCount,
			original.MIME, original.Size, original.SHA256, m.Correspondent, m.CategoryKey, m.Category, m.HasEInvoice, m.MissingAttachment,
			m.ProcessingError, string(m.SourceKind), db.JSON(m.Source))
		return tag.RowsAffected() == 1, err
	}
	ok, err := add()
	if err == nil && !ok {
		// Somebody else has the document, or this owner had it and moved it on.
		m.ID = model.NewID()
		ok, err = add()
	}
	if err == nil && !ok {
		err = errors.New("could not be stored")
	}
	if err != nil {
		return err
	}
	for _, f := range m.Files {
		err := r.read(source, dir, f, func(in io.Reader) error {
			ref, err := r.app.Blobs.Put(ctx, tx, r.tenant, in)
			if err != nil {
				return err
			}
			_, err = tx.Exec(ctx, `insert into document_files (tenant_id, document_id, role, version, sha256, mime, size, filename, protection)
				values ($1, $2, $3, $4, $5, $6, $7, $8, nullif($9, ''))`, r.tenant, m.ID, string(f.Role), f.Version, ref.SHA256, f.MIME, ref.Size, f.Filename, string(f.Protection))
			return err
		})
		if err != nil {
			return err
		}
	}
	for _, p := range m.Pages {
		if _, err := tx.Exec(ctx, `insert into pages (document_id, n, text, source, confidence) values ($1, $2, $3, $4, $5)`, m.ID, p.N, p.Text, p.Source, p.Confidence); err != nil {
			return err
		}
	}
	// Which mail it came with is known from the origins, or else by its text.
	if _, err := tx.Exec(ctx, `select app_join_mails(d.id, array(select 'text:' || md5(p.text) from pages p where p.document_id = d.id and p.owner_only and p.text <> ''), '{}')
		from documents d where d.id = $1 and coalesce(d.source ->> 'messageId', '') = ''`, m.ID); err != nil {
		return err
	}
	for _, f := range m.Facts {
		if _, err := tx.Exec(ctx, `insert into facts (document_id, key, type, value, currency, source, confidence) values ($1, $2, $3, $4, nullif($5, ''), $6, $7)`,
			m.ID, f.Key, string(f.Type), f.Value, f.Currency, string(f.Source), f.Confidence); err != nil {
			return err
		}
	}
	for _, t := range m.Tags {
		if _, err := tx.Exec(ctx, `insert into tags (tenant_id, name) values ($1, $2) on conflict do nothing`, r.tenant, t.Name); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into document_tags (tenant_id, document_id, tag_id, state, source, confirmed_by_filing)
			select $1, $2, id, $4, $5, $6 from tags where tenant_id = $1 and lower(name) = lower($3)`,
			r.tenant, m.ID, t.Name, t.State, t.Source, t.ConfirmedByFiling); err != nil {
			return err
		}
	}
	for _, o := range m.Origins {
		if _, err := tx.Exec(ctx, `insert into document_origins (document_id, source_kind, source, arrived_at) values ($1, $2, $3::jsonb, $4)`,
			m.ID, string(o.Kind), db.JSON(o.Source), o.ArrivedAt); err != nil {
			return err
		}
	}
	for _, d := range m.Reminders {
		if _, err := tx.Exec(ctx, `insert into deadlines (tenant_id, document_id, kind, date, note, done_at, reminded_at) values ($1, $2, 'reminder', $3::date, nullif($4, ''), $5, $6)`,
			r.tenant, m.ID, string(d.Date), d.Note, d.DoneAt, d.RemindedAt); err != nil {
			return err
		}
	}
	// Another id: the documents may be here already, for somebody else.
	for _, x := range m.Refusals {
		if _, err := tx.Exec(ctx, `insert into stack_refusals (refusal, document_id, size) values (md5($1::text || $2::text)::uuid, $3, $4) on conflict do nothing`,
			string(r.tenant), string(x.ID), m.ID, x.Size); err != nil {
			return err
		}
	}
	for _, x := range m.KeepBoth {
		if _, err := tx.Exec(ctx, `insert into duplicate_refusals (refusal, document_id) values (md5($1::text || $2::text)::uuid, $3) on conflict do nothing`,
			string(r.tenant), string(x), m.ID); err != nil {
			return err
		}
	}
	if len(m.History) > 0 {
		if _, err := tx.Exec(ctx, `select app_restore_history($1, $2::jsonb)`, m.ID, db.JSON(m.History)); err != nil {
			return err
		}
	}
	if err := r.app.Services.Deadlines().Derive(ctx, tx, m.ID); err != nil && !errors.Is(err, app.ErrUnavailable) {
		return err
	}
	for _, d := range m.Deadlines {
		if _, err := tx.Exec(ctx, `update deadlines set done_at = $4, reminded_at = $5 where document_id = $1 and derived and kind = $2 and date = $3::date`,
			m.ID, string(d.Kind), string(d.Date), d.DoneAt, d.RemindedAt); err != nil {
			return err
		}
	}
	// The AI was asked before the export and people know the document, unless it
	// had only just arrived.
	auto := m.Machine
	if auto == nil && !unasked {
		auto = decided(m)
	}
	if auto == nil {
		auto = &Machine{}
	}
	if _, err := tx.Exec(ctx, `insert into document_ingest (document_id, classify, classified_at, arrived_at, auto)
		select $1, $2, case when not $2 then now() end, now(), jsonb_build_object('facts', $4::jsonb,
			'fields', $3::jsonb || case when $3::jsonb ? 'category' then jsonb_build_object('category', jsonb_set($3::jsonb -> 'category', '{value}',
				to_jsonb(coalesce((select id::text from categories where tenant_id = $6 and lower(name) = lower($3::jsonb #>> '{category,value}')), 'gone')))) else '{}' end,
			'tags', (select coalesce(jsonb_agg(id), '[]') from tags where tenant_id = $6 and lower(name) in (select lower(x) from unnest($5::text[]) x)))`,
		m.ID, unasked, db.JSON(nonNil(auto.Fields)), db.JSON(append([]string{}, auto.Facts...)), append([]string{}, auto.Tags...), r.tenant); err != nil {
		return err
	}
	// The search index is not part of an export.
	if err := r.app.Services.Ingestor().Reprocess(ctx, tx, m.ID, model.ReprocessOptions{}); err != nil {
		return err
	}
	return events.PublishDocument(ctx, tx, m.ID)
}

// decided is for exports that do not say what the machine did: whatever is
// empty may have been emptied by a person.
func decided(m *Metadata) *Machine {
	auto := &Machine{Fields: map[string]Written{}, Facts: slices.Sorted(maps.Keys(model.FactTypes))}
	for field, value := range map[string]string{"date": string(m.DocDate), "lang": m.Lang, "correspondent": m.Correspondent, "category": m.Category} {
		if value == "" {
			auto.Fields[field] = Written{Value: "?"}
		}
	}
	return auto
}

func nonNil(fields map[string]Written) map[string]Written {
	if fields == nil {
		return map[string]Written{}
	}
	return fields
}

// finish connects the documents of all volumes and looks for shares.
func (r *restorer) finish(ctx context.Context) error {
	ctx = r.context(ctx)
	for _, p := range r.links {
		err := r.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			for _, k := range p.links {
				if _, err := tx.Exec(ctx, `insert into links (document_id, kind, target_document_id, target_id, title, url)
					select $1, $2, t.id, nullif($5, ''), $6, nullif($7, '') from (select 1) x
						left join documents t on t.tenant_id = $3 and t.original_sha256 = nullif($4, '')
					where ($2 <> 'document' or t.id is not null) and not exists (select 1 from links l where l.document_id = $1 and l.kind = $2
						and l.target_document_id is not distinct from t.id and coalesce(l.target_id, '') = $5 and coalesce(l.url, '') = $7)`,
					p.document, string(k.Kind), r.tenant, k.SHA256, k.TargetID, k.Title, k.URL); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return fmt.Errorf("links of document %s: %w", p.document, err)
		}
	}
	for _, p := range r.parts {
		// Not if somebody has taken the stack apart since, as the history says.
		if err := r.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `update documents d set part_from = d.status, status = 'part', part_of = w.id, part_no = $4, part_closed = $5 and d.ai_policy = 'none', part_copy = $6 from documents w
				where d.id = $1 and d.tenant_id = $2 and d.status in ('inbox', 'filed') and w.tenant_id = $2 and w.original_sha256 = $3 and w.id <> d.id and w.status <> 'trashed'
					and not exists (select 1 from documents o where o.part_of = w.id and o.part_no = $4)
					and coalesce((select a.action from audit_log a where a.document_id = d.id and a.action = any (case when $6 then array['duplicate_of', 'no_duplicate'] else array['joined', 'apart'] end)
						order by a.at desc, a.id desc limit 1), '') not in ('apart', 'no_duplicate')`,
				p.document, r.tenant, p.SHA256, p.Position, p.Closed, p.Copy)
			return err
		}); err != nil {
			return fmt.Errorf("the stack of document %s: %w", p.document, err)
		}
	}
	return r.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) (err error) {
		r.report.Shared, err = list1(ctx, tx, `select t.name || ' → ' || coalesce(d.name, '?') from shares s join tags t on t.id = s.tag_id
			left join app_directory() d on d.id = s.target_tenant where s.owner_tenant = $1 and s.revoked_at is null order by 1`, r.tenant)
		return err
	})
}

func list1(ctx context.Context, tx pgx.Tx, sql string, args ...any) ([]string, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
