package taxonomy

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/documents/text"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
)

func listCategories(ctx context.Context, tx pgx.Tx, tenant, id model.ID) ([]model.Category, error) {
	rows, err := tx.Query(ctx, `select id, tenant_id, key, name, color from categories
		where tenant_id = any (app_read_tenants()) and ($1::uuid is null or tenant_id = $1::uuid) and ($2::uuid is null or id = $2::uuid)
		order by key is null, id`, tenant, id)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[model.Category])
}

func (m *module) createCategory(w http.ResponseWriter, r *http.Request) error {
	in, err := httpx.Decode[struct {
		TenantID model.ID `json:"tenantId"`
		Name     string   `json:"name"`
		Color    string   `json:"color"`
	}](r)
	if err != nil {
		return err
	}
	bad := checkName(&in.Name)
	if in.Color != "" && !text.Color(in.Color) {
		bad = append(bad, "color", "invalid")
	}
	if len(bad) > 0 {
		return httpx.Invalid(bad...)
	}
	return write(m, w, r, http.StatusCreated, listCategories, func(ctx context.Context, tx pgx.Tx) (model.ID, error) {
		if err := checkOwner(ctx, tx, in.TenantID); err != nil {
			return "", err
		}
		id := model.NewID()
		_, err := tx.Exec(ctx, `insert into categories (id, tenant_id, name, color) values ($1, $2, $3, coalesce(nullif($4::text, ''), '#a8a29e'))`,
			id, in.TenantID, in.Name, in.Color)
		return id, err
	})
}

// changeCategory: a built-in category that gets another name becomes an
// ordinary one, because the app would go on showing the translated name.
func (m *module) changeCategory(w http.ResponseWriter, r *http.Request) error {
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return err
	}
	in, err := httpx.Decode[struct {
		Name  *string `json:"name"`
		Color *string `json:"color"`
	}](r)
	if err != nil {
		return err
	}
	bad := checkName(in.Name)
	if in.Color != nil && !text.Color(*in.Color) {
		bad = append(bad, "color", "invalid")
	}
	if len(bad) > 0 {
		return httpx.Invalid(bad...)
	}
	return write(m, w, r, http.StatusOK, listCategories, func(ctx context.Context, tx pgx.Tx) (model.ID, error) {
		tenant, err := owned(ctx, tx, "categories", id)
		if err != nil {
			return "", err
		}
		if err := hold(ctx, tx, "categories", tenant, id); err != nil {
			return "", err
		}
		_, err = tx.Exec(ctx, `update categories set key = case when $2::text <> name then null else key end,
			name = coalesce($2::text, name), color = coalesce($3::text, color) where id = $1`, id, in.Name, in.Color)
		return id, err
	})
}

func mergeCategories(ctx context.Context, tx pgx.Tx, _, from, into model.ID, _ bool) error {
	for _, sql := range []string{
		`update documents set category_id = $2::uuid where category_id = $1::uuid`,
		`update document_categories set category_id = $2::uuid where category_id = $1::uuid`,
	} {
		if _, err := tx.Exec(ctx, sql, from, into); err != nil {
			return err
		}
	}
	_, err := tx.Exec(ctx, `delete from categories where id = $1`, from)
	return err
}
