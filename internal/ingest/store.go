package ingest

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/blob"
	"aktenfuchs/internal/ingest/clean"
	"aktenfuchs/internal/model"
)

const (
	parkedNote = 1_000_000 // a page number that no document has
)

// storedPreset is a Preset that was read and checked before the transaction.
type storedPreset struct {
	model.Preset
	archive *spooled   // may be nil
	tags    []model.ID // of Tags, set in the transaction
}

func (s *service) readPreset(p *model.Preset) (*storedPreset, error) {
	out := &storedPreset{Preset: *p}
	out.Title = oneLine(p.Title, clean.MaxTitle)
	out.Correspondent = oneLine(p.Correspondent, clean.MaxName)
	out.Category = oneLine(p.Category, clean.MaxCategory)
	if p.Lang != "de" && p.Lang != "en" {
		out.Lang = ""
	}
	if _, err := model.ParseDate(string(p.DocDate)); err != nil {
		out.DocDate = ""
	}
	out.Facts = nil
	for _, f := range p.Facts {
		if f, ok := clean.Fact(f, ""); ok {
			f.Source = model.FactFromImport
			out.Facts = append(out.Facts, f)
		}
	}
	if p.ArchivePDF != nil {
		archive, err := spool(s.app.Config.TempDir, p.ArchivePDF, 2*s.limits.file)
		if err != nil && !errors.Is(err, errTooLarge) {
			return nil, err
		}
		if archive != nil && strings.Contains(string(archive.head(1024)), "%PDF-") {
			out.archive = archive
		} else {
			archive.close()
		}
	}
	return out, nil
}

// storePreset writes what the insert of the document does not contain.
func (s *service) storePreset(ctx context.Context, tx pgx.Tx, t target, id model.ID, p *storedPreset) error {
	if p.Correspondent != "" { // not in the insert, which would create it for a duplicate, too
		if _, err := tx.Exec(ctx, `update documents set correspondent_name = $2 where id = $1`, id, p.Correspondent); err != nil {
			return err
		}
	}
	for _, tag := range p.tags {
		if _, err := tx.Exec(ctx, `insert into document_tags (tenant_id, document_id, tag_id, state, source) values ($1, $2, $3, 'confirmed', 'import')
			on conflict do nothing`, t.tenant, id, tag); err != nil {
			return err
		}
	}
	for _, f := range p.Facts {
		if err := writeFact(ctx, tx, id, f); err != nil {
			return err
		}
	}
	if len(p.Facts) > 0 {
		if err := s.deadlines(ctx, tx, id); err != nil {
			return err
		}
	}
	pages := make([]storedPage, len(p.Pages))
	for i, text := range p.Pages {
		pages[i] = storedPage{n: i + 1, text: text, source: sourceImport}
	}
	if err := writePages(ctx, tx, id, pages); err != nil {
		return err
	}
	if p.archive != nil {
		ref, err := s.app.Blobs.Put(ctx, tx, t.tenant, p.archive.reader())
		if err != nil {
			return err
		}
		return addFile(ctx, tx, t.tenant, id, model.FileArchive, 1, ref, mimePDF, "archive.pdf")
	}
	return nil
}

// lockTags keeps tags from being merged or deleted until the end of tx, in the
// order that everybody takes them in, and returns those that exist.
func lockTags(ctx context.Context, tx pgx.Tx, tenant model.ID, ids []model.ID) ([]model.ID, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `select id from tags where tenant_id = $1 and id = any ($2::uuid[]) order by id for key share`, tenant, ids)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[model.ID])
}

// findTag returns the tag with this name and makes it if there is none.
func findTag(ctx context.Context, tx pgx.Tx, tenant model.ID, name string) (id model.ID, err error) {
	if _, err = tx.Exec(ctx, `insert into tags (tenant_id, name) values ($1, $2) on conflict (tenant_id, lower(name)) do nothing`, tenant, name); err != nil {
		return "", err
	}
	err = tx.QueryRow(ctx, `select id from tags where tenant_id = $1 and lower(name) = lower($2)`, tenant, name).Scan(&id)
	return id, err
}

// findCategory looks for a key or a name and makes a category if there is none.
func findCategory(ctx context.Context, tx pgx.Tx, tenant model.ID, name string) (id model.ID, err error) {
	if name == "" {
		return "", nil
	}
	const find = `select id from categories where tenant_id = $1 and (key = $2 or lower(name) = lower($2)) order by key = $2 desc nulls last limit 1`
	err = tx.QueryRow(ctx, find, tenant, name).Scan(&id)
	if !errors.Is(err, pgx.ErrNoRows) {
		return id, err
	}
	if _, err = tx.Exec(ctx, `insert into categories (tenant_id, name) values ($1, $2) on conflict do nothing`, tenant, name); err != nil {
		return "", err
	}
	err = tx.QueryRow(ctx, find, tenant, name).Scan(&id)
	return id, err
}

func addFile(ctx context.Context, tx pgx.Tx, tenant, document model.ID, role model.FileRole, version int, ref blob.Ref, mime, name string) error {
	_, err := tx.Exec(ctx, `insert into document_files (tenant_id, document_id, role, version, sha256, mime, size, filename)
		values ($1, $2, $3, $4, $5, $6, $7, $8) on conflict do nothing`, tenant, document, string(role), version, ref.SHA256, mime, ref.Size, name)
	return err
}

// writePages stores text and replaces what a page had before.
func writePages(ctx context.Context, tx pgx.Tx, document model.ID, pages []storedPage) error {
	for part := range slices.Chunk(pages, 200) {
		n, text, source, confidence := make([]int, len(part)), make([]string, len(part)), make([]string, len(part)), make([]*float64, len(part))
		for i, p := range part {
			n[i], text[i], source[i], confidence[i] = p.n, clipText(cleanText(p.text)), p.source, p.confidence
		}
		if _, err := tx.Exec(ctx, `insert into pages (document_id, n, text, source, confidence)
			select $1::uuid, * from unnest($2::integer[], $3::text[], $4::text[], $5::real[])
			on conflict (document_id, n) do update set text = excluded.text, source = excluded.source, confidence = excluded.confidence`,
			document, n, text, source, confidence); err != nil {
			return err
		}
	}
	return nil
}

// withNote adds the text of the mail that a document came with, as the page
// behind the last one.
func withNote(pages []storedPage, note string) []storedPage {
	if strings.TrimSpace(note) == "" {
		return pages
	}
	last := 0
	for _, p := range pages {
		last = max(last, p.n)
	}
	return append(slices.Clone(pages), storedPage{n: last + 1, text: note, source: sourceMail})
}

// splitNote takes the text of the mail away from the pages of a document.
func splitNote(pages []storedPage) (own []storedPage, note string) {
	var notes []string
	for _, p := range pages {
		if p.private {
			notes = append(notes, p.text)
		}
	}
	return withoutPrivate(pages), strings.Join(notes, "\n\n")
}

// parkNote makes room for pages, placeNote puts the text of the mail behind
// them again.
func parkNote(ctx context.Context, tx pgx.Tx, id model.ID) error {
	_, err := tx.Exec(ctx, `update pages set n = $2 where document_id = $1 and owner_only`, id, parkedNote)
	return err
}

func placeNote(ctx context.Context, tx pgx.Tx, id model.ID) error {
	_, err := tx.Exec(ctx, `update pages set n = 1 + (select coalesce(max(o.n), 0) from pages o where o.document_id = $1 and not o.owner_only)
		where document_id = $1 and owner_only`, id)
	return err
}

func clipText(s string) string {
	const limit = 1 << 20 // bytes of one page
	if len(s) > limit {
		s = strings.ToValidUTF8(s[:limit], "")
	}
	return strings.TrimSpace(s)
}

func addLinks(ctx context.Context, tx pgx.Tx, document model.ID, links []model.Link) error {
	for _, l := range links {
		title, target := oneLine(l.Title, 300), oneLine(l.TargetID, 500)
		var other model.ID
		if l.Kind == model.LinkDocument {
			id, err := model.ParseID(l.TargetID)
			if err != nil {
				continue
			}
			other, target = id, ""
		}
		if l.Kind == model.LinkURL && !webLink(l.URL) {
			continue
		}
		if _, err := tx.Exec(ctx, `insert into links (document_id, kind, target_document_id, target_id, title, url)
			select $1::uuid, $2, $3::uuid, nullif($4, ''), $5, nullif($6, '')
			where $3 is null or exists (select 1 from documents where id = $3)`, document, string(l.Kind), other, target, title, l.URL); err != nil {
			return err
		}
	}
	return nil
}

// closeQuietly is for files that were only read.
func closeQuietly(c io.Closer) { _ = c.Close() }
