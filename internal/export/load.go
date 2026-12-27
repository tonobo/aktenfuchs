package export

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/db"
	"aktenfuchs/internal/export/names"
	"aktenfuchs/internal/model"
)

// head is what is needed of every document to choose and name it.
type head struct {
	id   model.ID
	date string
	names.Place
	changed bool // since the wanted time
}

// loader reads the documents of one tenant. The tenant can also see what others
// share with it, so every query names the owner: an export has own documents
// only.
type loader struct {
	db     *db.DB
	tenant model.ID
}

func (l *loader) owner(ctx context.Context) (o Owner, v Vocabulary, err error) {
	err = l.db.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `select id, kind, name from tenants where id = $1`, l.tenant).Scan(&o.ID, &o.Kind, &o.Name); err != nil {
			return err
		}
		var err error
		if v.Tags, err = list[VocabularyTag](ctx, tx, `select t.name, t.color, coalesce(p.name, '') from tags t
			left join tags p on p.id = t.parent_id where t.tenant_id = $1 order by lower(t.name)`, l.tenant); err != nil {
			return err
		}
		if v.Correspondents, err = list[VocabularyCorrespondent](ctx, tx, `select name, aliases, email_domains, ibans from correspondents
			where tenant_id = $1 order by lower(name)`, l.tenant); err != nil {
			return err
		}
		v.Categories, err = list[VocabularyCategory](ctx, tx, `select name, coalesce(key, ''), color from categories
			where tenant_id = $1 order by lower(name)`, l.tenant)
		return err
	})
	return o, v, err
}

func list[T any](ctx context.Context, tx pgx.Tx, sql string, args ...any) ([]T, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[T])
}

// overlap makes up for changes that were noted just before an earlier export
// and committed only after it.
const overlap = 15 * time.Minute

// heads lists all documents outside the trash by date. They get their names in
// the order they were made, so that names do not depend on since.
func (l *loader) heads(ctx context.Context, since time.Time, n *names.Namer) (hs []head, err error) {
	var from *time.Time
	if !since.IsZero() {
		from = new(since.Add(-overlap))
	}
	err = l.db.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select d.id, coalesce(d.doc_date::text, ''), d.added_at, coalesce(d.correspondent_name, ''), d.title,
				$2::timestamptz is null or exists (select 1 from document_changes c where c.document_id = d.id and c.changed_at >= $2::timestamptz)
			from documents d where d.tenant_id = $1 and d.status <> 'trashed'
				and (d.part_of is null or (select w.status from documents w where w.id = app_whole(d.id)) <> 'trashed') order by d.id`, l.tenant, from)
		if err != nil {
			return err
		}
		var h head
		var date, correspondent, title string
		var added time.Time
		_, err = pgx.ForEachRow(rows, []any{&h.id, &date, &added, &correspondent, &title, &h.changed}, func() error {
			if len(date) != len("2006-01-02") { // none, or a year no directory can have
				date = string(addedOn(added))
			}
			h.date = date
			h.Place = n.Place(h.id, model.Date(date), correspondent, title)
			hs = append(hs, h)
			return nil
		})
		return err
	})
	slices.SortStableFunc(hs, func(a, b head) int { return strings.Compare(a.date, b.date) })
	return hs, err
}

// documents reads everything about some documents. Those that have moved or gone
// in the meantime are missing.
func (l *loader) documents(ctx context.Context, ids []model.ID) ([]*Metadata, error) {
	byID := map[model.ID]*Metadata{}
	err := l.db.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select id, title, coalesce(doc_date::text, ''), added_at, filed_at, updated_at, status, ai_policy, coalesce(lang, ''),
				page_count, coalesce(correspondent_name, ''), coalesce(category_name, ''), coalesce(category_key, ''), has_einvoice,
				missing_attachment, coalesce(processing_error, ''), source_kind, source
			from documents where id = any ($1::uuid[]) and tenant_id = $2 and status <> 'trashed'`, ids, l.tenant)
		if err != nil {
			return err
		}
		for rows.Next() {
			m := &Metadata{Version: formatVersion}
			var date string
			if err := rows.Scan(&m.ID, &m.Title, &date, &m.AddedAt, &m.FiledAt, &m.UpdatedAt, &m.Status, &m.AIPolicy, &m.Lang, &m.PageCount,
				&m.Correspondent, &m.Category, &m.CategoryKey, &m.HasEInvoice, &m.MissingAttachment, &m.ProcessingError, &m.SourceKind, &m.Source); err != nil {
				return err
			}
			m.DocDate = model.Date(date)
			byID[m.ID] = m
		}
		if err := rows.Err(); err != nil {
			return err
		}
		// Only documents of the tenant are left.
		own := make([]model.ID, 0, len(byID))
		for id := range byID {
			own = append(own, id)
		}
		return l.parts(ctx, tx, own, byID)
	})
	if err != nil {
		return nil, err
	}
	out := make([]*Metadata, 0, len(ids))
	for _, id := range ids {
		if m := byID[id]; m != nil {
			out = append(out, m)
		}
	}
	return out, nil
}

func (l *loader) parts(ctx context.Context, tx pgx.Tx, ids []model.ID, byID map[model.ID]*Metadata) error {
	var id model.ID
	byDocument, byOwner := []any{ids}, []any{ids, l.tenant}
	each := func(what, sql string, args, into []any, fn func(m *Metadata)) error {
		rows, err := tx.Query(ctx, sql, args...)
		if err == nil {
			_, err = pgx.ForEachRow(rows, append([]any{&id}, into...), func() error { fn(byID[id]); return nil })
		}
		if err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		return nil
	}

	var f File
	// The newest version of each role. Page images are made anew when needed.
	if err := each("files", `select distinct on (document_id, role) document_id, role, filename, mime, size, sha256, version, coalesce(nullif(protection, 'none'), '') from document_files
		where document_id = any ($1::uuid[]) and tenant_id = $2 and role <> 'page_image' order by document_id, role, version desc`, byOwner,
		[]any{&f.Role, &f.Filename, &f.MIME, &f.Size, &f.SHA256, &f.Version, &f.Protection}, func(m *Metadata) { m.Files = append(m.Files, f) }); err != nil {
		return err
	}
	var t Tag
	if err := each("tags", `select dt.document_id, t.name, dt.state, dt.source, dt.confirmed_by_filing from document_tags dt join tags t on t.id = dt.tag_id
		where dt.document_id = any ($1::uuid[]) and dt.tenant_id = $2 order by lower(t.name)`, byOwner,
		[]any{&t.Name, &t.State, &t.Source, &t.ConfirmedByFiling}, func(m *Metadata) { m.Tags = append(m.Tags, t) }); err != nil {
		return err
	}
	var fact Fact
	if err := each("facts", `select document_id, key, type, value, coalesce(currency, ''), source, confidence from facts
		where document_id = any ($1::uuid[]) order by key`, byDocument,
		[]any{&fact.Key, &fact.Type, &fact.Value, &fact.Currency, &fact.Source, &fact.Confidence}, func(m *Metadata) { m.Facts = append(m.Facts, fact) }); err != nil {
		return err
	}
	var k Link
	// Links to documents of others would tell their titles.
	if err := each("links", `select k.document_id, k.kind, t.id, coalesce(t.original_sha256, ''), coalesce(k.target_id, ''), k.title, coalesce(k.url, '')
		from links k left join documents t on t.id = k.target_document_id and t.tenant_id = $2 and t.status <> 'trashed'
		where k.document_id = any ($1::uuid[]) and (k.kind <> 'document' or t.id is not null) order by k.created_at, k.id`, byOwner,
		[]any{&k.Kind, &k.DocumentID, &k.SHA256, &k.TargetID, &k.Title, &k.URL}, func(m *Metadata) { m.Links = append(m.Links, k) }); err != nil {
		return err
	}
	var whole PartOf
	if err := each("stacks", `select d.id, w.id, coalesce(w.original_sha256, ''), w.title, d.part_no, d.part_from, d.part_closed, d.part_copy from documents d join documents w on w.id = d.part_of
		where d.id = any ($1::uuid[]) and w.tenant_id = $2`, byOwner,
		[]any{&whole.DocumentID, &whole.SHA256, &whole.Title, &whole.Position, &whole.Status, &whole.Closed, &whole.Copy}, func(m *Metadata) { m.PartOf = new(whole) }); err != nil {
		return err
	}
	var refusal Refusal
	if err := each("refusals", `select document_id, refusal, size from stack_refusals where document_id = any ($1::uuid[]) order by refusal`, byDocument,
		[]any{&refusal.ID, &refusal.Size}, func(m *Metadata) { m.Refusals = append(m.Refusals, refusal) }); err != nil {
		return err
	}
	var both model.ID
	if err := each("duplicates", `select document_id, refusal from duplicate_refusals where document_id = any ($1::uuid[]) order by refusal`, byDocument,
		[]any{&both}, func(m *Metadata) { m.KeepBoth = append(m.KeepBoth, both) }); err != nil {
		return err
	}
	var o Origin
	if err := each("origins", `select document_id, source_kind, source, arrived_at from document_origins
		where document_id = any ($1::uuid[]) order by arrived_at, id`, byDocument,
		[]any{&o.Kind, &o.Source, &o.ArrivedAt}, func(m *Metadata) { o.Source = slices.Clone(o.Source); m.Origins = append(m.Origins, o) }); err != nil {
		return err
	}
	var r Reminder
	var date string
	if err := each("reminders", `select document_id, date::text, coalesce(note, ''), done_at, reminded_at from deadlines
		where document_id = any ($1::uuid[]) and tenant_id = $2 and not derived order by date, id`, byOwner,
		[]any{&date, &r.Note, &r.DoneAt, &r.RemindedAt}, func(m *Metadata) { r.Date = model.Date(date); m.Reminders = append(m.Reminders, r) }); err != nil {
		return err
	}
	var dl Deadline
	if err := each("deadlines", `select document_id, kind, date::text, done_at, reminded_at from deadlines
		where document_id = any ($1::uuid[]) and tenant_id = $2 and derived and num_nonnulls(done_at, reminded_at) > 0 order by date, kind`, byOwner,
		[]any{&dl.Kind, &date, &dl.DoneAt, &dl.RemindedAt}, func(m *Metadata) { dl.Date = model.Date(date); m.Deadlines = append(m.Deadlines, dl) }); err != nil {
		return err
	}
	var h HistoryEntry
	if err := each("history", `select document_id, at, actor_name, action, detail from audit_log
		where document_id = any ($1::uuid[]) and tenant_id = $2 order by at, id`, byOwner,
		[]any{&h.At, &h.Actor, &h.Action, &h.Detail}, func(m *Metadata) { h.Detail = slices.Clone(h.Detail); m.History = append(m.History, h) }); err != nil {
		return err
	}
	var fields map[string]Written
	var category string
	var facts, tags []string
	if err := each("machine", `select d.id, coalesce(nullif(i.auto -> 'fields', 'null'), '{}'),
			coalesce((select c.name from categories c where c.tenant_id = $2 and c.id::text = i.auto #>> '{fields,category,value}'), ''),
			array(select jsonb_array_elements_text(coalesce(nullif(i.auto -> 'facts', 'null'), '[]'))),
			array(select t.name from tags t where t.tenant_id = $2 and t.id::text in (select jsonb_array_elements_text(coalesce(nullif(i.auto -> 'tags', 'null'), '[]'))) order by lower(t.name))
		from documents d left join document_ingest i on i.document_id = d.id where d.id = any ($1::uuid[]) and d.tenant_id = $2`, byOwner,
		[]any{&fields, &category, &facts, &tags}, func(m *Metadata) {
			if w, ok := fields["category"]; ok {
				w.Value = category
				fields["category"] = w
			}
			m.Machine = &Machine{fields, facts, tags}
			fields, facts, tags = nil, nil, nil
		}); err != nil {
		return err
	}
	var p Page
	return each("pages", `select document_id, n, text, source, confidence from pages where document_id = any ($1::uuid[]) order by document_id, n`, byDocument,
		[]any{&p.N, &p.Text, &p.Source, &p.Confidence}, func(m *Metadata) { m.Pages = append(m.Pages, p) })
}
