package auth

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/db"
	"aktenfuchs/internal/model"
)

// maxWarning is how long before the end people are told to sign in again.
const maxWarning = 7 * 24 * time.Hour

// What the groups give counts for OIDCGroupsTTL after a login, see migration
// 0025. db.LoadActor and the gate for AI compare the times themselves, so
// nothing has to run for the end to come.

// limitAccess sets until when. After a login the time begins anew. Without a
// user it follows the settings for everybody: the time of who has none yet
// begins, a shorter limit counts, and a group that is no longer set ends it.
// The allowed group decides about everybody who signs in, invited or not.
func (a *Auth) limitAccess(ctx context.Context, tx pgx.Tx, user model.ID) error {
	_, err := tx.Exec(ctx, `with new as (
			select u.id,
				case when $2::boolean and `+managed+` or $5::boolean and not u.is_admin and exists (select 1 from user_identities i where i.user_id = u.id) then least(case when $1 = '' then u.access_until end, now() + make_interval(secs => $4)) end as access,
				case when $3::boolean and u.ai_allowed and not u.is_admin and exists (select 1 from user_identities i where i.user_id = u.id)
					then least(case when $1 = '' then u.ai_until end, now() + make_interval(secs => $4)) end as ai
			from users u where $1 = '' or u.id::text = $1 for update of u) -- else it would undo what is written just now
		update users u set access_until = new.access, ai_until = new.ai, sign_in_warned = case when $1 = '' then u.sign_in_warned end
		from new where new.id = u.id and (u.access_until, u.ai_until) is distinct from (new.access, new.ai)`,
		string(user), a.cfg.OIDCApprovedGroup != "", a.cfg.OIDCAIGroup != "", a.cfg.OIDCGroupsTTL.Seconds(), a.cfg.OIDCAllowedGroup != "")
	return err
}

// warnFrom is how long before the end people see that they have to sign in.
func (a *Auth) warnFrom() time.Duration { return min(maxWarning, a.cfg.OIDCGroupsTTL/4) }

// SignIn says until when somebody has to sign in again, or nil if they need not.
// tx may be one of the person.
func (a *Auth) SignIn(ctx context.Context, tx pgx.Tx, user model.ID) (*model.SignIn, error) {
	var access, ai *time.Time
	if err := tx.QueryRow(ctx, `select access_until, ai_until from users where id = $1 and not is_admin`, user).Scan(&access, &ai); errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	out := &model.SignIn{Access: access != nil}
	switch {
	case access != nil && (ai == nil || access.Before(*ai)):
		out.By = *access
	case ai != nil:
		out.By = *ai
	default:
		return nil, nil
	}
	out.Soon = time.Until(out.By) < a.warnFrom()
	return out, nil
}

// SignInSoon returns who has to sign in again soon and has not been told.
func (a *Auth) SignInSoon(ctx context.Context) (users []model.ID, err error) {
	err = a.db.System(ctx, db.Auth, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select id from users where disabled_at is null and not is_admin and sign_in_warned is null
			and least(access_until, ai_until) between now() and now() + make_interval(secs => $1) order by id`, a.warnFrom().Seconds())
		if err != nil {
			return err
		}
		users, err = pgx.CollectRows(rows, pgx.RowTo[model.ID])
		return err
	})
	return users, err
}

// SignInWarned notes that somebody has been told.
func (a *Auth) SignInWarned(ctx context.Context, user model.ID) error {
	return a.db.System(ctx, db.Auth, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update users set sign_in_warned = now() where id = $1`, user)
		return err
	})
}
