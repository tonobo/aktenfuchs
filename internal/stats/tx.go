package stats

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// tx is db.Tx for sums over an archive. Postgres would compile the row-level
// security of these queries to machine code each time, which takes far longer
// than it saves.
func (s *Service) tx(ctx context.Context, fn func(ctx context.Context, tx pgx.Tx) error) error {
	return s.db.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select set_config('jit', 'off', true)`); err != nil {
			return err
		}
		return fn(ctx, tx)
	})
}
