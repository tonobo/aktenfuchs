package auth

import (
	"context"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
)

// SetAIAllowed says whether a person may use AI at the cost of the
// installation. tx is one of role db.Auth. What waited for the permission goes
// on by itself.
func SetAIAllowed(ctx context.Context, tx pgx.Tx, user model.ID, allowed bool) error {
	tag, err := tx.Exec(ctx, `update users set ai_allowed = $2 where id = $1`, user, allowed)
	if err == nil && tag.RowsAffected() == 0 {
		return httpx.ErrNotFound
	}
	return err
}
