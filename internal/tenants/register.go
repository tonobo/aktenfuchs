// Package tenants manages tenants, members, invitations and the directory.
package tenants

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/events"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
)

type module struct {
	app *app.App
}

// Register adds the module to the application.
func Register(a *app.App) error {
	m := &module{app: a}
	a.Handle("GET /tenants", m.list)
	a.Handle("POST /tenants", m.create)
	a.Handle("GET /tenants/{id}", m.get)
	a.Handle("PATCH /tenants/{id}", m.change)
	a.Handle("DELETE /tenants/{id}", m.remove)
	a.Handle("POST /tenants/{id}/members", m.addMember)
	a.Handle("PATCH /tenants/{id}/members/{user}", m.changeMember)
	a.Handle("DELETE /tenants/{id}/members/{user}", m.removeMember)
	a.Handle("POST /invitations/{id}/accept", m.accept)
	a.Handle("POST /invitations/{id}/decline", m.decline)
	a.Handle("GET /directory", m.directory)
	return nil
}

// tx runs fn with the id of the path.
func (m *module) tx(r *http.Request, fn func(ctx context.Context, tx pgx.Tx, id model.ID) error) error {
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return err
	}
	return m.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error { return fn(ctx, tx, id) })
}

// load returns the tenants the caller belongs to with their members, or only
// one, which may also be one the caller is invited to.
func load(ctx context.Context, tx pgx.Tx, only model.ID) ([]model.Tenant, error) {
	rows, err := tx.Query(ctx, `select t.id, t.kind, t.name, t.color, case when t.id = any (app_admin_tenants()) then 'admin'
			when t.id = any (app_edit_tenants()) then 'editor' when t.id = any (app_read_tenants()) then 'viewer' end,
			t.user_id is not null, t.ai_policy_default
		from tenants t where case when $1::uuid is null then t.id = any (app_read_tenants()) else t.id = $1::uuid end
		order by t.user_id is distinct from app_user(), t.kind, lower(t.name), t.id`, only)
	if err != nil {
		return nil, err
	}
	var tenants []model.Tenant
	at := map[model.ID]int{}
	var t model.Tenant
	if _, err := pgx.ForEachRow(rows, []any{&t.ID, &t.Kind, &t.Name, &t.Color, &t.Role, &t.HasLogin, &t.AIPolicyDefault}, func() error {
		at[t.ID] = len(tenants)
		tenants = append(tenants, t)
		return nil
	}); err != nil {
		return nil, err
	}
	// Who is only invited, or invites, sees names but no addresses.
	rows, err = tx.Query(ctx, `select m.tenant_id, m.user_id, coalesce(u.name, n.name, ''), coalesce(u.email, ''), m.role, m.state = 'pending'
		from memberships m left join users u on u.id = m.user_id left join app_directory_users() n on n.id = m.user_id
		where m.state <> 'declined' and m.tenant_id = any (app_read_tenants()) and ($1::uuid is null or m.tenant_id = $1::uuid)
		order by m.state = 'pending', lower(coalesce(u.name, n.name, '')), m.user_id`, only)
	if err != nil {
		return nil, err
	}
	var in model.ID
	var member model.Member
	_, err = pgx.ForEachRow(rows, []any{&in, &member.UserID, &member.Name, &member.Email, &member.Role, &member.Pending}, func() error {
		if i, ok := at[in]; ok {
			tenants[i].Members = append(tenants[i].Members, member)
		}
		return nil
	})
	return tenants, err
}

func loadOne(ctx context.Context, tx pgx.Tx, id model.ID) (t model.Tenant, err error) {
	list, err := load(ctx, tx, id)
	if err == nil && len(list) == 0 {
		err = pgx.ErrNoRows
	}
	if err != nil {
		return t, err
	}
	return list[0], nil
}

// needAdmin returns ErrForbidden for other members and not found for everybody
// else.
func needAdmin(ctx context.Context, tx pgx.Tx, id model.ID) (t model.Tenant, err error) {
	if t, err = loadOne(ctx, tx, id); err != nil {
		return t, err
	}
	if t.Role == nil { // only invited
		return t, httpx.ErrNotFound
	}
	if *t.Role != model.RoleAdmin {
		return t, httpx.ErrForbidden
	}
	return t, nil
}

// tell sends an event to every member and invited person, one by one: who is
// about to leave gets it too, and who has just joined gets it although their
// event stream does not know the tenant yet.
func tell(ctx context.Context, tx pgx.Tx, tenant model.ID) error {
	rows, err := tx.Query(ctx, `select user_id from memberships where tenant_id = $1 and state <> 'declined'`, tenant)
	if err != nil {
		return err
	}
	users, err := pgx.CollectRows(rows, pgx.RowTo[model.ID])
	if err != nil {
		return err
	}
	for _, u := range users {
		if err := events.Publish(ctx, tx, events.Event{Type: events.TypeMembership, Tenant: tenant, User: u}); err != nil {
			return err
		}
	}
	return nil
}
