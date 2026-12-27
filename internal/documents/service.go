package documents

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/db"
	"aktenfuchs/internal/documents/lock"
	"aktenfuchs/internal/documents/text"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/shares/sharing"
	"aktenfuchs/internal/tenancy"
)

// Get implements app.Documents.
func (m *module) Get(ctx context.Context, id model.ID) (d model.DocumentDetail, err error) {
	err = m.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		d, err = detail(ctx, tx, id)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		err = httpx.ErrNotFound
	}
	return d, err
}

// ByIDs implements app.Documents.
func (m *module) ByIDs(ctx context.Context, ids []model.ID) (docs []model.Document, err error) {
	err = m.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		docs, err = load(ctx, tx, ids)
		return err
	})
	return docs, err
}

// File implements app.Documents. A filed document stays as it is, so that a
// job can call it again. Documents still in processing may be filed: that is
// how automatic filing and the import end.
func (m *module) File(ctx context.Context, tx pgx.Tx, id model.ID, auto bool) error {
	t, err := open(ctx, tx, id, mayOwn)
	if err != nil {
		return err
	}
	switch t.status {
	case model.StatusFiled:
		return nil
	case model.StatusTrashed:
		return httpx.ErrConflict.With("The document is in the trash.")
	}
	// To file is not to share, whoever does it: a suggested tag that would let
	// somebody else in, or let them do more, waits until a person sets it.
	if _, err := tx.Exec(ctx, `insert into document_suggestions (document_id, kind, target_tenant, reason)
		select distinct dt.document_id, 'share', s.target_tenant, $2::text from document_tags dt
			join shares s on s.tag_id = dt.tag_id and s.owner_tenant = dt.tenant_id and s.revoked_at is null
			where dt.document_id = $1 and dt.tenant_id = $3 and dt.state = 'suggested' and not exists (
				select 1 from document_grants g where g.document_id = dt.document_id and g.target_tenant = s.target_tenant)
		on conflict do nothing`, id, model.ReasonTagShares, t.tenant); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `update document_tags dt set state = 'confirmed', confirmed_by_filing = true
		where dt.document_id = $1 and dt.tenant_id = $2 and dt.state = 'suggested' and not exists (
			select 1 from shares s where s.tag_id = dt.tag_id and s.owner_tenant = dt.tenant_id and s.revoked_at is null and not exists (
				select 1 from document_grants g where g.document_id = dt.document_id and g.target_tenant = s.target_tenant and g.permission in (s.permission, 'edit')))`,
		id, t.tenant); err != nil {
		return err
	}
	if !auto {
		// Who files has seen the other suggestions. "dismissed" lets unfile bring them back.
		if err := settleSuggestions(ctx, tx, id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update document_suggestions g set state = 'dismissed' where document_id = $1 and state = 'open' and not (kind = 'share' and exists (
			select 1 from document_tags dt join shares s on s.tag_id = dt.tag_id and s.owner_tenant = dt.tenant_id and s.revoked_at is null
			where dt.document_id = g.document_id and dt.tenant_id = $2 and dt.state = 'suggested' and s.target_tenant = g.target_tenant))`, id, t.tenant); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `update documents set status = 'filed', filed_at = now(), updated_at = now() where id = $1`, id); err != nil {
		return err
	}
	if err := sharing.Optional(m.app.Services.Deadlines().Derive(ctx, tx, id)); err != nil {
		return err
	}
	if err := sharing.Optional(m.app.Services.Notifier().DocumentFiled(ctx, tx, id)); err != nil {
		return err
	}
	if err := t.audit(ctx, tx, model.HistoryFiled, map[string]any{"auto": auto}); err != nil {
		return err
	}
	db.AfterCommit(ctx, m.app.Metrics.Filed.WithLabelValues(map[bool]string{false: "person", true: "machine"}[auto]).Inc)
	return t.changed(ctx, tx)
}

// SetAIPolicy implements app.Documents. The database deletes the embeddings.
func (m *module) SetAIPolicy(ctx context.Context, tx pgx.Tx, id model.ID, p model.AIPolicy) error {
	if p != model.AIStandard && p != model.AINone {
		return httpx.Invalid("aiPolicy", "invalid")
	}
	if err := lock.Stacks(ctx, tx, false, id); err != nil {
		return err
	}
	return m.setPolicy(ctx, tx, id, p, false)
}

// setPolicy is SetAIPolicy for a document that is locked. withWhole is for a part
// that follows its stack.
func (m *module) setPolicy(ctx context.Context, tx pgx.Tx, id model.ID, p model.AIPolicy, withWhole bool) error {
	t, err := check(ctx, tx, id, mayOwn)
	if errors.Is(err, httpx.ErrPartOfStack) && t.owned && (withWhole || p == model.AINone) {
		err = nil // a part can always be closed, and closes the stack with it
	}
	if err != nil {
		return err
	}
	if p == model.AIStandard && t.policy != p {
		if err := m.openParts(ctx, tx, id); err != nil {
			return err
		}
	}
	if t.policy != p {
		if _, err := tx.Exec(ctx, `update documents set ai_policy = $2, part_closed = $3, updated_at = now() where id = $1`, id, string(p), withWhole && p == model.AINone); err != nil {
			return err
		}
		if err := t.audit(ctx, tx, model.HistoryPolicyChanged, map[string]any{"policy": string(p)}); err != nil {
			return err
		}
	} else if !withWhole { // now it is their own decision
		if _, err := tx.Exec(ctx, `update documents set part_closed = false where id = $1 and part_closed`, id); err != nil {
			return err
		}
	}
	if p == model.AINone {
		if err := m.closeParts(ctx, tx, id); err != nil {
			return err
		}
	}
	if t.policy == p {
		return nil
	}
	if p == model.AIStandard && !withWhole {
		if err := m.app.Services.Ingestor().Reprocess(ctx, tx, id, model.ReprocessOptions{}); err != nil {
			return err
		}
	}
	return t.changed(ctx, tx)
}

// AddTags implements app.Documents.
func (m *module) AddTags(ctx context.Context, tx pgx.Tx, id model.ID, names []string) error {
	t, err := open(ctx, tx, id, mayRead)
	if err != nil {
		return err
	}
	tenant := t.tenant
	if !t.owned {
		if tenant, err = t.overlay(ctx, tx); err != nil {
			return err
		}
	}
	var tags []model.ID
	names = slices.Clone(names)
	slices.SortFunc(names, func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) }) // new ones in the same order for everybody
	for _, name := range names {
		name = text.Line(name)
		if name == "" {
			continue
		}
		if len(name) > text.MaxName {
			return httpx.Invalid("tags", "too_long")
		}
		if _, err := tx.Exec(ctx, `insert into tags (tenant_id, name) values ($1, $2) on conflict (tenant_id, lower(name)) do nothing`, tenant, name); err != nil {
			return err
		}
		var tag model.ID
		if err := tx.QueryRow(ctx, `select id from tags where tenant_id = $1 and lower(name) = lower($2)`, tenant, name).Scan(&tag); err != nil {
			return err
		}
		tags = append(tags, tag)
	}
	if len(tags) == 0 {
		return nil
	}
	if err := confirmTags(ctx, tx, id, tags); err != nil {
		return err
	}
	return t.tagged(ctx, tx, tenant)
}

// lockTags keeps tags from being deleted or merged. Call it before the first
// change of a document's tags, which locks the owner's shares.
func lockTags(ctx context.Context, tx pgx.Tx, tags []model.ID) error {
	_, err := tx.Exec(ctx, `select 1 from tags where id = any ($1::uuid[]) order by id for key share`, tags)
	return err
}

// confirmTags sets tags, as a person does it: a suggestion becomes a confirmed
// tag that unfile leaves alone. The caller has checked whose tags they are.
func confirmTags(ctx context.Context, tx pgx.Tx, doc model.ID, tags []model.ID) error {
	source := "import"
	if a, _ := tenancy.For(ctx); a.UserID != "" {
		source = "user"
	}
	if err := lockTags(ctx, tx, tags); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `insert into document_tags (tenant_id, document_id, tag_id, state, source)
		select t.tenant_id, $1::uuid, t.id, 'confirmed', $3::text from tags t where t.id = any ($2::uuid[])
		on conflict (document_id, tag_id) do update set state = 'confirmed', confirmed_by_filing = false`, doc, tags, source)
	return err
}

// tagged ends a change of tags that belong to tenant.
func (t target) tagged(ctx context.Context, tx pgx.Tx, tenant model.ID) error {
	if !t.owned { // nobody else's business
		return t.publish(ctx, tx, tenant, nil)
	}
	if err := settleSuggestions(ctx, tx, t.id); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `update documents set updated_at = now() where id = $1`, t.id); err != nil {
		return err
	}
	if err := t.audit(ctx, tx, model.HistoryUpdated, map[string]any{"fields": []string{"tagIds"}}); err != nil {
		return err
	}
	return t.changed(ctx, tx)
}

// settleSuggestions closes suggestions to share with somebody who has access now.
func settleSuggestions(ctx context.Context, tx pgx.Tx, doc model.ID) error {
	_, err := tx.Exec(ctx, `update document_suggestions s set state = 'done' where s.document_id = $1 and s.kind = 'share' and s.state = 'open'
		and exists (select 1 from document_grants g where g.document_id = s.document_id and g.target_tenant = s.target_tenant)`, doc)
	return err
}

// AddLink implements app.Documents.
func (m *module) AddLink(ctx context.Context, tx pgx.Tx, id model.ID, l model.Link) error {
	_, err := addLink(ctx, tx, id, l)
	return err
}

func addLink(ctx context.Context, tx pgx.Tx, id model.ID, l model.Link) (link model.ID, err error) {
	t, err := open(ctx, tx, id, mayOwn)
	if err != nil {
		return "", err
	}
	l.Title, l.TargetID, l.URL = text.Line(l.Title), text.Line(l.TargetID), strings.TrimSpace(l.URL)
	var other model.ID
	switch l.Kind {
	case model.LinkDocument:
		if other, err = model.ParseID(l.TargetID); err != nil || other == id {
			return "", httpx.Invalid("targetId", "invalid")
		}
		var visible bool
		if err := tx.QueryRow(ctx, `select exists (select 1 from documents where id = $1)`, other).Scan(&visible); err != nil {
			return "", err
		}
		if !visible {
			return "", httpx.Invalid("targetId", "invalid")
		}
		l.TargetID, l.URL, l.Title = "", "", "" // shown with the title that it has then
	case model.LinkURL:
		if l.URL == "" {
			return "", httpx.Invalid("url", "required")
		}
	case model.LinkFirefly, model.LinkMail:
		if l.URL == "" && l.TargetID == "" {
			return "", httpx.Invalid("targetId", "required")
		}
	default:
		return "", httpx.Invalid("kind", "invalid")
	}
	if l.URL != "" && !safeURL(l.URL) {
		return "", httpx.Invalid("url", "invalid")
	}
	if len(l.TargetID) > text.MaxTitle {
		return "", httpx.Invalid("targetId", "too_long")
	}
	if len(l.Title) > text.MaxTitle {
		return "", httpx.Invalid("title", "too_long")
	}
	if l.Title == "" && l.Kind != model.LinkDocument {
		l.Title = l.URL
		if l.Title == "" {
			l.Title = l.TargetID
		}
	}

	// The lock on the document keeps a second one from slipping in.
	err = tx.QueryRow(ctx, `select id from links where kind = $2::text and case when $2::text = 'document'
			then (document_id = $1::uuid and target_document_id = $3::uuid) or (document_id = $3::uuid and target_document_id = $1::uuid)
			else document_id = $1::uuid and coalesce(target_id, '') = $4::text and ($4::text <> '' or coalesce(url, '') = $5::text) end
		order by id limit 1`, id, string(l.Kind), other, l.TargetID, l.URL).Scan(&link)
	if err == nil {
		return link, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	link = model.NewID()
	if _, err := tx.Exec(ctx, `insert into links (id, document_id, kind, target_document_id, target_id, title, url)
		values ($1, $2, $3, $4::uuid, nullif($5::text, ''), $6, nullif($7::text, ''))`, link, id, string(l.Kind), other, l.TargetID, l.Title, l.URL); err != nil {
		return "", err
	}
	return link, t.changed(ctx, tx)
}

// safeURL reports whether people may follow the address.
func safeURL(s string) bool {
	u, err := url.Parse(s)
	if err != nil || len(s) > text.MaxURL {
		return false
	}
	if u.Scheme == "mailto" {
		return u.Opaque != ""
	}
	return slices.Contains([]string{"http", "https"}, u.Scheme) && u.Host != ""
}
