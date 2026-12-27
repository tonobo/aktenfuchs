-- Programs that somebody has connected through /mcp act for that person, but
-- they only read documents. db.DB.Tx sets app.only_reads for them. From then on
-- the database shows them the tables their tools need and nothing else, and
-- refuses every change, also inside SECURITY DEFINER functions.

set local lock_timeout = '5s';

create function app_only_reads() returns boolean language sql stable parallel safe
  return coalesce(current_setting('app.only_reads', true), '') = 'on';

create function app_refuse_change() returns trigger language plpgsql as $$
begin
  raise exception 'this access only reads, it cannot change %', tg_table_name using errcode = 'insufficient_privilege';
end $$;

-- Closes a table for these programs. The setting stands in the trigger itself,
-- because every role that writes would need the right to call a function.
create function app_close_to_readers(tbl regclass) returns void language plpgsql as $$
begin
  execute format('create policy only_reads on %s as restrictive for select to aktenfuchs_app using (not (select app_only_reads()))', tbl);
  execute format('create trigger only_reads before insert or update or delete on %s for each statement
    when (current_setting(''app.only_reads'', true) = ''on'') execute function app_refuse_change()', tbl);
end $$;

-- As in 0014, and closed from the start: a new table that the tools need has to
-- be opened with "drop policy only_reads", and is then listed in
-- internal/db/readers_test.go.
create or replace function app_protect(tbl regclass) returns void language plpgsql as $$
begin
  execute format('alter table %s enable row level security', tbl);
  execute format('alter table %s force row level security', tbl);
  execute format('create policy internal on %s to aktenfuchs_internal using (true) with check (true)', tbl);
  execute format('create policy backup_read on %s for select to aktenfuchs_backup using (true)', tbl);
  execute format('grant select, insert, update, delete on %s to aktenfuchs_internal', tbl);
  execute format('grant select on %s to aktenfuchs_backup', tbl);
  perform app_close_to_readers(tbl);
end $$;

select app_close_to_readers(oid) from pg_class
  where relnamespace = 'public'::regnamespace and relkind in ('r', 'p') and relrowsecurity order by relname;

-- What the tools read.
drop policy only_reads on documents;
drop policy only_reads on document_grants;
drop policy only_reads on document_tags;
drop policy only_reads on document_categories;
drop policy only_reads on tags;
drop policy only_reads on categories;
drop policy only_reads on correspondents;
drop policy only_reads on facts;
drop policy only_reads on pages;
drop policy only_reads on chunks;
drop policy only_reads on tenants;

-- A search counts, and so do its costs, but these only through app_ai_reserve
-- and app_ai_settle, which run as somebody else.
drop policy only_reads on search_usage;
drop trigger only_reads on search_usage;
drop trigger only_reads on ai_usage;
drop trigger only_reads on ai_reservations;
create trigger only_reads before insert or update or delete on ai_usage for each statement
  when (current_setting('app.only_reads', true) = 'on' and current_user = 'aktenfuchs_app') execute function app_refuse_change();
create trigger only_reads before insert or update or delete on ai_reservations for each statement
  when (current_setting('app.only_reads', true) = 'on' and current_user = 'aktenfuchs_app') execute function app_refuse_change();
-- Only the note that the provider of an own account fails, see app_ai_note.
drop trigger only_reads on ai_accounts;
create trigger only_reads before insert or delete on ai_accounts for each statement
  when (current_setting('app.only_reads', true) = 'on') execute function app_refuse_change();
create trigger only_reads_note before update on ai_accounts for each row
  when (current_setting('app.only_reads', true) = 'on'
    and to_jsonb(new) - '{problem,problem_at}'::text[] is distinct from to_jsonb(old) - '{problem,problem_at}'::text[]) execute function app_refuse_change();

-- As in 0001, but a name that only documents in the trash have is left out, too.
create or replace function app_vocabulary(p_tenant uuid) returns table (kind text, id uuid, name text, key text, uses bigint)
language sql stable security definer set search_path = public, pg_temp as $$
  with used as (
    select dt.tag_id as id, d.id as doc, d.ai_policy <> 'none' and d.status <> 'trashed' as ok from document_tags dt join documents d on d.id = dt.document_id
      where dt.tenant_id = p_tenant
    union select d.correspondent_id, d.id, d.ai_policy <> 'none' and d.status <> 'trashed' from documents d where d.tenant_id = p_tenant and d.correspondent_id is not null
    union select d.category_id, d.id, d.ai_policy <> 'none' and d.status <> 'trashed' from documents d where d.tenant_id = p_tenant and d.category_id is not null
    union select dc.category_id, d.id, d.ai_policy <> 'none' and d.status <> 'trashed' from document_categories dc join documents d on d.id = dc.document_id
      where dc.tenant_id = p_tenant),
  n as (select id, count(*) as total, count(*) filter (where ok) as ok from used group by id),
  names as (
    select 'tag' as kind, id, name, null::text as key from tags where tenant_id = p_tenant
    union all select 'correspondent', id, name, null from correspondents where tenant_id = p_tenant
    union all select 'category', id, name, key from categories where tenant_id = p_tenant)
  select v.kind, v.id, case when n.total > 0 and n.ok = 0 then v.key else v.name end, v.key, coalesce(n.ok, 0)
  from names v left join n using (id)
  where p_tenant = any (app_read_tenants())
    and (n.ok > 0 or v.key is not null or (n.total is null and v.kind <> 'correspondent'))
$$;

-- Who registered an app, as a network, so that a flood makes room among its
-- own registrations and not among those of others.
alter table oauth_clients add column network text;
