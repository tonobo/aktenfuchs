-- Pages of mails from strangers are recognized only up to a limit, see
-- internal/ingest. Whoever orders a document to be read again wants all of them.
alter table document_ingest add column all_pages boolean not null default false;

-- Pages that were recognized of a document the caller edits and of all others
-- that came with the same mail.
create function app_mail_pages_read(p_document uuid) returns integer
language sql stable security definer set search_path = public, pg_temp as $$
  select count(*)::integer from pages p where p.source in ('mistral_ocr', 'tesseract')
    and exists (select 1 from documents d where d.id = p_document and d.tenant_id = any (app_edit_tenants()))
    and p.document_id in (select p_document union select b.document_id from document_mails a
      join document_mails b on b.archive = a.archive and b.mail = a.mail where a.document_id = p_document)
$$;
revoke all on function app_mail_pages_read(uuid) from public;
alter function app_mail_pages_read(uuid) owner to aktenfuchs_internal;
grant execute on function app_mail_pages_read(uuid) to aktenfuchs_app;
