-- The AI could leave out what it did not answer, and so half of the amounts were
-- missing. Documents that speak of money but have no amount are read once more.
-- What people have changed or removed stays as it is.
with again as (
  update document_ingest i set classified_at = null, tries = 0, tried_at = null from documents d
  where d.id = i.document_id and i.classified_at is not null and coalesce(i.classify, true) and d.ai_policy = 'standard' and d.status in ('inbox', 'filed')
    and not exists (select 1 from facts f where f.document_id = d.id and f.key = 'gross')
    and exists (select 1 from pages p where p.document_id = d.id and p.text ~* '(€|\$|\m(EUR|Euro|USD|CHF)\M)')
    and not exists (select 1 from jobs j where j.document_id = d.id and j.kind in ('process', 'classify') and j.state in ('queued', 'running'))
  returning d.id, d.tenant_id)
insert into jobs (kind, tenant_id, document_id, dedupe_key, fetched) select 'classify', tenant_id, id, id::text, true from again;
