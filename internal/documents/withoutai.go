package documents

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/documents/lock"
	"aktenfuchs/internal/jobs"
	"aktenfuchs/internal/model"
)

const (
	jobWithoutAI = "documents.without_ai"
	// atOnceWithoutAI are changed together with the switch, the others by a job.
	atOnceWithoutAI = 200

	// Documents of an owner or a channel that is "without AI" now: those that
	// would still go to a provider without anybody doing something, or all. For a
	// part that depends on its stack, which it closes.
	selectWithoutAI = `select d.id from documents d where d.tenant_id = $1 and ($2::uuid is null or d.channel_id = $2::uuid) and d.ai_policy <> 'none' and ($4::uuid is null or d.id > $4::uuid)
		and case when $2::uuid is null then exists (select 1 from tenants where id = $1 and ai_policy_default = 'none')
			else exists (select 1 from channels where id = $2::uuid and ai_policy = 'none') end
		and ($3::boolean or exists (select 1 from documents w where w.id in (d.id, case when d.part_of is not null then app_whole(d.id) end) and w.ai_policy <> 'none'
			and (w.status = 'processing' or exists (select 1 from document_ingest i where i.document_id = w.id and i.waits_since is not null)
				or exists (select 1 from jobs j where j.document_id = w.id and j.state in ('queued', 'running') and j.kind in ('process', 'classify', 'embed')))))
		order by d.id limit $5`
)

type withoutAI struct {
	Channel  model.ID `json:"channel,omitempty"`
	Existing bool     `json:"existing,omitempty"`
}

// WithoutAI implements app.Documents.
func (m *module) WithoutAI(ctx context.Context, tx pgx.Tx, tenant, channel model.ID, existing bool) error {
	// What is being stored under the old policy has to be there to be found. The
	// caller holds the row of the owner or the channel, never "for update": what is
	// waited for refers to them.
	if err := lock.NoIntake(ctx, tx, tenant); err != nil {
		return err
	}
	w := withoutAI{channel, existing}
	ids, err := w.next(ctx, tx, tenant, "")
	if err != nil {
		return err
	}
	if err := lock.Stacks(ctx, tx, false, ids...); err != nil {
		return err
	}
	for _, id := range ids {
		if err := m.closeOne(ctx, tx, id, w); err != nil {
			return err
		}
	}
	if len(ids) < atOnceWithoutAI {
		return nil
	}
	key := string(channel)
	if existing {
		key += " all"
	}
	return jobs.Enqueue(ctx, tx, jobs.Spec{Kind: jobWithoutAI, Tenant: tenant, Payload: w, DedupeKey: key})
}

func (w withoutAI) next(ctx context.Context, tx pgx.Tx, tenant, after model.ID) ([]model.ID, error) {
	rows, err := tx.Query(ctx, selectWithoutAI, tenant, w.Channel, w.Existing, after, atOnceWithoutAI)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[model.ID])
}

// closeOne closes a document. If that is for the whole archive, a part is closed
// with its stack, so that it can be opened with it again.
func (m *module) closeOne(ctx context.Context, tx pgx.Tx, id model.ID, w withoutAI) error {
	if w.Channel == "" {
		var whole model.ID
		var closed bool // meanwhile, with its stack
		if err := tx.QueryRow(ctx, `select app_whole(id), ai_policy = 'none' from documents where id = $1`, id).Scan(&whole, &closed); err != nil || closed {
			return err
		}
		id = whole
	}
	return m.SetAIPolicy(ctx, tx, id, model.AINone)
}

// closeToAI is the job for what WithoutAI has left. Each document has its own
// transaction, so nobody waits for thousands of them.
func (m *module) closeToAI(ctx context.Context, j jobs.Job) error {
	var w withoutAI
	if err := j.Decode(&w); err != nil {
		return err
	}
	for after := model.ID(""); ; {
		var ids []model.ID
		if err := m.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) (err error) {
			ids, err = w.next(ctx, tx, j.Tenant, after)
			return err
		}); err != nil || len(ids) == 0 {
			return err
		}
		for _, id := range ids {
			if err := m.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error { return m.closeOne(ctx, tx, id, w) }); err != nil && !errors.Is(err, pgx.ErrNoRows) { // deleted by now
				return err
			}
		}
		after = ids[len(ids)-1]
	}
}

var withoutAIJob = jobs.HandlerOpts{Concurrency: 1, Timeout: time.Hour}
