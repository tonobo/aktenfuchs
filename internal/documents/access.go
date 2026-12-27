package documents

import (
	"context"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/documents/lock"
	"aktenfuchs/internal/events"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
)

// Rights that a change needs.
const (
	mayRead right = iota // enough for own tags and an own category
	mayEdit              // title, date, sender, facts: the owner's side or an edit share
	mayOwn               // everything else: editors of the owner
)

type right int

// target is a document that is about to change.
type target struct {
	id       model.ID
	tenant   model.ID
	title    string
	status   model.DocStatus
	policy   model.AIPolicy
	source   model.SourceKind
	owned    bool       // the caller edits the owner's side
	editable bool       // owned, or shared for editing
	audience []model.ID // who sees it now through a share, as far as the caller knows
}

// open locks the document for a change. It returns pgx.ErrNoRows if the
// caller does not see it, and ErrForbidden if the caller may not do this.
func open(ctx context.Context, tx pgx.Tx, id model.ID, need right) (t target, err error) {
	if err = lock.Documents(ctx, tx, id); err != nil {
		return t, err
	}
	return check(ctx, tx, id, need)
}

// openToLeave is open for a move or a deletion. It also waits for changes that
// only refer to the document.
func openToLeave(ctx context.Context, tx pgx.Tx, id model.ID) (t target, err error) {
	if err = lock.Stacks(ctx, tx, true, id); err != nil {
		return t, err
	}
	return check(ctx, tx, id, mayOwn)
}

func check(ctx context.Context, tx pgx.Tx, id model.ID, need right) (t target, err error) {
	t.id = id
	err = tx.QueryRow(ctx, `select d.tenant_id, d.title, d.status, d.ai_policy, d.source_kind, d.tenant_id = any (app_edit_tenants()),
			d.tenant_id = any (app_edit_tenants()) or d.part_of is null and exists (select 1 from document_grants g where g.document_id = d.id and g.permission = 'edit' and g.target_tenant = any (app_edit_tenants())),
			array(select distinct g.target_tenant from document_grants g where g.document_id = d.id)
		from documents d where d.id = $1`, id).Scan(&t.tenant, &t.title, &t.status, &t.policy, &t.source, &t.owned, &t.editable, &t.audience)
	if err != nil {
		return t, err
	}
	if need == mayOwn && !t.owned || need == mayEdit && !t.editable {
		return t, httpx.ErrForbidden
	}
	if t.status == model.StatusPart && (need != mayRead || t.owned) { // recipients keep their own tags on it
		return t, httpx.ErrPartOfStack
	}
	return t, nil
}

// changed tells everybody who saw the document before or sees it now.
func (t target) changed(ctx context.Context, tx pgx.Tx) error {
	return t.publish(ctx, tx, t.tenant, t.audience)
}

func (t target) publish(ctx context.Context, tx pgx.Tx, tenant model.ID, audience []model.ID) error {
	e := model.DocumentEvent{ID: t.id}
	if err := tx.QueryRow(ctx, `select status, coalesce(processing_step, '') from documents where id = $1`, t.id).Scan(&e.Status, &e.Step); err != nil {
		return err
	}
	return events.Publish(ctx, tx, events.Event{Type: events.TypeDocument, Tenant: tenant, Document: t.id, Audience: audience, Data: e})
}

// audit writes the history of the owner. Own tags and categories of recipients
// are their own business and are not in it.
func (t target) audit(ctx context.Context, tx pgx.Tx, action string, detail map[string]any) error {
	return events.Audit(ctx, tx, t.tenant, t.id, action, detail)
}

// overlay returns the tenant for the caller's own tags on somebody else's
// document.
func (t target) overlay(ctx context.Context, tx pgx.Tx) (id model.ID, err error) {
	if err = tx.QueryRow(ctx, `select app_overlay_tenant($1::uuid)`, t.id).Scan(&id); err == nil && id == "" {
		err = httpx.ErrForbidden
	}
	return id, err
}

// overlays returns all tenants whose tags and categories the caller may put on
// somebody else's document: the person's own, and a business it was shared
// with directly.
func (t target) overlays(ctx context.Context, tx pgx.Tx) (ids []model.ID, err error) {
	err = tx.QueryRow(ctx, `select array(select t.id from tenants t where t.user_id = app_user()
		or t.kind = 'business' and t.id = any (app_edit_tenants())
			and exists (select 1 from document_grants g where g.document_id = $1 and g.target_tenant = t.id))`, t.id).Scan(&ids)
	if err == nil && len(ids) == 0 {
		err = httpx.ErrForbidden
	}
	return ids, err
}
