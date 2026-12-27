-- What a review of sharing, the separation of archives and "without AI" has found.

---------------------------------------------------------------------------
-- A document changes its owner
---------------------------------------------------------------------------

-- Whether the text and the subject of its mail go along; the sender decides.
alter table handovers add column with_mail boolean not null default false;

-- The mail that a document came with, as the owner had it who gave the document
-- away without it. It is there again when the document comes back. Nobody reads
-- this but the two functions below.
create table left_mails (
  document_id uuid not null references documents on delete cascade,
  tenant_id   uuid not null references tenants on delete cascade,
  content     jsonb not null,
  primary key (document_id, tenant_id)
);
create index left_mails_tenant on left_mails (tenant_id);
select app_protect('left_mails');

-- Takes the mail off an attachment. Of a document that is a mail nothing is
-- owner_only, but it has these fields and the link as well, so it stays whole.
create function app_leave_mail(p_document uuid, p_tenant uuid) returns void
language plpgsql security definer set search_path = public, pg_temp as $$
declare d documents;
begin
  select * into d from documents where id = p_document;
  if d.mime = 'message/rfc822' then return; end if;
  insert into left_mails (document_id, tenant_id, content)
    select p_document, p_tenant, x.content from (select jsonb_strip_nulls(jsonb_build_object(
      'text', (select string_agg(text, E'\n\n' order by n) from pages where document_id = p_document and owner_only),
      'chunks', (select jsonb_agg(text order by idx) from chunks where document_id = p_document and owner_only),
      'links', (select jsonb_agg(jsonb_build_object('target', target_id, 'title', title, 'url', url) order by id) from links where document_id = p_document and kind = 'mail'),
      'source', (select nullif(jsonb_object_agg(key, value), '{}') from jsonb_each(d.source) where key in ('from', 'subject', 'messageId')),
      'origins', (select jsonb_object_agg(id, source) from document_origins where document_id = p_document and source ?| array['from', 'subject', 'messageId']))) as content) x
    where x.content <> '{}'
    on conflict (document_id, tenant_id) do update set content = excluded.content;
  if not found then return; end if;
  delete from chunks where document_id = p_document and owner_only;
  delete from pages where document_id = p_document and owner_only;
  delete from links where document_id = p_document and kind = 'mail';
  update document_origins set source = source - array['from', 'subject', 'messageId'] where document_id = p_document;
  update documents set source = source - array['from', 'subject', 'messageId'] where id = p_document;
end $$;

create function app_bring_mail(p_document uuid, p_tenant uuid) returns void
language plpgsql security definer set search_path = public, pg_temp as $$
declare
  c jsonb;
  page integer;
begin
  delete from left_mails where document_id = p_document and tenant_id = p_tenant returning content into c;
  if not found then return; end if;
  select coalesce(max(n), 0) + 1 into page from pages where document_id = p_document;
  insert into pages (document_id, n, text, source) select p_document, page, c ->> 'text', 'mail' where c ? 'text';
  insert into chunks (tenant_id, document_id, idx, page_from, page_to, text, owner_only) -- the sweep makes the vectors
    select p_tenant, p_document, x.i + (select coalesce(max(idx), -1) from chunks where document_id = p_document), page, page, x.t, true
    from jsonb_array_elements_text(c -> 'chunks') with ordinality x(t, i);
  insert into links (document_id, kind, target_id, title, url)
    select p_document, 'mail', x ->> 'target', coalesce(x ->> 'title', ''), x ->> 'url' from jsonb_array_elements(c -> 'links') x;
  update document_origins o set source = c -> 'origins' -> o.id::text where document_id = p_document and c -> 'origins' ? o.id::text;
  update documents set source = source || (c -> 'source') where id = p_document and c ? 'source';
end $$;

-- As in 0001, and:
-- An archive without AI makes what comes into it "without AI", too.
-- The mail stays behind, unless app.with_mail says otherwise or nobody in the new
-- archive reads it who did not before.
-- What the new owner shares by a tag or the channel does not get the document:
-- such a tag is only suggested, and so is sharing.
create or replace function app_document_moved() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
begin
  if tg_op = 'UPDATE' and new.tenant_id <> old.tenant_id then
    if new.ai_policy <> 'none' and exists (select 1 from tenants where id = new.tenant_id and ai_policy_default = 'none') then
      update documents set ai_policy = 'none' where id = new.id; -- its own statement, for the triggers that delete the vectors
      insert into audit_log (tenant_id, document_id, user_id, actor_name, action, detail)
        values (new.tenant_id, new.id, app_user(), coalesce((select name from users where id = app_user()), ''), 'policy_changed', '{"policy": "none"}');
    end if;
    if coalesce(current_setting('app.with_mail', true), '') <> 'on' and exists (
        select 1 from memberships m where m.tenant_id = new.tenant_id and m.state = 'active' and not exists (
          select 1 from memberships o where o.tenant_id = old.tenant_id and o.user_id = m.user_id and o.state = 'active')) then
      perform app_leave_mail(new.id, old.tenant_id);
    end if;
    perform app_bring_mail(new.id, new.tenant_id);
    -- The owner's tags come along by name.
    insert into tags (tenant_id, name, color)
      select new.tenant_id, t.name, t.color from document_tags dt join tags t on t.id = dt.tag_id
      where dt.document_id = new.id and dt.tenant_id = old.tenant_id and dt.state = 'confirmed' order by lower(t.name)
      on conflict do nothing;
    perform 1 from tags where tenant_id = new.tenant_id and lower(name) in (
      select lower(t.name) from document_tags dt join tags t on t.id = dt.tag_id
      where dt.document_id = new.id and dt.tenant_id = old.tenant_id and dt.state = 'confirmed') order by id for key share;
    -- Both at once and in the same order for a move in the other direction.
    perform pg_advisory_xact_lock(k) from (
      select app_share_lock_key(t) as k from unnest(array[old.tenant_id, new.tenant_id]) t order by 1) x;
    update shares set revoked_at = now() where document_id = new.id and revoked_at is null;
    update handovers set state = 'withdrawn', decided_at = now() where document_id = new.id and state = 'open';
    -- Own tags that the new owner had on it as a recipient share from now on, too.
    update document_tags dt set state = 'suggested' where dt.document_id = new.id and dt.tenant_id = new.tenant_id and dt.state = 'confirmed'
      and exists (select 1 from shares s where s.tag_id = dt.tag_id and s.revoked_at is null);
    insert into document_tags (tenant_id, document_id, tag_id, state, source)
      select new.tenant_id, new.id, n.id, case when exists (select 1 from shares s where s.tag_id = n.id and s.revoked_at is null) then 'suggested' else 'confirmed' end, dt.source
        from document_tags dt
        join tags t on t.id = dt.tag_id
        join tags n on n.tenant_id = new.tenant_id and lower(n.name) = lower(t.name)
      where dt.document_id = new.id and dt.tenant_id = old.tenant_id and dt.state = 'confirmed'
      on conflict do nothing;
    delete from document_tags where document_id = new.id and tenant_id = old.tenant_id;
    delete from document_categories where document_id = new.id and tenant_id in (old.tenant_id, new.tenant_id);
    delete from document_suggestions where document_id = new.id;
    insert into document_suggestions (document_id, kind, target_tenant, reason)
      select distinct new.id, 'share', s.target_tenant, 'new_owner' from shares s where s.owner_tenant = new.tenant_id and s.revoked_at is null
        and (s.channel_id = new.channel_id or s.tag_id in (select tag_id from document_tags where document_id = new.id and tenant_id = new.tenant_id));
    update documents set channel_id = null where id = new.id
      and exists (select 1 from shares s where s.channel_id = new.channel_id and s.revoked_at is null);
    -- The title of these names a booking of the old owner's bank account.
    delete from links where document_id = new.id and kind = 'firefly';
    delete from deadlines where document_id = new.id and tenant_id = old.tenant_id and not derived;
    update deadlines set tenant_id = new.tenant_id where document_id = new.id and derived;
    -- A running job finishes for the old tenant; if it has to run again, it does
    -- so for the new one.
    begin
      update jobs set tenant_id = new.tenant_id where document_id = new.id and tenant_id = old.tenant_id and state <> 'done';
    exception when unique_violation then -- the new tenant has a waiting job with that key
      update jobs set tenant_id = new.tenant_id, dedupe_key = null
        where document_id = new.id and tenant_id = old.tenant_id and state <> 'done';
    end;
    update document_origins set channel_id = null where document_id = new.id;
    perform app_refresh_tag_names(new.id);
  end if;
  perform app_refresh_document_grants(new.id);
  return null;
end $$;

-- As in 0001, and the document waits in the inbox: the new owner has seen only
-- its title.
create or replace function app_accept_handover(p_id uuid) returns uuid
language plpgsql security definer set search_path = public, pg_temp as $$
declare h handovers;
begin
  perform app_lock_handover(p_id, true);
  select * into h from handovers where id = p_id and state = 'open' and to_tenant = any (app_edit_tenants()) for update;
  if not found then raise exception 'no such handover' using errcode = 'no_data_found'; end if;
  update handovers set state = 'accepted', decided_at = now() where id = h.id;
  perform set_config('app.with_mail', case when h.with_mail then 'on' else '' end, true);
  update documents set tenant_id = h.to_tenant, updated_at = now(), status = case status when 'filed' then 'inbox' else status end, filed_at = null
    where id = h.document_id and tenant_id = h.from_tenant;
  if not found then raise exception 'the document has moved on' using errcode = 'no_data_found'; end if;
  perform set_config('app.with_mail', '', true);
  insert into audit_log (tenant_id, document_id, user_id, actor_name, action, detail)
    select t, h.document_id, app_user(), coalesce((select name from users where id = app_user()), ''), 'handover_accepted',
      jsonb_build_object('fromTenantId', h.from_tenant, 'toTenantId', h.to_tenant)
    from unnest(array[h.from_tenant, h.to_tenant]) t;
  return h.document_id;
end $$;

---------------------------------------------------------------------------
-- Groups and members
---------------------------------------------------------------------------

-- Who leaves a group, or is removed from it, no longer sees who is in it. So what
-- they share with it ends, unless somebody else of the owner is still there. The
-- database does it, because whoever removes them cannot end their shares.
create function app_group_left() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
declare
  ends uuid[];
  s record;
begin
  if not exists (select 1 from tenants where id = old.tenant_id and kind = 'virtual') then return null; end if; -- or it is being deleted
  select array_agg(x.id) into ends from shares x where x.target_tenant = old.tenant_id and x.revoked_at is null
    and exists (select 1 from memberships m where m.tenant_id = x.owner_tenant and m.user_id = old.user_id and m.state = 'active')
    and not exists (select 1 from memberships m join memberships g on g.user_id = m.user_id and g.tenant_id = old.tenant_id and g.state = 'active'
      where m.tenant_id = x.owner_tenant and m.state = 'active');
  perform 1 from documents where id in (select document_id from shares where id = any (ends)) order by id for no key update;
  for s in select x.*, coalesce(t.name, c.name) as name from shares x left join tags t on t.id = x.tag_id left join channels c on c.id = x.channel_id
      where x.id = any (ends) order by app_share_lock_key(x.owner_tenant), x.id loop
    update shares set revoked_at = now() where id = s.id and revoked_at is null;
    if not found or app_user() is not null and not s.owner_tenant = any (app_edit_tenants()) then continue; end if; -- app_share_left has told the owner
    insert into audit_log (tenant_id, document_id, user_id, actor_name, action, detail)
      select s.owner_tenant, s.document_id, app_user(), coalesce((select name from users where id = app_user()), ''), 'unshared',
        jsonb_strip_nulls(jsonb_build_object('to', g.name, 'permission', s.permission, 'name', s.name,
          'subject', case when s.tag_id is not null then 'tag' when s.channel_id is not null then 'channel' end))
      from tenants g where g.id = old.tenant_id;
    insert into events (type, tenant_id, audience) values ('membership', s.owner_tenant, array[s.owner_tenant, s.target_tenant]);
  end loop;
  return null;
end $$;
create trigger group_left after delete on memberships for each row when (old.state = 'active') execute function app_group_left();
create trigger group_left_state after update of state on memberships for each row
  when (old.state = 'active' and new.state <> 'active') execute function app_group_left();

-- Those who have left before.
with ended as (
  update shares s set revoked_at = now() from tenants g where g.id = s.target_tenant and g.kind = 'virtual' and s.revoked_at is null and not exists (
    select 1 from memberships m join memberships x on x.user_id = m.user_id and x.tenant_id = g.id and x.state = 'active'
    where m.tenant_id = s.owner_tenant and m.state = 'active')
  returning s.*, g.name as group_name)
insert into audit_log (tenant_id, document_id, action, detail)
  select e.owner_tenant, e.document_id, 'unshared', jsonb_strip_nulls(jsonb_build_object('to', e.group_name, 'permission', e.permission, 'name', coalesce(t.name, c.name),
    'subject', case when e.tag_id is not null then 'tag' when e.channel_id is not null then 'channel' end))
  from ended e left join tags t on t.id = e.tag_id left join channels c on c.id = e.channel_id;

-- As in 0001, and an invitation is answered once: who has declined needs a new one.
create or replace function app_membership_guard() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
declare
  t tenants;
  joins boolean := tg_op = 'INSERT' or (tg_op = 'UPDATE' and new.state = 'active' and old.state <> 'active');
begin
  if joins then perform 1 from tenants where id = new.tenant_id for share; end if; -- the person may get a login right now
  select * into t from tenants where id = coalesce(new.tenant_id, old.tenant_id);
  if not found then return coalesce(new, old); end if; -- the tenant is being deleted

  if joins and t.user_id is not null and new.user_id <> t.user_id then
    raise exception 'nobody can be added to the tenant of a person with login' using errcode = 'insufficient_privilege';
  end if;
  if tg_op = 'UPDATE' and app_is_request() then
    if new.state <> old.state and (new.user_id is distinct from app_user() or old.state <> 'pending') then
      raise exception 'only the invited user can answer an invitation, and only once' using errcode = 'insufficient_privilege';
    end if;
    if new.role <> old.role and not new.tenant_id = any (app_admin_tenants()) then
      raise exception 'only an admin can change roles' using errcode = 'insufficient_privilege';
    end if;
  end if;

  if tg_op <> 'INSERT' and old.role = 'admin' and old.state = 'active'
     and (tg_op = 'DELETE' or new.role <> 'admin' or new.state <> 'active') then
    if old.user_id = t.user_id then
      raise exception 'a person stays admin of their own tenant' using errcode = 'insufficient_privilege';
    end if;
    perform 1 from tenants where id = t.id for update; -- two admins leaving at once
    if not exists (select 1 from memberships m where m.tenant_id = t.id and m.user_id <> old.user_id
                   and m.role = 'admin' and m.state = 'active') then
      raise exception 'the last admin cannot leave' using errcode = 'check_violation', constraint = 'memberships_last_admin';
    end if;
  end if;
  return coalesce(new, old);
end $$;

-- As in 0001. For the tenant of others the policies answer, so that nobody learns
-- which id is a group.
create or replace function app_require_real_tenant() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
begin
  if exists (select 1 from tenants where id = new.tenant_id and kind = 'virtual')
     and (not app_is_request() or new.tenant_id = any (app_read_tenants())) then
    raise exception 'a virtual tenant cannot own %', tg_table_name using errcode = 'check_violation';
  end if;
  return new;
end $$;

-- People whose archive others manage as well, such as a child with or without a
-- login. Who shares with them has to know, but not who that is.
create function app_managed_people() returns setof uuid
language sql stable security definer set search_path = public, pg_temp as $$
  select t.id from tenants t where cardinality(app_read_tenants()) > 0 and t.kind = 'person'
    and exists (select 1 from memberships m where m.tenant_id = t.id and m.state = 'active' and m.user_id is distinct from t.user_id)
$$;

-- As in 0006, but a document of a business concerns the business and those who
-- work there, not the families and other businesses of them.
create or replace function app_ingest_people(p_tenant uuid) returns table (tenant_id uuid, name text, has_login boolean, kind text)
language sql stable security definer set search_path = public, pg_temp as $$
  with crew as (select m.user_id from memberships m where m.tenant_id = p_tenant and m.state = 'active'),
  circle as (select distinct m.tenant_id as id from memberships m join crew using (user_id) where m.state = 'active'),
  people as (
    select id from circle where not exists (select 1 from tenants where id = p_tenant and kind = 'business')
    union select p_tenant
    union select p.id from tenants p join crew on crew.user_id = p.user_id
    union select p.id from circle c join tenants g on g.id = c.id and g.kind <> 'business'
      join memberships m on m.tenant_id = g.id and m.state = 'active' join tenants p on p.user_id = m.user_id
      where not exists (select 1 from tenants where id = p_tenant and kind = 'business'))
  select t.id, t.name, t.user_id is not null, t.kind from people join tenants t using (id)
  where p_tenant = any (app_edit_tenants()) and t.kind <> 'virtual' and (t.ai_policy_default <> 'none' or t.id = p_tenant)
  order by t.id = p_tenant desc, t.name, t.id
$$;

-- As in 0025, and for a day somebody who has just been removed, to be told so.
create or replace function app_push_targets(p_user uuid, p_tenant uuid)
returns table (user_id uuid, locale text, endpoint text, p256dh text, auth text)
language sql stable security definer set search_path = public, pg_temp as $$
  with mine as (select unnest(app_read_tenants()) as id),
  near as (
    select id from mine
    union select s.target_tenant from shares s join mine on mine.id = s.owner_tenant where s.revoked_at is null
    union select h.to_tenant from handovers h join mine on mine.id = h.from_tenant where h.state = 'open')
  select u.id, u.locale, p.endpoint, p.p256dh, p.auth
  from push_subscriptions p join users u on u.id = p.user_id and u.disabled_at is null and not app_access_rests(u.id)
  where app_user() is null and (exists (
    select 1 from memberships m where m.user_id = u.id
      and ((m.tenant_id = p_tenant and m.state = 'active' and m.tenant_id in (select id from near))
        or (m.user_id = p_user and (m.tenant_id in (select id from near) and m.state = 'active'
                                    or m.tenant_id in (select id from mine) and m.state = 'pending'))))
    or u.id = p_user and exists (select 1 from audit_log a where a.tenant_id in (select id from mine) and a.at > now() - interval '1 day'
      and a.action = 'member_removed' and a.detail ->> 'userId' = p_user::text))
$$;

---------------------------------------------------------------------------
-- Files of a shared document
---------------------------------------------------------------------------

-- Somebody a document is shared with gets the newest version of each file, and
-- once pages were changed not the original either: it still has what the owner
-- took out.
create function app_shared_file(p_document uuid, p_role text, p_version integer) returns boolean
language sql stable security definer set search_path = public, pg_temp as $$
  select exists (select 1 from visible_documents v where v.id = p_document)
    and p_version = (select max(f.version) from document_files f where f.document_id = p_document and f.role = p_role)
    and (p_role <> 'original' or not exists (select 1 from audit_log a where a.document_id = p_document and a.action = 'pages_changed'))
$$;
drop policy app_read on document_files;
create policy app_read on document_files for select to aktenfuchs_app using (
  exists (select 1 from documents d where d.id = document_files.document_id
    and (d.tenant_id = any ((select app_read_tenants())::uuid[]) or app_shared_file(document_files.document_id, document_files.role, document_files.version))));

---------------------------------------------------------------------------

do $$
declare f regprocedure;
begin
  foreach f in array array['app_leave_mail(uuid, uuid)', 'app_bring_mail(uuid, uuid)', 'app_group_left()', 'app_managed_people()', 'app_shared_file(uuid, text, integer)']::regprocedure[] loop
    execute format('revoke all on function %s from public', f);
    execute format('alter function %s owner to aktenfuchs_internal', f);
  end loop;
end $$;
grant execute on function app_managed_people(), app_shared_file(uuid, text, integer) to aktenfuchs_app;
