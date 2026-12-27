package documents

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/documents/lock"
	"aktenfuchs/internal/duplicates"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/stacks"
)

func (m *module) apart(w http.ResponseWriter, r *http.Request) error {
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return err
	}
	var ids []model.ID
	if err := m.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		ids, err = m.Apart(ctx, tx, id)
		return err
	}); err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, map[string]any{"ids": ids})
}

// Apart implements app.Documents.
func (m *module) Apart(ctx context.Context, tx pgx.Tx, id model.ID) ([]model.ID, error) {
	if err := lock.Stacks(ctx, tx, false, id); err != nil {
		return nil, err
	}
	t, err := check(ctx, tx, id, mayOwn)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select id from documents where part_of = $1 and not part_copy order by part_no`, id)
	if err != nil {
		return nil, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[model.ID])
	if err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return nil, httpx.ErrConflict.With("The document is not made of others.")
	}
	// The same letter in one piece shall not go into the trash with the stack.
	if err := duplicates.SeparateAll(ctx, tx, &m.app.Services, id); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `update documents set status = part_from, part_of = null, part_no = null, part_from = null, part_closed = false, updated_at = now() where part_of = $1 and not part_copy`, id); err != nil {
		return nil, err
	}
	// aktenfuchs neither joins them again by itself nor asks.
	if err := stacks.Refuse(ctx, tx, ids); err != nil {
		return nil, err
	}
	for _, part := range ids {
		p, err := check(ctx, tx, part, mayOwn)
		if err != nil {
			return nil, err
		}
		if err := p.audit(ctx, tx, model.HistoryApart, map[string]any{"documentId": id}); err != nil {
			return nil, err
		}
		// It may have been joined before the AI had seen all of it.
		var open, closed bool
		if err := tx.QueryRow(ctx, `select exists (select 1 from document_ingest where document_id = d.id and classify and classified_at is null)
				or exists (select 1 from chunks where document_id = d.id and embedding is null),
				exists (select 1 from tenants where id = d.tenant_id and ai_policy_default = 'none') or exists (select 1 from channels where id = d.channel_id and ai_policy = 'none')
			from documents d where d.id = $1`, part).Scan(&open, &closed); err != nil {
			return nil, err
		}
		switch {
		case !open || p.policy != model.AIStandard:
		case closed: // the archive or the way in, since then: as with everything that was still waiting
			if err := m.SetAIPolicy(ctx, tx, part, model.AINone); err != nil {
				return nil, err
			}
		default:
			if err := m.app.Services.Ingestor().Reprocess(ctx, tx, part, model.ReprocessOptions{}); err != nil {
				return nil, err
			}
		}
		if err := p.changed(ctx, tx); err != nil {
			return nil, err
		}
	}
	if t.status == model.StatusTrashed {
		return ids, t.changed(ctx, tx)
	}
	return ids, m.trash(ctx, tx, id)
}

// closeParts closes what is behind a stack that was closed, since its text is
// theirs. They remember that it was not their own doing.
func (m *module) closeParts(ctx context.Context, tx pgx.Tx, whole model.ID) error {
	ids, err := partsOf(ctx, tx, whole, model.AIStandard)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := m.setPolicy(ctx, tx, id, model.AINone, true); err != nil {
			return err
		}
	}
	return nil
}

// openParts opens the parts that were closed with their stack. If one was closed
// itself, the stack stays closed.
func (m *module) openParts(ctx context.Context, tx pgx.Tx, whole model.ID) error {
	var own bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from documents where part_of = $1 and ai_policy = 'none' and not part_closed)`, whole).Scan(&own); err != nil {
		return err
	}
	if own {
		return httpx.ErrPartWithoutAI
	}
	ids, err := partsOf(ctx, tx, whole, model.AINone)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := m.setPolicy(ctx, tx, id, model.AIStandard, true); err != nil {
			return err
		}
	}
	return nil
}

func partsOf(ctx context.Context, tx pgx.Tx, whole model.ID, p model.AIPolicy) ([]model.ID, error) {
	rows, err := tx.Query(ctx, `select id from documents where part_of = $1 and ai_policy = $2 order by id`, whole, string(p))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[model.ID])
}
