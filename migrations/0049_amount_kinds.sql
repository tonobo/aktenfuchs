-- Offers, loans, wages and financed purchases were counted as spent. What an
-- amount is only the text can tell, so documents with an amount are read once
-- more. What people have changed or removed stays as it is.
with again as (
  update document_ingest i set classified_at = null, tries = 0, tried_at = null from documents d
  where d.id = i.document_id and i.classified_at is not null and coalesce(i.classify, true) and d.ai_policy = 'standard' and d.status in ('inbox', 'filed')
    and exists (select 1 from facts f where f.document_id = d.id and f.key in ('gross', 'net'))
    and not exists (select 1 from facts f where f.document_id = d.id and f.key = 'amount_kind')
    and not exists (select 1 from jobs j where j.document_id = d.id and j.kind in ('process', 'classify') and j.state in ('queued', 'running'))
  returning d.id, d.tenant_id)
insert into jobs (kind, tenant_id, document_id, dedupe_key, fetched) select 'classify', tenant_id, id, id::text, true from again;
