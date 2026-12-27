package search

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/tenancy"
)

// perMinute is how often a user's searches may ask the provider, on all
// servers together. Beyond that they find by words only.
const perMinute = 30

var errTooMany = errors.New("search: too many searches for the provider")

// spend takes one of the user's requests to the provider.
func (s *service) spend(ctx context.Context) error {
	if a, _ := tenancy.For(ctx); a.UserID == "" {
		return nil
	}
	return s.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `insert into search_usage as u (user_id, at) values (app_user(), array[clock_timestamp()])
			on conflict (user_id) do update set at = array(select t from unnest(u.at) t where t > clock_timestamp() - interval '1 minute') || clock_timestamp()
			where (select count(*) from unnest(u.at) t where t > clock_timestamp() - interval '1 minute') < $1`, perMinute)
		if err == nil && tag.RowsAffected() == 0 {
			err = errTooMany
			s.app.Metrics.RateLimited.WithLabelValues("search").Inc()
		}
		return err
	})
}
