// Package taxonomy manages tags, correspondents and categories.
package taxonomy

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/db"
	"aktenfuchs/internal/documents/lock"
	"aktenfuchs/internal/documents/text"
	"aktenfuchs/internal/events"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
)

// documentsOf finds the documents that change with an entry.
var documentsOf = map[string]string{
	"tags":           `select document_id from document_tags where tag_id = $1`,
	"correspondents": `select id from documents where correspondent_id = $1`,
	"categories":     `select id from documents where category_id = $1 union select document_id from document_categories where category_id = $1`,
}

type module struct {
	app *app.App
}

// Register adds the module to the application.
func Register(a *app.App) error {
	m := &module{app: a}
	a.Handle("GET /tags", list(m, listTags))
	a.Handle("POST /tags", m.createTag)
	a.Handle("PATCH /tags/{id}", m.changeTag)
	a.Handle("DELETE /tags/{id}", m.remove("tags"))
	a.Handle("POST /tags/{id}/merge", m.merge("tags", mergeTags))

	a.Handle("GET /correspondents", list(m, listCorrespondents))
	a.Handle("POST /correspondents", m.createCorrespondent)
	a.Handle("PATCH /correspondents/{id}", m.changeCorrespondent)
	a.Handle("DELETE /correspondents/{id}", m.remove("correspondents"))
	a.Handle("POST /correspondents/{id}/merge", m.merge("correspondents", mergeCorrespondents))

	a.Handle("GET /categories", list(m, listCategories))
	a.Handle("POST /categories", m.createCategory)
	a.Handle("PATCH /categories/{id}", m.changeCategory)
	a.Handle("DELETE /categories/{id}", m.remove("categories"))
	a.Handle("POST /categories/{id}/merge", m.merge("categories", mergeCategories))
	return nil
}

// list answers with the entries of one tenant or of all the caller belongs to.
// Tags of other owners, which are visible on shared documents, are not a list
// to pick from and stay out.
func list[T any](m *module, load func(ctx context.Context, tx pgx.Tx, tenant, id model.ID) ([]T, error)) httpx.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		tenant, err := httpx.QueryID(r, "tenant")
		if err != nil {
			return err
		}
		var page model.Page[T]
		if err := m.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
			page.Items, err = load(ctx, tx, tenant, "")
			return err
		}); err != nil {
			return err
		}
		page.Total = len(page.Items)
		return httpx.JSON(w, http.StatusOK, page)
	}
}

// write runs fn, which returns the id of what it made or changed, and answers
// with the entry.
func write[T any](m *module, w http.ResponseWriter, r *http.Request, status int, load func(ctx context.Context, tx pgx.Tx, tenant, id model.ID) ([]T, error),
	fn func(ctx context.Context, tx pgx.Tx) (model.ID, error)) error {
	var out []T
	if err := m.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		id, err := fn(ctx, tx)
		if err != nil {
			return taken(err)
		}
		if out, err = load(ctx, tx, "", id); err == nil && len(out) == 0 {
			err = pgx.ErrNoRows
		}
		return err
	}); err != nil {
		return err
	}
	return httpx.JSON(w, status, out[0])
}

func taken(err error) error {
	if db.IsCode(err, "23505") {
		return httpx.ErrConflict.With("This name is already in use.")
	}
	return err
}

// checkOwner makes sure that a tenant can own lists and that the caller edits it.
func checkOwner(ctx context.Context, tx pgx.Tx, tenant model.ID) error {
	var ok bool
	if tenant == "" {
		return httpx.Invalid("tenantId", "required")
	}
	if err := tx.QueryRow(ctx, `select $1::uuid = any (app_edit_tenants())`, tenant).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return httpx.ErrForbidden
	}
	if err := tx.QueryRow(ctx, `select kind <> 'virtual' from tenants where id = $1`, tenant).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return httpx.Invalid("tenantId", "invalid")
	}
	return nil
}

// owned returns the tenant of an entry the caller may change. Entries of
// others do not exist, except for tags that the caller sees on a document.
func owned(ctx context.Context, tx pgx.Tx, table string, id model.ID) (tenant model.ID, err error) {
	var ok bool
	err = tx.QueryRow(ctx, `select tenant_id, tenant_id = any (app_edit_tenants()) from `+table+` where id = $1`, id).Scan(&tenant, &ok)
	if err == nil && !ok {
		err = httpx.ErrForbidden
	}
	return tenant, err
}

func (m *module) remove(table string) httpx.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		id, err := httpx.PathID(r, "id")
		if err != nil {
			return err
		}
		if err := m.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
			tenant, err := owned(ctx, tx, table, id)
			if err != nil {
				return err
			}
			if err := hold(ctx, tx, table, tenant, id); err != nil {
				return err
			}
			if table == "tags" {
				if err := tellRecipients(ctx, tx, tenant, id); err != nil {
					return err
				}
			}
			_, err = tx.Exec(ctx, `delete from `+table+` where id = $1`, id)
			return err
		}); err != nil {
			return err
		}
		return httpx.NoContent(w)
	}
}

// merge makes one entry out of two of the same tenant.
func (m *module) merge(table string, fn func(ctx context.Context, tx pgx.Tx, tenant, from, into model.ID, share bool) error) httpx.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		from, err := httpx.PathID(r, "id")
		if err != nil {
			return err
		}
		in, err := httpx.Decode[struct {
			IntoID model.ID `json:"intoId"`
			Share  bool     `json:"share"` // yes, also with whom the other one is shared
		}](r)
		if err != nil {
			return err
		}
		if err := m.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
			tenant, err := owned(ctx, tx, table, from)
			if err != nil {
				return err
			}
			var valid bool
			if err := tx.QueryRow(ctx, `select $1::uuid <> $2::uuid and exists (select 1 from `+table+` where id = $2::uuid and tenant_id = $3)`, from, in.IntoID, tenant).Scan(&valid); err != nil {
				return err
			}
			if !valid {
				return httpx.Invalid("intoId", "invalid")
			}
			if err := hold(ctx, tx, table, tenant, from, in.IntoID); err != nil {
				return err
			}
			return fn(ctx, tx, tenant, from, in.IntoID, in.Share)
		}); err != nil {
			return err
		}
		return httpx.NoContent(w)
	}
}

// serialize lets one change of a tenant's lists run at a time. Take it before
// everything else.
func serialize(ctx context.Context, tx pgx.Tx, tenant model.ID) error {
	_, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended('aktenfuchs.lists.' || $1::text, 0))`, string(tenant))
	return err
}

// hold locks an entry that is about to change, with the documents that carry
// its name, and further ones. It returns pgx.ErrNoRows if one is gone.
func hold(ctx context.Context, tx pgx.Tx, table string, tenant, id model.ID, more ...model.ID) error {
	if err := serialize(ctx, tx, tenant); err != nil {
		return err
	}
	ids := append([]model.ID{id}, more...)
	return lock.With(ctx, tx, documentsOf[table], id, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `select 1 from `+table+` where id = any ($1::uuid[]) and tenant_id = $2 order by id for update`, ids, tenant)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != int64(len(ids)) {
			return pgx.ErrNoRows
		}
		if table == "tags" { // they share documents
			return lock.Shares(ctx, tx, tenant)
		}
		return nil
	})
}

// tellRecipients tells the ones a tag is shared with that they see other
// documents than before.
func tellRecipients(ctx context.Context, tx pgx.Tx, tenant model.ID, tags ...model.ID) error {
	var audience []model.ID
	if err := tx.QueryRow(ctx, `select array(select distinct target_tenant from shares where tag_id = any ($1::uuid[]) and revoked_at is null)`, tags).Scan(&audience); err != nil {
		return err
	}
	if len(audience) == 0 {
		return nil
	}
	return events.Publish(ctx, tx, events.Event{Type: events.TypeMembership, Tenant: tenant, Audience: audience})
}

// checkName cleans a name in place. Nil means that it does not change.
func checkName(name *string) (bad []string) {
	if name == nil {
		return nil
	}
	if *name = text.Line(*name); *name == "" {
		return []string{"name", "required"}
	}
	if len(*name) > text.MaxName {
		return []string{"name", "too_long"}
	}
	return nil
}
