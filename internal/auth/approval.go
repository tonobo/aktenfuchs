package auth

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/db"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
)

// Whoever waits has users.disabled_at set too, so db.LoadActor, through which
// every way in goes, keeps them out. Only this file and the login tell waiting
// from blocked.

// What happens to accounts nobody has decided about.
const (
	NewAccountsWait  = "wait"
	NewAccountsStart = "start"
)

// managed is true for users whose approval the approved group decides, if there
// is one. Admins need none, and who was invited by hand has it.
const managed = `(exists (select 1 from user_identities i where i.user_id = u.id) and not u.is_admin and not u.invited)`

// Waiting tells the person of the session whether they still have to wait. It
// is the only thing somebody can ask who has not been let in.
func (a *Auth) Waiting(r *http.Request) (out model.Waiting, err error) {
	c, err := r.Cookie(SessionCookie)
	if err != nil || c.Value == "" {
		return out, httpx.ErrUnauthorized
	}
	err = a.db.System(r.Context(), db.Auth, func(ctx context.Context, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `select u.waiting_since is not null, u.name, u.email, $2::boolean and `+managed+`
			from sessions s join users u on u.id = s.user_id
			where s.token_hash = $1 and s.expires_at > now() and (u.disabled_at is null or u.waiting_since is not null)`,
			HashToken(c.Value), a.cfg.OIDCApprovedGroup != "").Scan(&out.Waiting, &out.Name, &out.Email, &out.ByGroup); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `select name from users where is_admin and disabled_at is null order by created_at, id limit 3`)
		if err != nil {
			return err
		}
		out.Admins, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return out, httpx.ErrUnauthorized
	}
	return out, err
}

// Access returns how new accounts are treated.
func (a *Auth) Access(ctx context.Context) (out model.AccessSettings, err error) {
	out.ApprovedGroup, out.AIGroup = a.cfg.OIDCApprovedGroup, a.cfg.OIDCAIGroup
	err = a.db.System(ctx, db.Auth, func(ctx context.Context, tx pgx.Tx) error {
		out.NewAccounts, err = newAccounts(ctx, tx)
		return err
	})
	return out, err
}

// SetNewAccounts changes what happens to accounts made from now on.
func (a *Auth) SetNewAccounts(ctx context.Context, value string) error {
	if value != NewAccountsWait && value != NewAccountsStart {
		return httpx.Invalid("newAccounts", "invalid")
	}
	if a.cfg.OIDCApprovedGroup != "" {
		return httpx.ErrConflict.With("The sign-on service decides this.")
	}
	return a.db.System(ctx, db.Auth, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update access_settings set new_accounts = $1`, value)
		return err
	})
}

func newAccounts(ctx context.Context, tx pgx.Tx) (value string, err error) {
	err = tx.QueryRow(ctx, `select new_accounts from access_settings`).Scan(&value)
	return value, err
}

// startsAtOnce reports whether somebody new needs no approval.
func (a *Auth) startsAtOnce(ctx context.Context, tx pgx.Tx, groups []string) (bool, error) {
	if g := a.cfg.OIDCApprovedGroup; g != "" {
		return slices.Contains(groups, g), nil
	}
	value, err := newAccounts(ctx, tx)
	return value == NewAccountsStart, err
}

// applyApproval follows the approved group, in both directions. Who was blocked
// by hand does not get here.
func (a *Auth) applyApproval(ctx context.Context, tx pgx.Tx, user model.ID, groups []string) error {
	g := a.cfg.OIDCApprovedGroup
	if g == "" {
		return nil
	}
	if slices.Contains(groups, g) {
		_, err := tx.Exec(ctx, `update users set disabled_at = null, waiting_since = null where id = $1 and waiting_since is not null`, user)
		return err
	}
	tag, err := tx.Exec(ctx, `update users u set disabled_at = now(), waiting_since = now()
		where id = $1 and disabled_at is null and `+managed, user)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	a.log.InfoContext(ctx, "an account has left the approved group and waits", "user", user)
	return endSessions(ctx, tx, user)
}

// applyFirstAdmin makes the configured address an admin if there is none, so
// that an installation without passwords gets one too.
func (a *Auth) applyFirstAdmin(ctx context.Context, tx pgx.Tx, user model.ID, c claims) error {
	if a.cfg.OIDCAdminGroup != "" || a.cfg.AdminEmail == "" || c.Email != a.cfg.AdminEmail || !c.Verified {
		return nil
	}
	if err := lockAdmins(ctx, tx); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `update users set is_admin = true
		where id = $1 and not exists (select 1 from users where is_admin and disabled_at is null)`, user)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	return SetAIAllowed(ctx, tx, user, true)
}

// lockAdmins lets one change of admins happen at a time, or two of them could
// remove each other.
func lockAdmins(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended('aktenfuchs.admins', 0))`)
	return err
}

func endSessions(ctx context.Context, tx pgx.Tx, user model.ID) error {
	_, err := tx.Exec(ctx, `delete from sessions where user_id = $1`, user)
	return err
}

// changeAccess lets somebody in, blocks them, or lets them wait again. Blocking
// works in any case, also against the group.
func (a *Auth) changeAccess(ctx context.Context, tx pgx.Tx, user model.ID, c UserChange) error {
	if c.AIAllowed != nil {
		if a.cfg.OIDCAIGroup != "" { // which knows nothing about people who only have a password
			var known bool
			if err := tx.QueryRow(ctx, `select exists (select 1 from user_identities where user_id = $1)`, user).Scan(&known); err != nil {
				return err
			}
			if known {
				return httpx.ErrConflict.With("The sign-on service decides who may use AI.")
			}
		}
		if err := SetAIAllowed(ctx, tx, user, *c.AIAllowed); err != nil {
			return err
		}
	}
	if c.Disabled != nil && *c.Disabled {
		_, err := tx.Exec(ctx, `update users set disabled_at = coalesce(disabled_at, now()), waiting_since = null where id = $1`, user)
		return err
	}
	wait := c.Waiting != nil && *c.Waiting
	if c.Disabled == nil && !wait {
		return nil
	}
	var waits, byGroup bool
	if err := tx.QueryRow(ctx, `select waiting_since is not null, $2::boolean and `+managed+` from users u where id = $1 for update`,
		user, a.cfg.OIDCApprovedGroup != "").Scan(&waits, &byGroup); err != nil {
		return err
	}
	if byGroup && waits && !wait {
		return httpx.ErrConflict.With("The sign-on service decides who is approved.")
	}
	// Who is no longer blocked but belongs to the group waits for the next login.
	_, err := tx.Exec(ctx, `update users set disabled_at = case when $2::boolean then now() end, waiting_since = case when $2::boolean then now() end
		where id = $1 and disabled_at is not null`, user, wait || byGroup)
	return err
}
