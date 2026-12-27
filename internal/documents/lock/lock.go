// Package lock takes locks in the order that every change keeps, so that no two
// changes wait for each other: documents by id, then tags, correspondents and
// categories, then the lock on a tenant's shares, then shares, offers and
// suggestions. The lock on what an owner allows the AI comes before all others.
package lock

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
)

const attempts = 5

// Documents locks the ones that the caller sees.
func Documents(ctx context.Context, tx pgx.Tx, ids ...model.ID) error {
	_, err := tx.Exec(ctx, `select app_lock_documents($1::uuid[])`, ids)
	return err
}

// Stacks locks documents together with the stacks they belong to and all parts
// of these. leave is for a move or a deletion: it also waits for what refers to them.
func Stacks(ctx context.Context, tx pgx.Tx, leave bool, ids ...model.ID) error {
	_, err := tx.Exec(ctx, `select app_lock_documents(app_stacks($1::uuid[]), $2)`, ids, leave)
	return err
}

// Intake makes a switch to "without AI" in this archive wait until what is being
// stored is there. What the archive and its channels allow is read after it.
func Intake(ctx context.Context, tx pgx.Tx, tenant model.ID) error {
	_, err := tx.Exec(ctx, `select pg_advisory_xact_lock_shared(hashtextextended('aktenfuchs.policy.' || $1::text, 0))`, string(tenant))
	return err
}

// NoIntake waits for all that hold Intake, and holds up new ones.
func NoIntake(ctx context.Context, tx pgx.Tx, tenant model.ID) error {
	_, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended('aktenfuchs.policy.' || $1::text, 0))`, string(tenant))
	return err
}

// Shares locks the shares that a tenant gives.
func Shares(ctx context.Context, tx pgx.Tx, tenant model.ID) error {
	_, err := tx.Exec(ctx, `select pg_advisory_xact_lock(app_share_lock_key($1::uuid))`, tenant)
	return err
}

// With locks the documents that find selects by $1 and then calls next to lock
// what comes after them. If a document has joined meanwhile, it lets go of the
// later locks and starts again, now with that document.
func With(ctx context.Context, tx pgx.Tx, find string, id model.ID, next func(ctx context.Context, tx pgx.Tx) error) error {
	var held []model.ID
	missing := func(tx pgx.Tx) ([]model.ID, error) {
		rows, err := tx.Query(ctx, find, id)
		if err != nil {
			return nil, err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[model.ID])
		return slices.DeleteFunc(ids, func(id model.ID) bool { _, ok := slices.BinarySearch(held, id); return ok }), err
	}
	more, err := missing(tx)
	if err != nil {
		return err
	}
	for range attempts {
		if len(more) > 0 {
			if err := Documents(ctx, tx, more...); err != nil {
				return err
			}
			held = append(held, more...)
			slices.Sort(held)
		}
		inner, err := tx.Begin(ctx) // a savepoint: rolling back frees its locks
		if err != nil {
			return err
		}
		if err := next(ctx, inner); err != nil {
			return err
		}
		if more, err = missing(inner); err != nil {
			return err
		}
		if len(more) == 0 {
			return inner.Commit(ctx)
		}
		if err := inner.Rollback(ctx); err != nil {
			return err
		}
	}
	return httpx.ErrConflict.With("This is changing too fast. Please try again.")
}
