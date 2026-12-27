package tenants

import (
	"context"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/documents/text"
	"aktenfuchs/internal/events"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/shares/sharing"
)

// Entries of the audit log that belong to a tenant and not to a document. The
// app does not show them.
const (
	auditCreated       = "tenant_created"
	auditChanged       = "tenant_changed"
	auditInvited       = "member_invited"
	auditMemberChanged = "member_changed"
	auditMemberRemoved = "member_removed"
)

func (m *module) list(w http.ResponseWriter, r *http.Request) error {
	var page model.Page[model.Tenant]
	if err := m.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) (err error) {
		page.Items, err = load(ctx, tx, "")
		return err
	}); err != nil {
		return err
	}
	page.Total = len(page.Items)
	return httpx.JSON(w, http.StatusOK, page)
}

func (m *module) get(w http.ResponseWriter, r *http.Request) error {
	var t model.Tenant
	if err := m.tx(r, func(ctx context.Context, tx pgx.Tx, id model.ID) (err error) {
		t, err = loadOne(ctx, tx, id)
		return err
	}); err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, t)
}

// checkLook checks what people can choose about a tenant; nil fields are absent.
func checkLook(name, color *string, policy *model.AIPolicy) (bad []string) {
	if name != nil {
		if *name = text.Line(*name); *name == "" {
			bad = append(bad, "name", "required")
		} else if len(*name) > text.MaxName {
			bad = append(bad, "name", "too_long")
		}
	}
	if color != nil && !text.Color(*color) {
		bad = append(bad, "color", "invalid")
	}
	if policy != nil && *policy != model.AIStandard && *policy != model.AINone {
		bad = append(bad, "aiPolicyDefault", "invalid")
	}
	return bad
}

// create makes a person without login, a business or a group. The creator
// manages it and the others are invited; only an instance admin who sets up a
// person for others stays outside.
func (m *module) create(w http.ResponseWriter, r *http.Request) error {
	in, err := httpx.Decode[struct {
		Kind   model.TenantKind `json:"kind"`
		Name   string           `json:"name"`
		Color  *string          `json:"color"`
		Admins []model.ID       `json:"adminUserIds"`
	}](r)
	if err != nil {
		return err
	}
	if in.Color != nil && *in.Color == "" {
		in.Color = nil
	}
	if in.Admins == nil {
		in.Admins = []model.ID{} // null is not an empty list to the database
	}
	bad := checkLook(&in.Name, in.Color, nil)
	if !slices.Contains([]model.TenantKind{model.TenantPerson, model.TenantBusiness, model.TenantVirtual}, in.Kind) {
		bad = append(bad, "kind", "invalid")
	}
	if len(bad) > 0 {
		return httpx.Invalid(bad...)
	}
	var t model.Tenant
	if err := m.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var unknown bool
		if err := tx.QueryRow(ctx, `select exists (select x from unnest($1::uuid[]) x where x is null or x not in (select id from app_directory_users()))`, in.Admins).Scan(&unknown); err != nil {
			return err
		}
		if unknown {
			return httpx.Invalid("adminUserIds", "invalid")
		}
		var id model.ID
		if err := tx.QueryRow(ctx, `select app_create_tenant($1, $2, $3::text, $4::uuid[])`, string(in.Kind), in.Name, in.Color, in.Admins).Scan(&id); err != nil {
			return err
		}
		var inside bool
		if err := tx.QueryRow(ctx, `select $1::uuid = any (app_admin_tenants())`, id).Scan(&inside); err != nil {
			return err
		}
		if !inside { // the managers get to know it from the database
			t = model.Tenant{ID: id, Kind: in.Kind, Name: in.Name, AIPolicyDefault: model.AIStandard}
			if err := tx.QueryRow(ctx, `select color from app_directory() where id = $1`, id).Scan(&t.Color); err != nil {
				return err
			}
			return sharing.CountSent(ctx, tx, len(in.Admins))
		}
		if t, err = loadOne(ctx, tx, id); err != nil {
			return err
		}
		if err := events.Audit(ctx, tx, id, "", auditCreated, map[string]any{"name": t.Name}); err != nil {
			return err
		}
		invited := 0
		for _, x := range t.Members {
			if x.Pending {
				invited++
				if err := m.notifyInvited(ctx, tx, t, x.UserID); err != nil {
					return err
				}
			}
		}
		if err := tell(ctx, tx, id); err != nil {
			return err
		}
		return sharing.CountSent(ctx, tx, invited)
	}); err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusCreated, t)
}

func (m *module) change(w http.ResponseWriter, r *http.Request) error {
	in, err := httpx.Decode[struct {
		Name            *string         `json:"name"`
		Color           *string         `json:"color"`
		AIPolicyDefault *model.AIPolicy `json:"aiPolicyDefault"`
		AIExisting      bool            `json:"aiExisting"` // with "none": also what is there already
	}](r)
	if err != nil {
		return err
	}
	if bad := checkLook(in.Name, in.Color, in.AIPolicyDefault); len(bad) > 0 {
		return httpx.Invalid(bad...)
	}
	var t model.Tenant
	if err := m.tx(r, func(ctx context.Context, tx pgx.Tx, id model.ID) (err error) {
		if _, err = needAdmin(ctx, tx, id); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `update tenants set name = coalesce($2::text, name), color = coalesce($3::text, color),
			ai_policy_default = coalesce($4::text, ai_policy_default) where id = $1`, id, in.Name, in.Color, (*string)(in.AIPolicyDefault)); err != nil {
			return err
		}
		if t, err = loadOne(ctx, tx, id); err != nil {
			return err
		}
		if err = events.Audit(ctx, tx, id, "", auditChanged, map[string]any{"name": t.Name, "aiPolicyDefault": string(t.AIPolicyDefault)}); err != nil {
			return err
		}
		if in.AIPolicyDefault != nil && *in.AIPolicyDefault == model.AINone {
			if err = sharing.Optional(m.app.Services.Documents().WithoutAI(ctx, tx, id, "", in.AIExisting)); err != nil {
				return err
			}
		}
		return tell(ctx, tx, id)
	}); err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, t)
}

// remove deletes a tenant that owns nothing any more.
func (m *module) remove(w http.ResponseWriter, r *http.Request) error {
	if err := m.tx(r, func(ctx context.Context, tx pgx.Tx, id model.ID) error {
		t, err := needAdmin(ctx, tx, id)
		if err != nil {
			return err
		}
		if t.HasLogin {
			return httpx.ErrForbidden.With("The archive of a person with a login cannot be deleted.")
		}
		var documents bool // the ones in the trash count too
		if err := tx.QueryRow(ctx, `select exists (select 1 from documents where tenant_id = $1)`, id).Scan(&documents); err != nil {
			return err
		}
		if documents {
			return httpx.ErrConflict.With("There are still documents, maybe in the trash. Move or delete them first.")
		}
		if err := tell(ctx, tx, id); err != nil { // as long as there are members
			return err
		}
		tag, err := tx.Exec(ctx, `delete from tenants where id = $1`, id)
		if err == nil && tag.RowsAffected() == 0 {
			err = httpx.ErrForbidden
		}
		return err
	}); err != nil {
		return err
	}
	return httpx.NoContent(w)
}

// directory lists whom one can share with or invite. Of groups it has only the
// own ones: who belongs to others is nobody's business.
func (m *module) directory(w http.ResponseWriter, r *http.Request) error {
	var d model.Directory
	if err := m.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select id, name from app_directory_users() order by lower(name), id`)
		if err != nil {
			return err
		}
		if d.Users, err = pgx.CollectRows(rows, pgx.RowToStructByPos[model.DirectoryUser]); err != nil {
			return err
		}
		rows, err = tx.Query(ctx, `select t.id, t.name, t.kind, t.id in (select app_managed_people()) from app_directory() t
			where (t.kind <> 'virtual' or t.id = any (app_read_tenants()))
				and (t.user_id is null or t.user_id in (select id from app_directory_users()))
			order by lower(t.name), t.id`)
		if err != nil {
			return err
		}
		d.Tenants, err = pgx.CollectRows(rows, pgx.RowToStructByPos[model.DirectoryTenant])
		return err
	}); err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, d)
}
