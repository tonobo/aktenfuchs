package chat

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
)

const (
	maxRunning   = 2 // turns of one user at a time, in all chats
	chatPatience = 45 * time.Second
	userPatience = 10 * time.Second
	lease        = 20 * time.Second // after that a silent process counts as dead
	renewEvery   = 5 * time.Second
	pollEvery    = 250 * time.Millisecond
	watchEvery   = 500 * time.Millisecond
)

// Turns stand in line in the table chat_turns, so that a chat reads as it was
// written whichever process answers. All transactions here are short: none is
// open while an answer is written.

// enter puts a turn at the end of the line.
func (s *service) enter(ctx context.Context, chat model.ID) (turn model.ID, err error) {
	turn = model.NewID()
	err = s.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := loadChat(ctx, tx, chat); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into chat_turns (id, chat_id, user_id, expires_at) values ($1, $2, app_user(), clock_timestamp() + make_interval(secs => $3))`,
			turn, chat, lease.Seconds())
		return err
	})
	return turn, err
}

// leave takes it out again.
func (s *service) leave(ctx context.Context, turn model.ID) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), saveTime)
	defer cancel()
	err := s.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `delete from chat_turns where id = $1`, turn)
		return err
	})
	if err != nil { // then it expires
		slog.WarnContext(ctx, "chat turn not removed", "error", err)
	}
}

// begin waits until it is this turn's time and runs fn in the transaction that
// starts it. With stop it asks the running one to end early.
func (s *service) begin(ctx context.Context, chat, turn model.ID, stop bool, fn func(ctx context.Context, tx pgx.Tx) error) error {
	start := time.Now()
	for {
		var before, others int
		err := s.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			// One at a time per user, or two turns could both see a free place.
			if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended('aktenfuchs.turns.' || app_user()::text, 0))`); err != nil {
				return err
			}
			var ticket int64
			err := tx.QueryRow(ctx, `update chat_turns set expires_at = clock_timestamp() + make_interval(secs => $2) where id = $1 returning ticket`, turn, lease.Seconds()).Scan(&ticket)
			if errors.Is(err, pgx.ErrNoRows) {
				return errSuperseded
			}
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `delete from chat_turns where user_id = app_user() and expires_at < clock_timestamp()`); err != nil {
				return err
			}
			if err := tx.QueryRow(ctx, `select count(*) filter (where chat_id = $1 and ticket < $2), count(*) filter (where running and chat_id <> $1)
				from chat_turns where user_id = app_user()`, chat, ticket).Scan(&before, &others); err != nil {
				return err
			}
			if before > 0 || others >= maxRunning {
				if stop {
					_, err = tx.Exec(ctx, `update chat_turns set stop = true where chat_id = $1 and running and not stop`, chat)
				}
				return err
			}
			if _, err := tx.Exec(ctx, `update chat_turns set running = true where id = $1`, turn); err != nil {
				return err
			}
			return fn(ctx, tx)
		})
		switch {
		case errors.Is(err, errSuperseded):
			return httpx.ErrConflict
		case err != nil:
			return err
		case before == 0 && others < maxRunning:
			return nil
		case before == 0 && time.Since(start) > s.userPatience:
			s.app.Metrics.RateLimited.WithLabelValues("chat").Inc()
			return httpx.ErrRateLimited.With("Other answers are still being written.")
		case time.Since(start) > s.chatPatience:
			return httpx.ErrConflict.With("Another answer in this chat is being written.")
		}
		select {
		case <-time.After(pollEvery):
		case <-ctx.Done():
			return ctx.Err()
		case <-s.life.Done():
			return httpx.ErrUnavailable.With("The server is restarting.")
		}
	}
}

// watch keeps the place of a running turn. It calls stop when another turn asks
// for it, or when the place is lost: then the answer could not be stored.
func (s *service) watch(ctx context.Context, turn model.ID, stop context.CancelFunc) {
	tick := time.NewTicker(watchEvery)
	defer tick.Stop()
	renewed := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		var asked bool
		err := s.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			if time.Since(renewed) < renewEvery {
				return tx.QueryRow(ctx, `select stop from chat_turns where id = $1`, turn).Scan(&asked)
			}
			err := tx.QueryRow(ctx, `update chat_turns set expires_at = clock_timestamp() + make_interval(secs => $2) where id = $1 returning stop`, turn, lease.Seconds()).Scan(&asked)
			if err == nil {
				renewed = time.Now()
			}
			return err
		})
		if asked || errors.Is(err, pgx.ErrNoRows) || time.Since(renewed) > lease {
			stop()
			return
		}
	}
}
