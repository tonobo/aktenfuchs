package db_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/db"
	"aktenfuchs/internal/dbtest"
)

func TestAfterCommit(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	calls := 0
	for _, end := range []error{errors.New("no"), nil} {
		err := e.DB.System(t.Context(), db.Jobs, func(ctx context.Context, _ pgx.Tx) error {
			db.AfterCommit(ctx, func() { calls++ })
			if calls != 0 {
				t.Error("called before the end")
			}
			return end
		})
		if !errors.Is(err, end) {
			t.Fatal(err)
		}
	}
	if calls != 1 {
		t.Errorf("%d calls, want the one of the commit", calls)
	}
}
