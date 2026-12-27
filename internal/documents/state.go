package documents

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/db"
	"aktenfuchs/internal/documents/lock"
	"aktenfuchs/internal/duplicates"
	"aktenfuchs/internal/events"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
)

// historyDeleted is the entry of the tenant, not of the document, which is gone.
const historyDeleted = "deleted"

var errTrashed = httpx.ErrConflict.With("The document is in the trash.")

// fileByHand is "file" from the inbox. While a document is being processed, its
// tags and fields are still to come.
func (m *module) fileByHand(ctx context.Context, tx pgx.Tx, id model.ID) error {
	t, err := open(ctx, tx, id, mayOwn)
	if err != nil {
		return err
	}
	if t.status == model.StatusProcessing {
		return httpx.ErrConflict.With("The document is still being processed.")
	}
	return m.File(ctx, tx, id, false)
}

// unfile takes back exactly what filing did.
func (m *module) unfile(ctx context.Context, tx pgx.Tx, id model.ID) error {
	t, err := open(ctx, tx, id, mayOwn)
	if err != nil {
		return err
	}
	if t.status != model.StatusFiled {
		return httpx.ErrConflict.With("The document is not filed.")
	}
	for _, sql := range []string{
		`update document_tags dt set state = 'suggested', confirmed_by_filing = false from documents d
			where d.id = $1 and dt.document_id = d.id and dt.tenant_id = d.tenant_id and dt.confirmed_by_filing`,
		`update document_suggestions set state = 'open' where document_id = $1 and state = 'dismissed'`,
		`update documents set status = 'inbox', filed_at = null, updated_at = now() where id = $1`,
	} {
		if _, err := tx.Exec(ctx, sql, id); err != nil {
			return err
		}
	}
	if err := t.audit(ctx, tx, model.HistoryUnfiled, nil); err != nil {
		return err
	}
	return t.changed(ctx, tx)
}

func (m *module) remove(w http.ResponseWriter, r *http.Request) error {
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return err
	}
	fn := m.trash
	if r.URL.Query().Get("permanent") == "1" {
		fn = m.destroy
	}
	if err := m.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error { return fn(ctx, tx, id) }); err != nil {
		return err
	}
	return httpx.NoContent(w)
}

func (m *module) trash(ctx context.Context, tx pgx.Tx, id model.ID) error {
	t, err := open(ctx, tx, id, mayOwn)
	if err != nil || t.status == model.StatusTrashed {
		return err
	}
	if err := withdrawOffer(ctx, tx, t); err != nil { // nobody shall accept something from the trash
		return err
	}
	if _, err := tx.Exec(ctx, `update documents set trashed_from = status, status = 'trashed', trashed_at = now(), updated_at = now() where id = $1`, id); err != nil {
		return err
	}
	if err := t.audit(ctx, tx, model.HistoryTrashed, nil); err != nil {
		return err
	}
	return t.changed(ctx, tx)
}

func (m *module) restore(ctx context.Context, tx pgx.Tx, id model.ID) error {
	t, err := open(ctx, tx, id, mayOwn)
	if err != nil {
		return err
	}
	if t.status != model.StatusTrashed {
		return httpx.ErrConflict.With("The document is not in the trash.")
	}
	// Processing may have ended in the meantime, and nobody would take the
	// document out of that state again.
	if _, err := tx.Exec(ctx, `update documents d set trashed_from = null, trashed_at = null, updated_at = now(),
		status = case when trashed_from is null or trashed_from = 'processing' and not exists (
			select 1 from jobs j where j.document_id = d.id and j.state in ('queued', 'running')) then 'inbox' else trashed_from end
		where id = $1`, id); err != nil {
		return err
	}
	if err := t.audit(ctx, tx, model.HistoryRestored, nil); err != nil {
		return err
	}
	return t.changed(ctx, tx)
}

// destroy deletes a document from the trash for good, with its files.
func (m *module) destroy(ctx context.Context, tx pgx.Tx, id model.ID) error {
	t, err := openToLeave(ctx, tx, id)
	if err != nil {
		return err
	}
	if t.status != model.StatusTrashed {
		return httpx.ErrConflict.With("Only documents in the trash can be deleted for good.")
	}
	if err := t.changed(ctx, tx); err != nil { // as long as it is there
		return err
	}
	if err := events.Audit(ctx, tx, t.tenant, "", historyDeleted, map[string]any{"documentId": id}); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `select app_delete_document($1)`, id)
	return err
}

func (m *module) moveRoute(w http.ResponseWriter, r *http.Request) error {
	in, err := decodeTarget(r)
	if err != nil {
		return err
	}
	return m.change(func(ctx context.Context, tx pgx.Tx, id model.ID) error { return m.move(ctx, tx, id, in) })(w, r)
}

// newOwner is who gets a document.
type newOwner struct {
	TenantID model.ID `json:"tenantId"`
	// WithMail lets the text and the subject of the mail go along, of which
	// others than today will be readers.
	WithMail bool `json:"withMail"`
}

func decodeTarget(r *http.Request) (newOwner, error) {
	in, err := httpx.Decode[newOwner](r)
	if err == nil && in.TenantID == "" {
		err = httpx.Invalid("tenantId", "required")
	}
	return in, err
}

// move gives the document to another tenant that the caller edits too. The
// database takes tags along, ends the shares and keeps back the mail.
func (m *module) move(ctx context.Context, tx pgx.Tx, id model.ID, in newOwner) error {
	to := in.TenantID
	t, err := openToLeave(ctx, tx, id)
	if err != nil || t.tenant == to {
		return err
	}
	var editor, virtual bool
	var from, name string
	if err := tx.QueryRow(ctx, `select $2::uuid = any (app_edit_tenants()), coalesce((select kind = 'virtual' from tenants where id = $2::uuid), false),
			(select name from tenants where id = $1::uuid), coalesce((select name from tenants where id = $2::uuid), '')`, t.tenant, to).
		Scan(&editor, &virtual, &from, &name); err != nil {
		return err
	}
	switch {
	case virtual:
		return httpx.Invalid("tenantId", "invalid")
	case !editor:
		return httpx.ErrForbidden.With("You may not put documents there. Offer it to them instead.")
	case t.status == model.StatusTrashed:
		return errTrashed
	}
	if err := withdrawOffer(ctx, tx, t); err != nil { // here and not by the database, so that people are told
		return err
	}
	detail := map[string]any{"from": from, "to": name}
	if err := t.audit(ctx, tx, model.HistoryMoved, detail); err != nil {
		return err
	}
	if err := t.changed(ctx, tx); err != nil { // the recipients of today, who lose it
		return err
	}
	if _, err := tx.Exec(ctx, `select set_config('app.with_mail', case when $1::boolean then 'on' else '' end, true)`, in.WithMail); err != nil {
		return err
	}
	// "Addressed to somebody who is not here" was said about the old archive.
	if _, err := tx.Exec(ctx, `delete from facts where document_id = $1 and key = $2 and source = 'ai'`, id, model.FactRecipient); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `update documents set tenant_id = $2, updated_at = now() where id = $1`, id, to)
	if db.IsCode(err, "23505") {
		return httpx.ErrConflict.With("This file is already there.")
	}
	if err != nil {
		return err
	}
	t.tenant, t.audience = to, nil
	if err := t.audit(ctx, tx, model.HistoryMoved, detail); err != nil {
		return err
	}
	return t.changed(ctx, tx)
}

// Trash implements app.Documents.
func (m *module) Trash(ctx context.Context, tx pgx.Tx, id model.ID) error {
	for { // a stack can be a part itself, and a duplicate have another one
		// The outermost document, and what of it leads to this one.
		var whole, below model.ID
		var second bool
		err := tx.QueryRow(ctx, `with recursive up as (select id, part_of, part_copy from documents where id = $1
				union all select d.id, d.part_of, d.part_copy from up join documents d on d.id = up.part_of)
			select w.id, up.id, up.part_copy from up join up w on w.id = up.part_of where w.part_of is null`, id).Scan(&whole, &below, &second)
		if errors.Is(err, pgx.ErrNoRows) {
			return m.trash(ctx, tx, id)
		}
		if err != nil {
			return err
		}
		if err := lock.Stacks(ctx, tx, false, id); err != nil {
			return err
		}
		if second {
			_, err = duplicates.Separate(ctx, tx, &m.app.Services, below)
		} else {
			_, err = m.Apart(ctx, tx, whole)
		}
		if err != nil {
			return err
		}
	}
}

// Restore implements app.Documents.
func (m *module) Restore(ctx context.Context, tx pgx.Tx, id model.ID) error {
	return m.restore(ctx, tx, id)
}
