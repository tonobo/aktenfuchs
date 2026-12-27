package ingest

import (
	"context"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/events"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/pdf"
)

const sourceHere = "tesseract" // as the AI module calls it

// Documents whose payer may not use AI now are taken in all the same: read here
// if possible, found by their text, and put into the inbox with a note. They
// wait in document_ingest.waits_since and go on when the permission is given,
// the month changes or the cap is raised.

// refusal says why nothing about the documents of a tenant may go to a provider
// at the cost of whoever pays for them, or "".
func refusal(ctx context.Context, tx pgx.Tx, tenant model.ID) (why string, err error) {
	err = tx.QueryRow(ctx, `select coalesce(app_ai_tenant_refusal($1::uuid), '')`, tenant).Scan(&why)
	return why, err
}

// tenantAI reports whether the documents of a tenant have a provider for texts,
// also if it cannot be used right now, and whether that one makes vectors that
// fit ours.
func (s *service) tenantAI(ctx context.Context, tx pgx.Tx, tenant model.ID) (has, embeds bool, err error) {
	var own bool
	if err := tx.QueryRow(ctx, `select own, embeds from app_ai_tenant_has($1::uuid)`, tenant).Scan(&own, &embeds); err != nil {
		return false, false, err
	}
	if own {
		return true, embeds, nil
	}
	has = s.app.Config.HetznerAPIKey != ""
	return has, has, nil
}

func waitingProblem(why string) string {
	if why == app.WaitsNotAllowed {
		return model.ProblemAINotAllowed
	}
	if why == app.WaitsCap || why == app.WaitsCapTotal {
		return model.ProblemAICap
	}
	return model.ProblemAIOwn
}

// setWaiting notes what the document waits for, or with "" that it does not.
func setWaiting(ctx context.Context, tx pgx.Tx, id model.ID, why string) error {
	if why == "" {
		_, err := tx.Exec(ctx, `update document_ingest set waits_since = null, waits_for = null where document_id = $1 and waits_since is not null`, id)
		return err
	}
	_, err := tx.Exec(ctx, `insert into document_ingest as i (document_id, waits_since, waits_for) values ($1, now(), $2)
		on conflict (document_id) do update set waits_since = coalesce(i.waits_since, now()), waits_for = $2`, id, why)
	return err
}

// park ends a job that was refused. visible: more than the vectors is missing,
// so people see a note.
func (s *service) park(ctx context.Context, id model.ID, why string, visible bool) error {
	if err := s.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := load(ctx, tx, id, true); err != nil {
			return err
		}
		if err := setWaiting(ctx, tx, id, why); err != nil || !visible {
			return err
		}
		if _, err := tx.Exec(ctx, `update documents set status = case status when 'processing' then 'inbox' else status end,
				processing_step = case when processing_error is null or processing_step = $2 then $2 else processing_step end,
				processing_error = case when processing_error is null or processing_step = $2 then $3 else processing_error end
			where id = $1`, id, model.StepClassify, waitingProblem(why)); err != nil {
			return err
		}
		return events.PublishDocument(ctx, tx, id)
	}); err != nil || !visible {
		return err
	}
	return s.arrive(ctx, id, false)
}

// readHere reads scans without a provider. It never fails because of a page:
// what cannot be read stays empty until the provider gets it. A page that has a
// text already keeps it.
func (s *service) readHere(ctx context.Context, d *document, f *pdf.File, scans []int, lang string) ([]storedPage, error) {
	var fresh []int
	for _, n := range scans {
		if source, known := d.pages[n]; !known || source == sourceText {
			fresh = append(fresh, n)
		}
	}
	if len(fresh) == 0 {
		return nil, nil
	}
	pages, err := s.recognize(ctx, d, f, fresh, lang, true)
	if err == nil {
		return pages, nil
	}
	if ctx.Err() != nil {
		return nil, err
	}
	s.log.WarnContext(ctx, "scans wait for the provider without a text of our own", "document", d.id, "err", err)
	pages = make([]storedPage, len(fresh))
	for i, n := range fresh {
		pages[i] = storedPage{n: n, source: sourceHere}
	}
	return pages, nil
}

// resume lets documents go on that waited, the oldest first and only a few of a
// tenant at a time.
func (s *service) resume(ctx context.Context) error {
	return s.app.EachTenant(ctx, func(ctx context.Context, tenant model.ID) error {
		var ended []model.ID
		if err := s.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) (err error) {
			ended, err = s.resumeTenant(ctx, tx, tenant)
			return err
		}); err != nil {
			return err
		}
		for _, id := range ended {
			if err := s.arrive(ctx, id, false); err != nil {
				return err
			}
		}
		return nil
	})
}

// resumeTenant returns the documents that wait no more because people have taken
// them away from the AI.
func (s *service) resumeTenant(ctx context.Context, tx pgx.Tx, tenant model.ID) (ended []model.ID, err error) {
	var waiting bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from document_ingest i join documents d on d.id = i.document_id
		where i.waits_since is not null and d.tenant_id = $1 and d.status not in ('trashed', 'part'))`, tenant).Scan(&waiting); err != nil || !waiting {
		return nil, err
	}
	ids := func(sql string, args ...any) ([]model.ID, error) {
		rows, err := tx.Query(ctx, sql, args...)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowTo[model.ID])
	}
	show := func(list []model.ID, step, problem string) error {
		for _, id := range list {
			if _, err := tx.Exec(ctx, `update documents set processing_step = nullif($2, ''), processing_error = nullif($3, '')
				where id = $1 and processing_error in ('ai_not_allowed', 'ai_cap', 'ai_own')`, id, step, problem); err != nil {
				return err
			}
			if err := events.PublishDocument(ctx, tx, id); err != nil {
				return err
			}
		}
		return nil
	}

	if ended, err = ids(`select d.id from documents d join document_ingest i on i.document_id = d.id where d.tenant_id = $1 and i.waits_since is not null
		and (d.ai_policy <> 'standard' or d.mime = 'message/rfc822' and app_mail_closed(d.id)) for update of d`, tenant); err != nil {
		return nil, err
	}
	if len(ended) > 0 {
		if _, err := tx.Exec(ctx, `update document_ingest set waits_since = null, waits_for = null, local_pages = '{}' where document_id = any ($1::uuid[])`, ended); err != nil {
			return nil, err
		}
		if err := show(ended, "", ""); err != nil {
			return nil, err
		}
	}

	why, err := refusal(ctx, tx, tenant)
	if err != nil {
		return nil, err
	}
	if why != "" {
		changed, err := ids(`update document_ingest i set waits_for = $2 from documents d where d.id = i.document_id and d.tenant_id = $1
			and i.waits_since is not null and i.waits_for <> $2 returning d.id`, tenant, why)
		if err != nil {
			return nil, err
		}
		return ended, show(changed, model.StepClassify, waitingProblem(why))
	}

	type work struct {
		ID       model.ID
		Local    bool
		Classify bool
	}
	rows, err := tx.Query(ctx, `select d.id, i.local_pages <> '{}' or not exists (select 1 from chunks c where c.document_id = d.id),
			i.classify and i.classified_at is null
		from documents d join document_ingest i on i.document_id = d.id
		where d.tenant_id = $1 and i.waits_since is not null and d.status not in ('trashed', 'part')
			and not exists (select 1 from jobs j where j.document_id = d.id and j.kind in ('process', 'classify', 'embed') and j.state in ('queued', 'running'))
		order by d.added_at, d.id
		limit greatest(0, $2 - (select count(*) from jobs j where j.tenant_id = $1 and j.kind in ('process', 'classify', 'embed') and j.state in ('queued', 'running')))
		for update of d`, tenant, resumeAtOnce)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[work])
	if err != nil {
		return nil, err
	}
	for _, w := range list {
		// What has not been filed yet arrives once more: now the channel can
		// file it by itself.
		if _, err := tx.Exec(ctx, `update document_ingest i set waits_since = null, waits_for = null,
				reread = array(select unnest(i.reread) union select unnest(i.local_pages) order by 1), local_pages = '{}',
				arrived_at = case when d.status = 'inbox' and c.auto_file <> 'off' then null else i.arrived_at end
			from documents d left join channels c on c.id = d.channel_id where d.id = i.document_id and d.id = $1`, w.ID); err != nil {
			return nil, err
		}
		step, kinds := model.StepEmbed, []string{jobEmbed}
		switch {
		case w.Local:
			step, kinds = model.StepProcess, []string{jobProcess}
		case w.Classify:
			step, kinds = model.StepClassify, []string{jobClassify, jobEmbed}
		}
		for _, kind := range kinds {
			if err := s.again(ctx, tx, kind, tenant, w.ID); err != nil {
				return nil, err
			}
		}
		if err := show([]model.ID{w.ID}, step, ""); err != nil {
			return nil, err
		}
	}
	return ended, nil
}
