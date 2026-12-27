package documents

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/db"
	"aktenfuchs/internal/events"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/shares/sharing"
)

const selectHandovers = `select h.id, h.document_id, h.title, h.from_tenant, coalesce(f.name, ''), h.to_tenant, coalesce(t.name, ''), h.created_at
	from handovers h left join app_directory() f on f.id = h.from_tenant left join app_directory() t on t.id = h.to_tenant
	where h.state = 'open' and ($1::uuid is null or h.id = $1::uuid) order by h.created_at desc, h.id desc`

// offer gives a document to somebody whose tenant the caller cannot edit.
func (m *module) offer(w http.ResponseWriter, r *http.Request) error {
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return err
	}
	in, err := decodeTarget(r)
	if err != nil {
		return err
	}
	var h model.Handover
	if err := m.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) (err error) {
		h, err = m.makeOffer(ctx, tx, id, in)
		return err
	}); err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusCreated, h)
}

func (m *module) makeOffer(ctx context.Context, tx pgx.Tx, id model.ID, in newOwner) (h model.Handover, err error) {
	to := in.TenantID
	t, err := open(ctx, tx, id, mayOwn)
	if err != nil {
		return h, err
	}
	if t.status == model.StatusTrashed {
		return h, errTrashed
	}
	// Where the caller is editor, "move" does it at once.
	var valid bool
	if err = tx.QueryRow(ctx, `select exists (select 1 from app_directory() t where t.id = $1 and t.kind <> 'virtual')
		and not $1::uuid = any (app_edit_tenants())`, to).Scan(&valid); err != nil {
		return h, err
	}
	if !valid {
		return h, httpx.Invalid("tenantId", "invalid")
	}
	hid := model.NewID()
	_, err = tx.Exec(ctx, `insert into handovers (id, document_id, title, from_tenant, to_tenant, with_mail, created_by) values ($1, $2, $3, $4, $5, $6, app_user())`,
		hid, id, t.title, t.tenant, to, in.WithMail)
	if db.IsCode(err, "23505") {
		return h, httpx.ErrConflict.With("The document is already on offer.")
	}
	if err != nil {
		return h, err
	}
	if h, err = findHandover(ctx, tx, hid); err != nil {
		return h, err
	}
	if _, err = tx.Exec(ctx, `update document_suggestions set state = 'done' where document_id = $1 and kind = 'owner' and target_tenant = $2 and state = 'open'`, id, to); err != nil {
		return h, err
	}
	if err = t.audit(ctx, tx, model.HistoryHandoverOffered, map[string]any{"to": h.ToName}); err != nil {
		return h, err
	}
	if err = sharing.Optional(m.app.Services.Notifier().Notify(ctx, tx, model.Notification{
		Kind: model.NotifyHandover, Tenant: to, Document: id, Params: map[string]any{"title": h.Title, "from": h.FromName, "tenantId": h.FromTenantID},
		Href: "/settings/people", DedupeKey: "handover:" + string(hid),
	})); err != nil {
		return h, err
	}
	if err = t.changed(ctx, tx); err != nil {
		return h, err
	}
	if err = tellHandover(ctx, tx, h.FromTenantID, h.ToTenantID); err != nil {
		return h, err
	}
	return h, sharing.CountSent(ctx, tx, 1)
}

// tellHandover says that the list of handovers has changed. The recipient of an
// offer does not see the document, so it is not an event about it.
func tellHandover(ctx context.Context, tx pgx.Tx, from, to model.ID) error {
	return events.Publish(ctx, tx, events.Event{Type: events.TypeMembership, Tenant: from, Audience: []model.ID{to}})
}

// findHandover returns an open handover that the caller gives or gets.
func findHandover(ctx context.Context, tx pgx.Tx, id model.ID) (h model.Handover, err error) {
	list, err := collect[model.Handover](ctx, tx, selectHandovers, id)
	if err == nil && len(list) == 0 {
		err = pgx.ErrNoRows
	}
	if err != nil {
		return h, err
	}
	return list[0], nil
}

func (m *module) listHandovers(w http.ResponseWriter, r *http.Request) error {
	var page model.Page[model.Handover]
	if err := m.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) (err error) {
		page.Items, err = collect[model.Handover](ctx, tx, selectHandovers, model.ID(""))
		return err
	}); err != nil {
		return err
	}
	page.Total = len(page.Items)
	return httpx.JSON(w, http.StatusOK, page)
}

// answer runs fn on an open handover of the path. With move, the document is
// about to change its owner.
func (m *module) answer(w http.ResponseWriter, r *http.Request, move bool, fn func(ctx context.Context, tx pgx.Tx, h model.Handover) error) error {
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return err
	}
	if err := m.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select app_lock_handover($1, $2)`, id, move); err != nil {
			return err
		}
		h, err := findHandover(ctx, tx, id)
		if err != nil {
			return err
		}
		return fn(ctx, tx, h)
	}); err != nil {
		return err
	}
	return httpx.NoContent(w)
}

func (m *module) acceptHandover(w http.ResponseWriter, r *http.Request) error {
	return m.answer(w, r, true, func(ctx context.Context, tx pgx.Tx, h model.Handover) error {
		if err := needEditor(ctx, tx, h.ToTenantID); err != nil {
			return err
		}
		// The database tells the old side and writes both histories.
		_, err := tx.Exec(ctx, `select app_accept_handover($1)`, h.ID)
		if db.IsCode(err, "23505") {
			return httpx.ErrConflict.With("You already have this file.")
		}
		if err != nil {
			return err
		}
		if err := events.PublishDocument(ctx, tx, h.DocumentID); err != nil {
			return err
		}
		return tellHandover(ctx, tx, h.ToTenantID, h.FromTenantID)
	})
}

func (m *module) declineHandover(w http.ResponseWriter, r *http.Request) error {
	return m.answer(w, r, false, func(ctx context.Context, tx pgx.Tx, h model.Handover) error {
		if err := needEditor(ctx, tx, h.ToTenantID); err != nil {
			return err
		}
		if err := closeHandover(ctx, tx, h.ID, "declined"); err != nil {
			return err
		}
		return tellHandover(ctx, tx, h.ToTenantID, h.FromTenantID)
	})
}

func (m *module) withdrawHandover(w http.ResponseWriter, r *http.Request) error {
	return m.answer(w, r, false, func(ctx context.Context, tx pgx.Tx, h model.Handover) error {
		if err := needEditor(ctx, tx, h.FromTenantID); err != nil {
			return err
		}
		return withdraw(ctx, tx, h)
	})
}

func withdraw(ctx context.Context, tx pgx.Tx, h model.Handover) error {
	if err := closeHandover(ctx, tx, h.ID, "withdrawn"); err != nil {
		return err
	}
	// Taking the offer back leaves everything as it was.
	if _, err := tx.Exec(ctx, `update document_suggestions set state = 'open' where document_id = $1 and kind = 'owner' and target_tenant = $2 and state = 'done'`,
		h.DocumentID, h.ToTenantID); err != nil {
		return err
	}
	return tellHandover(ctx, tx, h.FromTenantID, h.ToTenantID)
}

// withdrawOffer ends an open offer of the document, if there is one.
func withdrawOffer(ctx context.Context, tx pgx.Tx, t target) error {
	ids, err := collect[struct{ ID model.ID }](ctx, tx, `select id from handovers where document_id = $1 and from_tenant = $2 and state = 'open'`, t.id, t.tenant)
	if err != nil {
		return err
	}
	for _, x := range ids {
		h, err := findHandover(ctx, tx, x.ID)
		if err != nil {
			return err
		}
		if err := withdraw(ctx, tx, h); err != nil {
			return err
		}
	}
	return nil
}

func closeHandover(ctx context.Context, tx pgx.Tx, id model.ID, state string) error {
	tag, err := tx.Exec(ctx, `update handovers set state = $2, decided_at = now() where id = $1 and state = 'open'`, id, state)
	if err == nil && tag.RowsAffected() == 0 {
		err = httpx.ErrNotFound // somebody was faster
	}
	return err
}

func needEditor(ctx context.Context, tx pgx.Tx, tenant model.ID) error {
	var ok bool
	if err := tx.QueryRow(ctx, `select $1::uuid = any (app_edit_tenants())`, tenant).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return httpx.ErrForbidden
	}
	return nil
}
