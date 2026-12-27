package ingest

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/db"
	"aktenfuchs/internal/events"
	"aktenfuchs/internal/jobs"
	"aktenfuchs/internal/metrics"
	"aktenfuchs/internal/model"
)

const (
	embedBatch = 64 // passages of one request
	embedJoin  = 30 // documents that may join the one of the job
)

// embeddable is the condition for a passage of the documents d that may have a
// vector: that of a mail only if the mail is not closed.
const embeddable = `(not (c.owner_only or d.mime = 'message/rfc822') or not app_mail_closed(d.id))`

// embed is the job that gets the vectors for the search. Each batch is stored
// at once, so a repeated job continues. Most documents are short, and requests
// are what the provider counts: others of the archive that wait for the same
// join in, and their own jobs then find nothing left to do.
func (s *service) embed(ctx context.Context, j jobs.Job) error {
	defer metrics.Since(s.app.Metrics.StepDuration.WithLabelValues("embed"), time.Now())
	alone := false
	for {
		var ids, docs, mails []model.ID // docs has one for each passage
		var texts []string
		err := s.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			rows, err := tx.Query(ctx, `with own as (select exists (select 1 from chunks where document_id = $1 and embedding is null) as open),
				of as (select $1::uuid as id, 0 as n union all
					select * from (select q.document_id, row_number() over (order by q.run_at, q.id) from jobs q, own where own.open and not $4 and q.kind = '`+jobEmbed+`' and q.state = 'queued'
						and q.tenant_id = $3 and q.document_id <> $1 and q.run_at <= now() order by q.run_at, q.id limit `+strconv.Itoa(embedJoin)+`) q)
				select c.id, c.document_id, c.text, c.owner_only from of join documents d using (id) join chunks c on c.document_id = d.id
				where c.embedding is null and d.tenant_id = $3 and d.ai_policy = 'standard' and d.status not in ('trashed', 'part') and `+embeddable+` order by of.n, c.document_id, c.idx limit $2`, j.Document, embedBatch, j.Tenant, alone)
			if err != nil {
				return err
			}
			var id, doc model.ID
			var text string
			var ofMail bool
			_, err = pgx.ForEachRow(rows, []any{&id, &doc, &text, &ofMail}, func() error {
				if ofMail && !slices.Contains(mails, doc) {
					mails = append(mails, doc)
				}
				ids, docs, texts = append(ids, id), append(docs, doc), append(texts, text)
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
		scope := model.AIScope{Docs: slices.Compact(slices.Clone(docs)), Tenant: j.Tenant, Mails: mails}
		res, err := s.app.Services.AI().Embed(ctx, model.EmbedRequest{Scope: scope, Texts: texts})
		if err != nil && len(scope.Docs) > 1 && errors.Is(err, app.ErrPolicyNone) {
			alone = true // one of the others may not go out any more
			continue
		}
		if len(mails) > 0 && errors.Is(err, app.ErrPolicyNone) {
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
		for from := 0; from < len(ids); {
			to := from + 1
			for to < len(ids) && docs[to] == docs[from] {
				to++
			}
			if err := s.keepVectors(ctx, docs[from], ids[from:to], res.Vectors[from:to], res.Model); err != nil && (docs[from] == j.Document || !errors.Is(err, errMoved)) {
				return err
			}
			from = to
		}
	}
}

func (s *service) keepVectors(ctx context.Context, document model.ID, ids []model.ID, vectors [][]float32, name string) error {
	return s.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		// Locks the document first, as everybody does, and looks whether it
		// may still have vectors.
		var policy model.AIPolicy
		err := tx.QueryRow(ctx, `select ai_policy from documents where id = $1 for update`, document).Scan(&policy)
		if errors.Is(err, pgx.ErrNoRows) {
			return errMoved
		}
		if err != nil || policy != model.AIStandard {
			return err
		}
		if _, err := tx.Exec(ctx, `select app_lock_mails($1::uuid, true)`, document); err != nil {
			return err
		}
		for i, id := range ids { // but not of a mail that was closed meanwhile; the database would refuse it
			if _, err := tx.Exec(ctx, `update chunks c set embedding = $2::vector, embed_model = $3 from documents d where c.id = $1 and d.id = c.document_id and `+embeddable, id, db.Vector(vectors[i]), name); err != nil {
				return err
			}
		}
		return nil
	})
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
