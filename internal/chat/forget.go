package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/db"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/tenancy"
)

const (
	forgetEvery = 10 * time.Minute
	forgetBatch = 50 // messages in a transaction
)

// forget removes the passages of documents that people cannot see any more,
// deleted or no longer shared, from what the chat keeps for the next question.
// They are not sent since that moment, see turn.prepare; this ends the storage.
func (s *service) forget(ctx context.Context) error {
	var users []model.ID
	err := s.app.DB.System(ctx, db.Auth, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select id from users order by id`)
		if err != nil {
			return err
		}
		users, err = pgx.CollectRows(rows, pgx.RowTo[model.ID])
		return err
	})
	if err != nil {
		return err
	}
	var errs []error
	for _, user := range users {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := s.forgetFor(ctx, user); err != nil {
			errs = append(errs, fmt.Errorf("chats of user %s: %w", user, err))
		}
	}
	return errors.Join(errs...)
}

func (s *service) forgetFor(ctx context.Context, user model.ID) error {
	actor, err := s.app.DB.Actor(ctx, user)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // deleted a moment ago
	}
	if err != nil {
		return err
	}
	ctx = tenancy.With(ctx, actor)
	// Titles and values of a document stand in what was done with it.
	if err := s.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update chat_actions a set summary = '', payload = jsonb_build_object('tool', a.kind, 'plan', jsonb_build_object('op', a.payload #> '{plan,op}', 'reach', a.payload #> '{plan,reach}')), undo = '[]',
				state = case when a.state = 'open' then 'rejected' else a.state end
			where a.summary <> '' and exists (select unnest(a.documents) except select d.id from documents d where d.id = any (a.documents))`)
		return err
	}); err != nil {
		return err
	}
	for {
		n := 0
		err := s.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			rows, err := tx.Query(ctx, `select m.id, m.trace, l.lost from chat_messages m
				cross join lateral (select array(select s from unnest(m.source_documents) s
					where s <> all (m.forgotten) and not exists (select 1 from documents d where d.id = s)) as lost) l
				where m.role = 'assistant' and cardinality(l.lost) > 0 order by m.id limit $1::int for update of m`, forgetBatch)
			if err != nil {
				return err
			}
			type row struct {
				id    model.ID
				trace []byte
				lost  []model.ID
			}
			list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (x row, err error) { return x, r.Scan(&x.id, &x.trace, &x.lost) })
			if err != nil {
				return err
			}
			n = len(list)
			for _, x := range list {
				var t trace
				if len(x.trace) > 0 && x.trace[0] == '{' {
					if err := json.Unmarshal(x.trace, &t); err != nil {
						return err
					}
				}
				t.forget(x.lost)
				if _, err := tx.Exec(ctx, `update chat_messages set trace = $2::jsonb, forgotten = forgotten || $3::uuid[] where id = $1`, x.id, db.JSON(t), x.lost); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil || n < forgetBatch {
			return err
		}
	}
}

// forget removes what comes from the lost documents, and all that the model
// wrote on the way, since it may have read them before.
func (t *trace) forget(lost []model.ID) {
	for i := range t.Steps {
		s := &t.Steps[i]
		s.Content = ""
		for c := range s.Calls {
			s.Calls[c].Arguments = json.RawMessage(`{}`)
		}
		if s.Output != nil {
			s.Output.Forget(func(id model.ID) bool { return slices.Contains(lost, id) })
		}
	}
}
