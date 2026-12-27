-- Export, import and integrity.

-- What an import has already taken over from another system, so that it can be
-- stopped, continued and repeated. Without it a repeated import would bring back
-- documents that somebody has moved or deleted in the meantime.
create table import_items (
  tenant_id   uuid not null references tenants on delete cascade,
  source      text not null, -- name of the other system
  external_id text not null, -- id there
  sha256      text not null check (sha256 ~ '^[0-9a-f]{64}$'),
  started_at  timestamptz not null default now(),
  -- Null: stopped between storing the file and the steps after it.
  finished_at timestamptz,
  primary key (tenant_id, source, external_id)
);
select app_protect_tenant_table('import_items', 'admin');

-- When a stored file was last compared with its checksum. The nightly check
-- takes the ones that have waited longest, so that every file has its turn.
create table blob_checks (
  tenant_id  uuid not null,
  sha256     text not null,
  checked_at timestamptz not null default now(),
  ok         boolean not null,
  primary key (tenant_id, sha256),
  foreign key (tenant_id, sha256) references blobs (tenant_id, sha256) on delete cascade
);
create index blob_checks_oldest on blob_checks (tenant_id, checked_at);
select app_protect_tenant_table('blob_checks', 'admin');

-- Writes the history of a document read back from an export, with its old times
-- and names. Only for commands acting for a tenant: people cannot write a past,
-- and a document that has one already keeps it.
create function app_restore_history(p_document uuid, p_entries jsonb) returns void
language plpgsql security definer set search_path = public, pg_temp as $$
declare owner uuid;
begin
  select tenant_id into owner from documents where id = p_document and tenant_id = any (app_admin_tenants()) for key share;
  if app_user() is not null or owner is null
     or exists (select 1 from audit_log where document_id = p_document and tenant_id = owner) then
    raise exception 'no permission to restore this history' using errcode = 'insufficient_privilege';
  end if;
  insert into audit_log (tenant_id, document_id, actor_name, action, detail, at)
    select owner, p_document, coalesce(e.actor, ''), e.action, coalesce(e.detail, '{}'), e.at
    from jsonb_to_recordset(p_entries) as e (at timestamptz, actor text, action text, detail jsonb)
    where e.at <= now();
end $$;
revoke all on function app_restore_history(uuid, jsonb) from public;
alter function app_restore_history(uuid, jsonb) owner to aktenfuchs_internal;
grant execute on function app_restore_history(uuid, jsonb) to aktenfuchs_app;
