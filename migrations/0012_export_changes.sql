-- Which documents have changed since an earlier export. updated_at is not
-- enough: text that was read again, a new thumbnail, or a fact or tag that was
-- taken away leave no time behind.
--
-- Rows are only added, never updated, so that two transactions that change the
-- same documents do not wait for each other. There is no foreign key for the
-- same reason. app_prune_document_changes throws away what is not needed.
create table document_changes (
  document_id uuid not null,
  changed_at  timestamptz not null default clock_timestamp()
);
create index document_changes_document on document_changes (document_id, changed_at desc);
select app_protect('document_changes');
grant select on document_changes to aktenfuchs_app;
create policy app_read on document_changes for select to aktenfuchs_app using (
  exists (select 1 from documents d where d.id = document_id and d.tenant_id = any ((select app_read_tenants())::uuid[])));

-- The first export after this has everything.
insert into document_changes (document_id) select id from documents;

-- "changed" has the rows of the statement. With the argument "own", rows of
-- others, such as the tags of a recipient, do not count: they are not exported.
create function app_note_changes() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
begin
  if tg_nargs > 0 then
    insert into document_changes (document_id) select distinct d.id from changed c join documents d on d.id = c.document_id and d.tenant_id = c.tenant_id;
  else
    insert into document_changes (document_id) select distinct d.id from changed c join documents d on d.id = c.document_id;
  end if;
  return null;
end $$;

do $$
declare t text; own text;
begin
  foreach t in array array['document_files', 'pages', 'facts', 'links', 'document_origins', 'document_tags', 'deadlines', 'audit_log'] loop
    own := case when t in ('document_tags', 'deadlines', 'audit_log') then '''own''' else '' end;
    execute format('create trigger z_changed_insert after insert on %I referencing new table as changed for each statement execute function app_note_changes(%s)', t, own);
    execute format('create trigger z_changed_update after update on %I referencing new table as changed for each statement execute function app_note_changes(%s)', t, own);
    execute format('create trigger z_changed_delete after delete on %I referencing old table as changed for each statement execute function app_note_changes(%s)', t, own);
  end loop;
end $$;

create function app_note_new_documents() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
begin
  insert into document_changes (document_id) select id from changed;
  return null;
end $$;
create trigger z_changed_insert after insert on documents referencing new table as changed
  for each statement execute function app_note_new_documents();

-- Only what an export shows; the steps of processing do not count. A document
-- that appears or disappears changes the links that lead to it, too.
create function app_note_changed_documents() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
begin
  insert into document_changes (document_id)
    select n.id from after_update n join before_update o using (id)
    where (n.tenant_id, n.title, n.doc_date, n.added_at, n.filed_at, n.updated_at, n.status, n.ai_policy, n.lang, n.page_count, n.correspondent_name,
        n.category_name, n.category_key, n.has_einvoice, n.missing_attachment, n.processing_error, n.source_kind, n.source, n.original_sha256, n.mime, n.size)
      is distinct from (o.tenant_id, o.title, o.doc_date, o.added_at, o.filed_at, o.updated_at, o.status, o.ai_policy, o.lang, o.page_count, o.correspondent_name,
        o.category_name, o.category_key, o.has_einvoice, o.missing_attachment, o.processing_error, o.source_kind, o.source, o.original_sha256, o.mime, o.size)
    union
    select k.document_id from after_update n join before_update o using (id) join links k on k.target_document_id = n.id
    where (n.tenant_id, n.original_sha256, n.status = 'trashed') is distinct from (o.tenant_id, o.original_sha256, o.status = 'trashed');
  return null;
end $$;
create trigger z_changed_update after update on documents referencing new table as after_update old table as before_update
  for each statement execute function app_note_changed_documents();

-- The names of tags are not in the rows of the documents.
create function app_note_renamed_tags() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
begin
  insert into document_changes (document_id)
    select distinct dt.document_id from after_update n join before_update o using (id)
      join document_tags dt on dt.tag_id = n.id join documents d on d.id = dt.document_id and d.tenant_id = n.tenant_id
    where n.name <> o.name;
  return null;
end $$;
create trigger z_changed_update after update on tags referencing new table as after_update old table as before_update
  for each statement execute function app_note_renamed_tags();

-- Keeps the last change of each document. The newest hour stays as it is, a
-- transaction may still be adding to it.
create function app_prune_document_changes() returns bigint language plpgsql security definer set search_path = public, pg_temp as $$
declare n bigint;
begin
  delete from document_changes c where c.changed_at < now() - interval '1 hour' and (
    exists (select 1 from document_changes x where x.document_id = c.document_id and (x.changed_at, x.ctid) > (c.changed_at, c.ctid))
    or not exists (select 1 from documents d where d.id = c.document_id));
  get diagnostics n = row_count;
  return n;
end $$;

do $$
declare f text;
begin
  foreach f in array array['app_note_changes', 'app_note_new_documents', 'app_note_changed_documents', 'app_note_renamed_tags', 'app_prune_document_changes'] loop
    execute format('revoke all on function %I() from public', f);
    execute format('alter function %I() owner to aktenfuchs_internal', f);
  end loop;
end $$;
grant execute on function app_prune_document_changes() to aktenfuchs_app;
