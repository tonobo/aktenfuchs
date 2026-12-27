-- Taking files in and processing them.

-- What the pipeline knows about a document, for itself only. The restore of an
-- export writes classify, classified_at and arrived_at, too: restored documents
-- are not sent to the AI again and nobody is notified.
create table document_ingest (
  document_id   uuid primary key references documents on delete cascade,
  -- What the pipeline wrote last, field by field: a field that differs by now
  -- was changed by a person and is left alone. See machine.go.
  auto          jsonb not null default '{}',
  classify      boolean not null default true, -- ask the AI for title, facts, ...
  classified_at timestamptz,
  arrived_at    timestamptz,                   -- told people about it, or filed it
  -- Pages whose text is to be recognized again. Each one leaves the list when
  -- its new text is stored, so a repeated job goes on where it was.
  reread        integer[] not null default '{}',
  -- After giving up the pipeline tries again now and then.
  tries         integer not null default 0,
  tried_at      timestamptz,
  -- What could not be taken out of a mail or archive: [{"name", "reason"}]. The
  -- document is the mail or archive itself then, kept because of it.
  left_out      jsonb not null default '[]',
  -- Runs of the job "process" that began and did not end, because the process
  -- was killed. Two in a row are enough.
  lost          integer not null default 0,
  -- Failed attempts to make a PDF of an Office file that can work later.
  unconverted    integer not null default 0,
  unconverted_at timestamptz
);
select app_protect('document_ingest');
grant select, insert, update on document_ingest to aktenfuchs_app;
create policy app_read on document_ingest for select to aktenfuchs_app using (
  exists (select 1 from documents d where d.id = document_id and d.tenant_id = any ((select app_read_tenants())::uuid[])));
create policy app_insert on document_ingest for insert to aktenfuchs_app with check (app_document_owned(document_id));
create policy app_update on document_ingest for update to aktenfuchs_app
  using (app_document_owned(document_id)) with check (app_document_owned(document_id));

-- The same mail arrives with other transport headers each time, so its file hash
-- does not recognize it. mail_key is a hash of what the sender wrote. The
-- document is the mail, or an attachment that its text went along with.
create table ingest_mails (
  tenant_id   uuid not null,
  mail_key    text not null check (mail_key ~ '^[0-9a-f]{64}$'),
  document_id uuid not null,
  primary key (tenant_id, mail_key),
  foreign key (tenant_id, document_id) references documents (tenant_id, id) on update cascade on delete cascade
);
create index ingest_mails_document on ingest_mails (tenant_id, document_id);
select app_protect_tenant_table('ingest_mails');

-- Whom a document of the tenant may concern: tenants its members belong to, and
-- the people they share a group or a child with. Colleagues in a business do not
-- count. Whoever keeps their own documents away from the AI is not named to it
-- either, except in their own documents.
create function app_ingest_people(p_tenant uuid) returns table (tenant_id uuid, name text, has_login boolean, kind text)
language sql stable security definer set search_path = public, pg_temp as $$
  with crew as (select m.user_id from memberships m where m.tenant_id = p_tenant and m.state = 'active'),
  circle as (select distinct m.tenant_id as id from memberships m join crew using (user_id) where m.state = 'active'),
  people as (
    select id from circle
    union select p.id from circle c join tenants g on g.id = c.id and g.kind <> 'business'
      join memberships m on m.tenant_id = g.id and m.state = 'active' join tenants p on p.user_id = m.user_id)
  select t.id, t.name, t.user_id is not null, t.kind from people join tenants t using (id)
  where p_tenant = any (app_edit_tenants()) and t.kind <> 'virtual' and (t.ai_policy_default <> 'none' or t.id = p_tenant)
  order by t.id = p_tenant desc, t.name, t.id
$$;
revoke all on function app_ingest_people(uuid) from public;
alter function app_ingest_people(uuid) owner to aktenfuchs_internal;
grant execute on function app_ingest_people(uuid) to aktenfuchs_app;

-- Removes the damaged content of a file, so that the intact one can be stored
-- in the same transaction. The caller has compared the hashes.
create function app_clear_blob(p_tenant uuid, p_sha256 text, p_size bigint) returns void
language plpgsql security definer set search_path = public, pg_temp as $$
begin
  if not p_tenant = any (app_edit_tenants()) then
    raise exception 'not an editor of this tenant' using errcode = 'insufficient_privilege';
  end if;
  delete from blob_chunks where tenant_id = p_tenant and sha256 = p_sha256;
  delete from blob_checks where tenant_id = p_tenant and sha256 = p_sha256;
  update blobs set size = p_size, touched_at = now() where tenant_id = p_tenant and sha256 = p_sha256;
end $$;
revoke all on function app_clear_blob(uuid, text, bigint) from public;
alter function app_clear_blob(uuid, text, bigint) owner to aktenfuchs_internal;
grant execute on function app_clear_blob(uuid, text, bigint) to aktenfuchs_app;
