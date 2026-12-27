package ingest

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/db"
	"aktenfuchs/internal/events"
	"aktenfuchs/internal/jobs"
	"aktenfuchs/internal/metrics"
	"aktenfuchs/internal/model"
)

const embedBatch = 64

// embeddable is the condition for a passage of the documents d that may have a
// vector: that of a mail only if the mail is not closed.
const embeddable = `(not (c.owner_only or d.mime = 'message/rfc822') or not app_mail_closed(d.id))`

// embed is the job that gets the vectors for the search. Each batch is stored
// at once, so a repeated job continues.
func (s *service) embed(ctx context.Context, j jobs.Job) error {
	defer metrics.Since(s.app.Metrics.StepDuration.WithLabelValues("embed"), time.Now())
	for {
		var ids []model.ID
		var texts []string
		mail := false
		err := s.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			rows, err := tx.Query(ctx, `select c.id, c.text, c.owner_only from chunks c join documents d on d.id = c.document_id
				where c.document_id = $1 and c.embedding is null and d.ai_policy = 'standard' and d.status not in ('trashed', 'part') and `+embeddable+` order by c.idx limit $2`, j.Document, embedBatch)
			if err != nil {
				return err
			}
			var id model.ID
			var text string
			var ofMail bool
			_, err = pgx.ForEachRow(rows, []any{&id, &text, &ofMail}, func() error {
				mail = mail || ofMail
				ids, texts = append(ids, id), append(texts, text)
				return nil
			})
			return err
		})
		if err != nil {
			return err
		}
		if len(ids) == 0 {
			return s.embedded(ctx, j.Document)
		}
		scope := model.AIScope{Docs: []model.ID{j.Document}, Tenant: j.Tenant}
		if mail {
			scope.Mails = scope.Docs
		}
		res, err := s.app.Services.AI().Embed(ctx, model.EmbedRequest{Scope: scope, Texts: texts})
		if mail && errors.Is(err, app.ErrPolicyNone) {
			continue // the mail was closed at this moment, the document itself may go on
		}
		if errors.Is(err, app.ErrPolicyNone) || errors.Is(err, app.ErrUnavailable) || errors.Is(err, app.ErrAINoMeaning) {
			return nil
		}
		if why := app.AIWaits(err); why != "" {
			return s.park(ctx, j.Document, why, false)
		}
		if err != nil {
			return err
		}
		if err := s.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			// Locks the document first, as everybody does, and looks whether it
			// may still have vectors.
			var policy model.AIPolicy
			err := tx.QueryRow(ctx, `select ai_policy from documents where id = $1 for update`, j.Document).Scan(&policy)
			if errors.Is(err, pgx.ErrNoRows) {
				return errMoved
			}
			if err != nil || policy != model.AIStandard {
				return err
			}
			if _, err := tx.Exec(ctx, `select app_lock_mails($1::uuid, true)`, j.Document); err != nil {
				return err
			}
			for i, id := range ids { // but not of a mail that was closed meanwhile; the database would refuse it
				if _, err := tx.Exec(ctx, `update chunks c set embedding = $2::vector, embed_model = $3 from documents d where c.id = $1 and d.id = c.document_id and `+embeddable, id, db.Vector(res.Vectors[i]), res.Model); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return err
		}
	}
}

// embedded clears an earlier failure of this step.
func (s *service) embedded(ctx context.Context, id model.ID) error {
	return s.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update documents set processing_step = null, processing_error = null where id = $1 and processing_step = 'embed'`, id)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		return events.PublishDocument(ctx, tx, id)
	})
}
