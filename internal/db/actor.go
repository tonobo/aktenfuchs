package db

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/model"
	"aktenfuchs/internal/tenancy"
)

// ErrSignInAgain is for somebody who is let in by a group of the sign-on
// service, but whose last login is too long ago. Everything else about them
// stays, see migration 0025. It is also a pgx.ErrNoRows: who does not ask for
// the difference keeps them out like an unknown user.
var ErrSignInAgain = fmt.Errorf("the last login is too long ago: %w", pgx.ErrNoRows)

// Actor loads what a user may do right now. Memberships change, so long-lived
// work (chat turns, event streams) calls it again instead of keeping the actor.
// Unknown and disabled users give pgx.ErrNoRows.
func (d *DB) Actor(ctx context.Context, userID model.ID) (tenancy.Actor, error) {
	a := tenancy.Actor{UserID: userID}
	err := d.System(ctx, Auth, func(ctx context.Context, tx pgx.Tx) error {
		return LoadActor(ctx, tx, &a)
	})
	return a, err
}

// LoadActor fills a for a.UserID inside a transaction of role Auth.
func LoadActor(ctx context.Context, tx pgx.Tx, a *tenancy.Actor) error {
	var rests bool
	err := tx.QueryRow(ctx, `select is_admin, not is_admin and coalesce(access_until <= now(), false) from users where id = $1 and disabled_at is null`, a.UserID).
		Scan(&a.InstanceAdmin, &rests)
	if err != nil {
		return err
	}
	if rests {
		return ErrSignInAgain
	}
	rows, err := tx.Query(ctx, `select tenant_id, role from memberships where user_id = $1 and state = 'active' order by tenant_id`, a.UserID)
	if err != nil {
		return err
	}
	var id model.ID
	var role string
	_, err = pgx.ForEachRow(rows, []any{&id, &role}, func() error {
		switch role {
		case "admin":
			a.Admin = append(a.Admin, id)
		case "editor":
			a.Edit = append(a.Edit, id)
		default:
			a.Read = append(a.Read, id)
		}
		return nil
	})
	return err
}
