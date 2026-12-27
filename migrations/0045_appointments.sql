-- A mail with a file for the calendar was shown as a problem, although its text
-- says the same. Such mails go the end of their way in once more, so those that
-- a person has ordered are filed. What people have changed stays as it is.
with calm as (
  update document_ingest i set left_out = (select jsonb_agg(case when x ->> 'reason' = 'unsupported' then x || '{"reason": "calendar"}' else x end order by n) from jsonb_array_elements(i.left_out) with ordinality as e (x, n)),
    classified_at = case when d.ai_policy = 'standard' then null else i.classified_at end, arrived_at = case when d.ai_policy = 'standard' then null else i.arrived_at end, tries = 0, tried_at = null
  from documents d
  where d.id = i.document_id and d.processing_error = 'left_unsupported' and d.status in ('inbox', 'filed') and i.left_out <> '[]'
    and not exists (select 1 from jsonb_array_elements(i.left_out) x where not (x ->> 'reason' = 'picture' or x ->> 'reason' = 'unsupported' and x ->> 'name' ~* '\.ics$'))
    and not exists (select 1 from jobs j where j.document_id = d.id and j.kind in ('process', 'classify') and j.state in ('queued', 'running'))
  returning d.id, d.tenant_id, d.ai_policy),
fine as (update documents set processing_error = null from calm where documents.id = calm.id)
insert into jobs (kind, tenant_id, document_id, dedupe_key, fetched) select 'classify', tenant_id, id, id::text, true from calm where ai_policy = 'standard';
