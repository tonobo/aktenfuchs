package auth

import (
	"context"
	"errors"
	"net/mail"
	"strings"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/db"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
)

// NewUser describes a user to create.
type NewUser struct {
	Name     string
	Email    string
	Password string // empty: login only through OIDC
	Locale   string // de or en, default de
	IsAdmin  bool
	// Tenant gives a login to a person tenant that had none, for example a
	// child's. Its managers stay until they or the person end it, invitations
	// that nobody has accepted end now. Empty: a new tenant is made.
	Tenant model.ID

	waits   bool // until an admin lets them in
	invited bool // by an admin, who thereby has let them in
}

// UserChange changes a user; nil fields stay. Disabled false lets somebody in
// who waits, true refuses or blocks them.
type UserChange struct {
	Name     *string
	IsAdmin  *bool
	Disabled *bool
	Waiting  *bool // only true: back to those who wait, to undo a refusal
	Password *string
	// AIAllowed is the use of AI at the cost of the installation.
	AIAllowed *bool
}

// CreateUser creates a user together with the person tenant. An admin does this,
// so nobody has to approve them.
func (a *Auth) CreateUser(ctx context.Context, n NewUser) (user, tenant model.ID, err error) {
	n.invited = true
	n.Name, n.Email = strings.TrimSpace(n.Name), strings.ToLower(strings.TrimSpace(n.Email))
	var bad []string
	if n.Name == "" {
		bad = append(bad, "name", "required")
	}
	if addr, err := mail.ParseAddress(n.Email); err != nil || addr.Address != n.Email {
		bad = append(bad, "email", "invalid")
	}
	var hash string
	if n.Password != "" {
		if hash, err = a.newPassword(n.Password); err != nil {
			bad = append(bad, "password", "invalid")
		}
	}
	if len(bad) > 0 {
		return "", "", httpx.Invalid(bad...)
	}
	err = a.db.System(ctx, db.Auth, func(ctx context.Context, tx pgx.Tx) error {
		user, tenant, err = createUser(ctx, tx, n)
		if err != nil || hash == "" {
			return err
		}
		return setPassword(ctx, tx, user, hash)
	})
	if db.IsCode(err, "23505") {
		return "", "", httpx.ErrConflict.With("There is already a user with this email.")
	}
	return user, tenant, err
}

func createUser(ctx context.Context, tx pgx.Tx, n NewUser) (user, tenant model.ID, err error) {
	if n.Locale == "" {
		n.Locale = "de"
	}
	user, tenant = model.NewID(), n.Tenant
	if _, err = tx.Exec(ctx, `insert into users (id, name, email, locale, is_admin, invited, disabled_at, waiting_since)
		values ($1, $2, $3, $4, $5, $6, case when $7::boolean then now() end, case when $7::boolean then now() end)`,
		user, n.Name, n.Email, n.Locale, n.IsAdmin, n.invited, n.waits); err != nil {
		return
	}
	if tenant == "" {
		tenant = model.NewID()
		_, err = tx.Exec(ctx, `insert into tenants (id, kind, name, user_id) values ($1, 'person', $2, $3)`, tenant, n.Name, user)
	} else {
		var tag interface{ RowsAffected() int64 }
		tag, err = tx.Exec(ctx, `update tenants set user_id = $2 where id = $1 and kind = 'person' and user_id is null`, tenant, user)
		if err == nil && tag.RowsAffected() == 0 {
			err = httpx.Invalid("tenantId", "invalid")
		}
	}
	if err != nil {
		return
	}
	_, err = tx.Exec(ctx, `insert into memberships (tenant_id, user_id, role, state) values ($1, $2, 'admin', 'active')`, tenant, user)
	return
}

// NewTenant describes a tenant to create without a logged-in user.
type NewTenant struct {
	Kind   string // person (without login), business or virtual
	Name   string
	Color  string     // default: the usual one
	Invite []model.ID // users who may become admins; they have to accept
}

// CreateTenant creates a tenant for the import and the demo, where nobody is
// logged in. Requests use app_create_tenant.
func (a *Auth) CreateTenant(ctx context.Context, n NewTenant) (tenant model.ID, err error) {
	tenant = model.NewID()
	err = a.db.System(ctx, db.Auth, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into tenants (id, kind, name, color) values ($1, $2, $3, coalesce(nullif($4, ''), '#d97706'))`,
			tenant, n.Kind, strings.TrimSpace(n.Name), n.Color); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into memberships (tenant_id, user_id, role, state, source)
			select distinct $1::uuid, u, 'admin', 'pending', 'import' from unnest($2::uuid[]) u`, tenant, n.Invite)
		return err
	})
	if db.IsCode(err, "23514") {
		return "", httpx.Invalid("name", "invalid")
	}
	return tenant, err
}

// ChangeUser changes a user. Disabling and a new password end all sessions.
// The last instance admin stays.
func (a *Auth) ChangeUser(ctx context.Context, user model.ID, c UserChange) error {
	var hash string
	if c.Password != nil {
		var err error
		if hash, err = a.newPassword(*c.Password); err != nil {
			return err
		}
	}
	if c.Name != nil && strings.TrimSpace(*c.Name) == "" {
		return httpx.Invalid("name", "required")
	}
	return a.db.System(ctx, db.Auth, func(ctx context.Context, tx pgx.Tx) error {
		if err := lockAdmins(ctx, tx); err != nil {
			return err
		}
		if err := a.changeAccess(ctx, tx, user, c); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `update users set name = coalesce($2::text, name), is_admin = coalesce($3::boolean, is_admin)
			where id = $1`, user, c.Name, c.IsAdmin)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return httpx.ErrNotFound
		}
		if c.IsAdmin != nil || c.Disabled != nil {
			var admins int
			if err := tx.QueryRow(ctx, `select count(*) from users where is_admin and disabled_at is null`).Scan(&admins); err != nil {
				return err
			}
			if admins == 0 {
				return httpx.ErrConflict.With("At least one administrator must stay.")
			}
		}
		if hash != "" {
			if err := setPassword(ctx, tx, user, hash); err != nil {
				return err
			}
		}
		if hash != "" || (c.Disabled != nil && *c.Disabled) {
			return endSessions(ctx, tx, user)
		}
		return nil
	})
}

// Users lists all users for the instance admin.
func (a *Auth) Users(ctx context.Context) (users []model.AdminUser, err error) {
	err = a.db.System(ctx, db.Auth, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select u.id, u.name, u.email, u.is_admin, u.disabled_at is not null,
				exists (select 1 from user_identities i where i.user_id = u.id),
				exists (select 1 from user_passwords p where p.user_id = u.id),
				(select t.id from tenants t where t.user_id = u.id), u.created_at,
				u.waiting_since, $1::boolean and `+managed+`, u.ai_allowed, case when not u.is_admin then u.access_until end
			from users u order by lower(u.name), u.id`, a.cfg.OIDCApprovedGroup != "")
		if err != nil {
			return err
		}
		users, err = pgx.CollectRows(rows, pgx.RowToStructByPos[model.AdminUser])
		return err
	})
	return users, err
}

// EnsureAdmin creates the configured first admin if no user has that email.
func (a *Auth) EnsureAdmin(ctx context.Context) error {
	if a.cfg.AdminEmail == "" || a.cfg.AdminPassword == "" {
		return nil
	}
	name, _, _ := strings.Cut(a.cfg.AdminEmail, "@")
	_, _, err := a.CreateUser(ctx, NewUser{Name: name, Email: a.cfg.AdminEmail, Password: a.cfg.AdminPassword, IsAdmin: true})
	if errors.Is(err, httpx.ErrConflict) {
		return nil
	}
	if err == nil {
		a.log.InfoContext(ctx, "created the first admin")
	}
	return err
}

func (a *Auth) newPassword(p string) (string, error) {
	if len(p) < MinPassword || len(p) > maxPassword {
		return "", httpx.Invalid("password", "invalid")
	}
	return a.hashPassword(p)
}

func setPassword(ctx context.Context, tx pgx.Tx, user model.ID, hash string) error {
	_, err := tx.Exec(ctx, `insert into user_passwords (user_id, hash) values ($1, $2)
		on conflict (user_id) do update set hash = excluded.hash, updated_at = now()`, user, hash)
	return err
}
