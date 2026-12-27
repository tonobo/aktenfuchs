package tenants

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"aktenfuchs/internal/events"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/shares/sharing"
	"aktenfuchs/internal/tenancy"
)

func validRole(r model.Role) bool {
	return slices.Contains([]model.Role{model.RoleViewer, model.RoleEditor, model.RoleAdmin}, r)
}

// notifyInvited tells somebody that they are invited.
func (m *module) notifyInvited(ctx context.Context, tx pgx.Tx, t model.Tenant, user model.ID) error {
	var from string
	if err := tx.QueryRow(ctx, `select coalesce((select name from users where id = app_user()), '')`).Scan(&from); err != nil {
		return err
	}
	return sharing.Optional(m.app.Services.Notifier().Notify(ctx, tx, model.Notification{
		Kind: model.NotifyInvitation, User: user, Params: map[string]any{"tenant": t.Name, "from": from, "tenantId": t.ID},
		Href: "/settings/people", DedupeKey: "invitation:" + string(t.ID) + ":" + string(user),
	}))
}

// notifyRemoved tells a member that somebody else has removed them.
func (m *module) notifyRemoved(ctx context.Context, tx pgx.Tx, t model.Tenant, x model.Member) error {
	if actor, _ := tenancy.For(ctx); x.Pending || x.UserID == actor.UserID {
		return nil
	}
	return sharing.Optional(m.app.Services.Notifier().Notify(ctx, tx, model.Notification{
		Kind: model.NotifyRemoved, User: x.UserID, Params: map[string]any{"tenant": t.Name, "tenantId": t.ID},
		Href: "/settings/people", DedupeKey: "removed:" + string(t.ID) + ":" + string(x.UserID),
	}))
}

// addMember invites somebody. Nobody is in before they have agreed.
func (m *module) addMember(w http.ResponseWriter, r *http.Request) error {
	in, err := httpx.Decode[struct {
		UserID model.ID   `json:"userId"`
		Role   model.Role `json:"role"`
	}](r)
	if err != nil {
		return err
	}
	if !validRole(in.Role) {
		return httpx.Invalid("role", "invalid")
	}
	var member model.Member
	if err := m.tx(r, func(ctx context.Context, tx pgx.Tx, id model.ID) error {
		t, err := needAdmin(ctx, tx, id)
		if err != nil {
			return err
		}
		if t.HasLogin {
			return httpx.ErrForbidden.With("Nobody else gets into the archive of a person with a login. Share documents instead.")
		}
		var known bool
		if err := tx.QueryRow(ctx, `select exists (select 1 from app_directory_users() where id = $1::uuid)`, in.UserID).Scan(&known); err != nil {
			return err
		}
		if !known {
			return httpx.Invalid("userId", "invalid")
		}
		if slices.ContainsFunc(t.Members, func(x model.Member) bool { return x.UserID == in.UserID }) {
			return httpx.ErrConflict.With("This person is already a member or invited.")
		}
		// Who has declined can be asked again.
		if _, err := tx.Exec(ctx, `delete from memberships where tenant_id = $1 and user_id = $2 and state = 'declined'`, id, in.UserID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into memberships (tenant_id, user_id, role, state) values ($1, $2, $3, 'pending')`, id, in.UserID, string(in.Role)); err != nil {
			return err
		}
		if t, err = loadOne(ctx, tx, id); err != nil {
			return err
		}
		member = t.Members[slices.IndexFunc(t.Members, func(x model.Member) bool { return x.UserID == in.UserID })]
		if err := events.Audit(ctx, tx, id, "", auditInvited, map[string]any{"userId": in.UserID, "name": member.Name, "role": string(in.Role)}); err != nil {
			return err
		}
		if err := m.notifyInvited(ctx, tx, t, in.UserID); err != nil {
			return err
		}
		if err := tell(ctx, tx, id); err != nil {
			return err
		}
		return sharing.CountSent(ctx, tx, 1)
	}); err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusCreated, member)
}

// findMember returns the tenant and the member or invited person of the path.
func findMember(ctx context.Context, tx pgx.Tx, r *http.Request, id model.ID) (t model.Tenant, x model.Member, err error) {
	user, err := httpx.PathID(r, "user")
	if err != nil {
		return t, x, err
	}
	if t, err = loadOne(ctx, tx, id); err != nil {
		return t, x, err
	}
	for _, x := range t.Members { // empty for people who are not in
		if x.UserID == user {
			return t, x, nil
		}
	}
	return t, x, httpx.ErrNotFound
}

func (m *module) changeMember(w http.ResponseWriter, r *http.Request) error {
	in, err := httpx.Decode[struct {
		Role model.Role `json:"role"`
	}](r)
	if err != nil {
		return err
	}
	if !validRole(in.Role) {
		return httpx.Invalid("role", "invalid")
	}
	var member model.Member
	if err := m.tx(r, func(ctx context.Context, tx pgx.Tx, id model.ID) error {
		if _, err := needAdmin(ctx, tx, id); err != nil {
			return err
		}
		_, x, err := findMember(ctx, tx, r, id)
		if err != nil || x.Role == in.Role {
			member = x
			return err
		}
		member = x
		member.Role = in.Role
		// First, because admins can lower themselves.
		if err := events.Audit(ctx, tx, id, "", auditMemberChanged, map[string]any{"userId": x.UserID, "name": x.Name, "role": string(in.Role)}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update memberships set role = $3 where tenant_id = $1 and user_id = $2`, id, x.UserID, string(in.Role)); err != nil {
			return lastAdmin(err)
		}
		return tell(ctx, tx, id)
	}); err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, member)
}

// removeMember removes a member, takes an invitation back, or lets the caller
// leave.
func (m *module) removeMember(w http.ResponseWriter, r *http.Request) error {
	if err := m.tx(r, func(ctx context.Context, tx pgx.Tx, id model.ID) error {
		t, x, err := findMember(ctx, tx, r, id)
		if err != nil {
			return err
		}
		admin := *t.Role == model.RoleAdmin
		if actor, _ := tenancy.For(ctx); !admin && x.UserID != actor.UserID {
			return httpx.ErrForbidden
		}
		if admin {
			if err := events.Audit(ctx, tx, id, "", auditMemberRemoved, map[string]any{"userId": x.UserID, "name": x.Name}); err != nil {
				return err
			}
			if err := m.notifyRemoved(ctx, tx, t, x); err != nil {
				return err
			}
		}
		if err := tell(ctx, tx, id); err != nil { // as long as they are members
			return err
		}
		_, err = tx.Exec(ctx, `delete from memberships where tenant_id = $1 and user_id = $2`, id, x.UserID)
		return lastAdmin(err)
	}); err != nil {
		return err
	}
	return httpx.NoContent(w)
}

// lastAdmin explains the refusal of the database to leave a tenant without an
// admin.
func lastAdmin(err error) error {
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.ConstraintName == "memberships_last_admin" {
		return httpx.ErrConflict.With("Somebody has to manage this. Name another admin first.")
	}
	return err
}

func (m *module) accept(w http.ResponseWriter, r *http.Request) error {
	if err := m.tx(r, func(ctx context.Context, tx pgx.Tx, id model.ID) error {
		if err := answerInvitation(ctx, tx, id, "active"); err != nil {
			return err
		}
		return tell(ctx, tx, id)
	}); err != nil {
		return err
	}
	return httpx.NoContent(w)
}

func (m *module) decline(w http.ResponseWriter, r *http.Request) error {
	if err := m.tx(r, func(ctx context.Context, tx pgx.Tx, id model.ID) error {
		// The database tells the members, whose events are not the caller's.
		if err := answerInvitation(ctx, tx, id, "declined"); err != nil {
			return err
		}
		actor, _ := tenancy.For(ctx)
		return events.Publish(ctx, tx, events.Event{Type: events.TypeMembership, User: actor.UserID})
	}); err != nil {
		return err
	}
	return httpx.NoContent(w)
}

func answerInvitation(ctx context.Context, tx pgx.Tx, id model.ID, state string) error {
	tag, err := tx.Exec(ctx, `update memberships set state = $2 where tenant_id = $1 and user_id = app_user() and state = 'pending'`, id, state)
	if err == nil && tag.RowsAffected() == 0 {
		err = httpx.ErrNotFound
	}
	return err
}
