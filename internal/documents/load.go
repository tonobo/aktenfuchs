package documents

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/db"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/shares/sharing"
)

// historyLimit is far more than people read; reprocessing in a loop must not
// make a document slow.
const historyLimit = 300

// load returns the visible ones of ids, in the order given. Names of tenants
// come from the directory, because a recipient does not see the owner's row. What
// concerns only the owner's side (ids of the owner's lists, where the file came
// from) is left out for others.
func load(ctx context.Context, tx pgx.Tx, ids []model.ID) ([]model.Document, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `select d.id, d.tenant_id, coalesce(o.name, ''), d.title, d.doc_date, d.added_at, `+db.Status+`, d.ai_policy,
			d.lang, d.page_count, d.mime, d.size, d.correspondent_id, coalesce(d.correspondent_name, ''),
			d.category_id, coalesce(d.category_name, ''), d.category_key, own.id, coalesce(own.name, ''), own.key,
			d.source_kind, d.source::text, d.channel_id, coalesce(ch.name, ''),
			coalesce(d.processing_step, ''), coalesce(d.processing_error, ''), d.has_einvoice, d.missing_attachment, case when d.part_copy then d.part_of end,
			d.tenant_id = any (app_read_tenants()),
			d.tenant_id = any (app_edit_tenants()) or d.part_of is null and exists (select 1 from document_grants g where g.document_id = d.id
				and g.permission = 'edit' and g.target_tenant = any (app_edit_tenants()))
		from documents d
		left join app_directory() o on o.id = d.tenant_id
		left join channels ch on ch.id = d.channel_id
		left join lateral (select c.id, c.name, c.key from document_categories dc join categories c on c.id = dc.category_id
			where dc.document_id = d.id and not d.tenant_id = any (app_edit_tenants())
			order by dc.tenant_id is distinct from app_overlay_tenant(d.id), dc.tenant_id limit 1) own on true
		where d.id = any ($1::uuid[])`, ids)
	if err != nil {
		return nil, err
	}
	found := make(map[model.ID]*model.Document, len(ids))
	var (
		d                   model.Document
		sender              model.CorrespondentRef
		category, own       model.CategoryRef
		source, channelName string
		kind                model.SourceKind
		channel, duplicate  model.ID
		processing          model.Processing
	)
	_, err = pgx.ForEachRow(rows, []any{&d.ID, &d.TenantID, &d.TenantName, &d.Title, &d.DocDate, &d.AddedAt, &d.Status, &d.AIPolicy,
		&d.Lang, &d.PageCount, &d.MIME, &d.Size, &sender.ID, &sender.Name,
		&category.ID, &category.Name, &category.Key, &own.ID, &own.Name, &own.Key,
		&kind, &source, &channel, &channelName,
		&processing.Step, &processing.Error, &d.HasEInvoice, &d.MissingAttachment, &duplicate,
		&d.Access.Owner, &d.Access.CanEdit}, func() error {
		c := d
		c.Source = model.Source{}
		if c.Access.Owner {
			if err := json.Unmarshal([]byte(source), &c.Source); err != nil {
				return fmt.Errorf("source of document %s: %w", c.ID, err)
			}
			c.Source.ChannelID = channel
			if channelName != "" {
				c.Source.ChannelName = channelName
			}
			c.DuplicateOf = duplicate
		}
		c.Source.Kind = kind
		if sender.Name != "" {
			ref := sender
			if !c.Access.Owner {
				ref.ID = nil
			}
			c.Correspondent = &ref
		}
		switch {
		case own.ID != nil:
			ref := own
			c.Category = &ref
		case category.Name != "":
			ref := category
			if !c.Access.Owner {
				ref.ID = nil
			}
			c.Category = &ref
		}
		if processing.Step != "" || processing.Error != "" {
			p := processing
			c.Processing = &p
		}
		found[c.ID] = &c
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, fill := range []func(context.Context, pgx.Tx, []model.ID, map[model.ID]*model.Document) error{loadTags, loadFacts, loadSharedVia} {
		if err := fill(ctx, tx, ids, found); err != nil {
			return nil, err
		}
	}
	docs := make([]model.Document, 0, len(found))
	for _, id := range ids {
		if d := found[id]; d != nil {
			docs = append(docs, *d)
			delete(found, id) // an id given twice
		}
	}
	return docs, nil
}

// loadTags reads the owner's tags and, unless the caller edits the owner's
// side, the caller's own.
func loadTags(ctx context.Context, tx pgx.Tx, ids []model.ID, docs map[model.ID]*model.Document) error {
	rows, err := tx.Query(ctx, `select dt.document_id, dt.state = 'suggested', t.id, t.tenant_id, t.name, t.color,
			case when t.tenant_id = any (app_read_tenants()) then t.parent_id end
		from document_tags dt join tags t on t.id = dt.tag_id join documents d on d.id = dt.document_id
		where dt.document_id = any ($1::uuid[])
			and (dt.tenant_id = d.tenant_id or (dt.tenant_id = any (app_read_tenants()) and not d.tenant_id = any (app_edit_tenants())))
		order by lower(t.name), t.id`, ids)
	if err != nil {
		return err
	}
	var id model.ID
	var suggested bool
	var t model.Tag
	_, err = pgx.ForEachRow(rows, []any{&id, &suggested, &t.ID, &t.TenantID, &t.Name, &t.Color, &t.ParentID}, func() error {
		switch d := docs[id]; {
		case d == nil:
		case suggested:
			d.SuggestedTags = append(d.SuggestedTags, t)
		default:
			d.Tags = append(d.Tags, t)
		}
		return nil
	})
	return err
}

func loadFacts(ctx context.Context, tx pgx.Tx, ids []model.ID, docs map[model.ID]*model.Document) error {
	rows, err := tx.Query(ctx, `select document_id, id, key, type, value, coalesce(currency, ''), source, round(confidence::numeric, 3)::float8
		from facts where document_id = any ($1::uuid[]) order by id`, ids)
	if err != nil {
		return err
	}
	var id model.ID
	var f model.Fact
	_, err = pgx.ForEachRow(rows, []any{&id, &f.ID, &f.Key, &f.Type, &f.Value, &f.Currency, &f.Source, &f.Confidence}, func() error {
		if d := docs[id]; d != nil {
			d.Facts = append(d.Facts, f)
		}
		return nil
	})
	return err
}

// loadSharedVia lists all grants for the owner's side, and for others the ones
// that let them in.
func loadSharedVia(ctx context.Context, tx pgx.Tx, ids []model.ID, docs map[model.ID]*model.Document) error {
	rows, err := tx.Query(ctx, `select g.document_id, g.share_id, g.target_tenant, coalesce(t.name, '')
		from document_grants g left join app_directory() t on t.id = g.target_tenant
		where g.document_id = any ($1::uuid[]) order by g.share_id`, ids)
	if err != nil {
		return err
	}
	var id model.ID
	var v model.SharedVia
	_, err = pgx.ForEachRow(rows, []any{&id, &v.ShareID, &v.TargetTenantID, &v.TargetName}, func() error {
		if d := docs[id]; d != nil {
			d.Access.SharedVia = append(d.Access.SharedVia, v)
		}
		return nil
	})
	return err
}

// detail returns one document with everything around it, or pgx.ErrNoRows.
func detail(ctx context.Context, tx pgx.Tx, id model.ID) (d model.DocumentDetail, err error) {
	docs, err := load(ctx, tx, []model.ID{id})
	if err != nil {
		return d, err
	}
	if len(docs) == 0 {
		return d, pgx.ErrNoRows
	}
	d.Document = docs[0]

	if d.Suggestions, err = collect[model.Suggestion](ctx, tx, `select s.kind, s.target_tenant, coalesce(t.name, ''), s.reason
		from document_suggestions s left join app_directory() t on t.id = s.target_tenant
		where s.document_id = $1 and s.state = 'open' and `+sharing.StillSuggested+` order by s.id`, id); err != nil {
		return d, err
	}
	// The newest version of each.
	if d.Files, err = collect[model.DocumentFile](ctx, tx, `select distinct on (f.role) f.role, f.mime, f.size, f.filename, f.version,
			coalesce(nullif(f.protection, 'none'), ''), f.role = 'archive' and not exists (select 1 from document_files o
				where o.document_id = f.document_id and o.role = 'original' and o.sha256 = f.sha256)
		from document_files f where f.document_id = $1 and f.role <> 'page_image' order by f.role, f.version desc`, id); err != nil {
		return d, err
	}
	if d.Links, err = loadLinks(ctx, tx, id); err != nil {
		return d, err
	}
	if d.MadeOf, err = collect[model.Part](ctx, tx, `select id, title, page_count from documents where part_of = $1 and not part_copy order by part_no`, id); err != nil {
		return d, err
	}
	whole, err := collect[model.Part](ctx, tx, `select w.id, w.title, w.page_count from documents d join documents w on w.id = d.part_of where d.id = $1`, id)
	if err != nil {
		return d, err
	}
	if len(whole) > 0 {
		d.PartOf = &whole[0]
	}
	if d.Duplicates, err = collect[model.Part](ctx, tx, `select id, title, page_count from documents where part_of = $1 and part_copy order by part_no`, id); err != nil {
		return d, err
	}
	// Shares through tags and channels are in access.sharedVia. A recipient
	// cannot change any, so the list is only for the owner's side.
	if d.Shares, err = collect[model.Share](ctx, tx, `select s.id, 'document', s.document_id, d.title, s.owner_tenant, s.target_tenant,
			coalesce(t.name, ''), coalesce(t.kind, 'person'), s.permission, s.created_at
		from shares s join documents d on d.id = s.document_id and d.tenant_id = s.owner_tenant
		left join app_directory() t on t.id = s.target_tenant
		where s.document_id = $1 and s.revoked_at is null and s.owner_tenant = any (app_read_tenants()) order by s.id`, id); err != nil {
		return d, err
	}
	d.History, err = loadHistory(ctx, tx, id)
	return d, err
}

// loadHistory returns the entries of the owner, newest first. Somebody who also
// belongs to an earlier owner sees that time too. Both sides of a move have an
// entry about it; one is enough.
func loadHistory(ctx context.Context, tx pgx.Tx, id model.ID) ([]model.HistoryEntry, error) {
	rows, err := tx.Query(ctx, `select a.at, a.actor_name, a.action, a.detail::text from audit_log a join documents d on d.id = a.document_id
		where a.document_id = $1 and d.tenant_id = any (app_read_tenants())
			and (a.tenant_id = d.tenant_id or a.action not in ('moved', 'handover_accepted'))
		order by a.at desc, a.id desc limit $2`, id, historyLimit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (h model.HistoryEntry, err error) {
		var detail string
		if err = row.Scan(&h.At, &h.Actor, &h.Action, &detail); err == nil {
			err = json.Unmarshal([]byte(detail), &h.Detail)
		}
		return h, err
	})
}

// loadLinks lists the links of a document. A link between two documents shows
// at both of them, under the current title of the other one. A bank transaction
// is only for the owner's side.
func loadLinks(ctx context.Context, tx pgx.Tx, id model.ID) ([]model.Link, error) {
	return collect[model.Link](ctx, tx, `select l.id, l.kind, coalesce(o.id::text, l.target_id, ''), coalesce(o.title, l.title), coalesce(l.url, '')
		from links l left join documents o on l.kind = 'document'
			and o.id = case when l.document_id = $1 then l.target_document_id else l.document_id end
		where (l.document_id = $1 or l.target_document_id = $1) and (l.kind <> 'firefly' or exists (
			select 1 from documents d where d.id = l.document_id and d.tenant_id = any (app_read_tenants()))) order by l.id`, id)
}

// collect reads rows into structs by position.
func collect[T any](ctx context.Context, tx pgx.Tx, sql string, args ...any) ([]T, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[T])
}
