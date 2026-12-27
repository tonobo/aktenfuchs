-- Transactions in Firefly III that may belong to a document. A clear match
-- becomes a link at once; these wait for somebody to decide. Dismissed ones stay,
-- so that they are not suggested again.
create table firefly_suggestions (
  id             uuid primary key default uuidv7(),
  tenant_id      uuid not null references tenants on delete cascade,
  document_id    uuid not null references documents on delete cascade,
  transaction_id text not null, -- id of the transaction group
  title          text not null,
  counterparty   text not null default '',
  amount         numeric not null,
  currency       text not null,
  date           date not null,
  confidence     real not null check (confidence between 0 and 1),
  state          text not null default 'open' check (state in ('open', 'accepted', 'dismissed')),
  created_at     timestamptz not null default now(),
  unique (tenant_id, document_id, transaction_id)
);
create index firefly_suggestions_document on firefly_suggestions (document_id);

-- They come from somebody's bank account. So they are for editors of the owner
-- only, and when the document moves they do not move along: the old rows have
-- another tenant than the document and nobody sees them.
select app_protect('firefly_suggestions');
grant select, insert, update (title, counterparty, amount, currency, date, confidence, state), delete on firefly_suggestions to aktenfuchs_app;
create policy app_read on firefly_suggestions for select to aktenfuchs_app using (
  tenant_id = any ((select app_edit_tenants())::uuid[])
  and exists (select 1 from documents d where d.id = document_id and d.tenant_id = firefly_suggestions.tenant_id));
create policy app_insert on firefly_suggestions for insert to aktenfuchs_app with check (
  tenant_id = any ((select app_edit_tenants())::uuid[])
  and exists (select 1 from documents d where d.id = document_id and d.tenant_id = firefly_suggestions.tenant_id));
create policy app_update on firefly_suggestions for update to aktenfuchs_app
  using (tenant_id = any ((select app_edit_tenants())::uuid[]))
  with check (tenant_id = any ((select app_edit_tenants())::uuid[])
    and exists (select 1 from documents d where d.id = document_id and d.tenant_id = firefly_suggestions.tenant_id));
create policy app_delete on firefly_suggestions for delete to aktenfuchs_app using (tenant_id = any ((select app_edit_tenants())::uuid[]));

-- Webhooks and integrations belong to the admin who set them up, for
-- integrations the one who entered the token. They stop with that person's right.
alter table webhooks add column created_by uuid default app_user() references users on delete set null;
alter table integrations add column created_by uuid default app_user() references users on delete set null,
  add column busy_until timestamptz; -- jobs of this tenant wait until then

-- Switches off what nobody answers for any more, forgets its token, and tells
-- the remaining admins. The triggers call it when a right is lost, the jobs
-- before they use a webhook or an integration. Anybody may call it: it only does
-- what has to be done anyway. The payload is that of package push.
create function app_check_hooks(p_tenant uuid) returns void
language sql volatile security definer set search_path = public, pg_temp as $$
  with admins as (
    select m.user_id from memberships m join users u on u.id = m.user_id and u.disabled_at is null
      join tenants t on t.id = m.tenant_id -- not while it is being deleted
    where m.tenant_id = p_tenant and m.role = 'admin' and m.state = 'active'),
  hooks as (
    update webhooks w set enabled = false where w.tenant_id = p_tenant and w.enabled
      and not exists (select 1 from admins a where a.user_id = w.created_by)
    returning 'webhook_disabled' as action, jsonb_build_object('id', w.id) as detail, true as was_on),
  others as (
    update integrations i set config = i.config || '{"enabled": false}', secret = null, updated_at = now()
    where i.tenant_id = p_tenant and (i.secret is not null or i.config->>'enabled' = 'true')
      and not exists (select 1 from admins a where a.user_id = i.created_by)
    returning 'integration_disabled' as action, jsonb_build_object('kind', i.kind) as detail, coalesce(old.config->>'enabled' = 'true', false) as was_on),
  gone as (select * from hooks union all select * from others),
  history as (
    insert into audit_log (tenant_id, user_id, actor_name, action, detail)
    select t.id, app_user(), coalesce((select name from users where id = app_user()), ''), g.action, g.detail || '{"reason": "creator_left"}'
    from gone g join tenants t on t.id = p_tenant)
  insert into jobs (kind, tenant_id, payload, dedupe_key)
    select 'push.send', p_tenant, jsonb_build_object('text', 'integration_off', 'user', a.user_id, 'href', '/settings/integrations', 'tag', 'integration_off'),
      a.user_id || ' integration_off'
    from admins a where exists (select 1 from gone where was_on)
  on conflict (tenant_id, kind, dedupe_key) where state = 'queued' and dedupe_key is not null do nothing
$$;

create function app_admin_lost() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
begin
  perform app_check_hooks(old.tenant_id);
  return null;
end $$;
create trigger membership_admin_lost after update or delete on memberships for each row
  when (old.role = 'admin' and old.state = 'active') execute function app_admin_lost();

create function app_user_disabled() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
begin
  perform app_check_hooks(m.tenant_id) from memberships m where m.user_id = new.id and m.role = 'admin' and m.state = 'active';
  return null;
end $$;
create trigger user_disabled after update of disabled_at on users for each row
  when (old.disabled_at is null and new.disabled_at is not null) execute function app_user_disabled();

-- A person has 20 devices. For a new one, the one goes that was not used for the
-- longest time.
alter table push_subscriptions add column last_used_at timestamptz;

create function app_limit_push() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
begin
  perform 1 from users where id = new.user_id for no key update; -- one new device at a time
  delete from push_subscriptions where id in (select p.id from push_subscriptions p where p.user_id = new.user_id
    order by p.id = new.id desc, greatest(p.created_at, p.last_used_at) desc, p.id desc offset 20);
  return null;
end $$;
create trigger push_limit after insert or update of user_id on push_subscriptions for each row execute function app_limit_push();

-- Devices that got a message, noted by the job that sent it.
create function app_push_used(p_endpoints text[]) returns void
language sql security definer set search_path = public, pg_temp as $$
  update push_subscriptions set last_used_at = now() where endpoint = any (p_endpoints) and app_user() is null
    and (last_used_at is null or last_used_at < now() - interval '1 hour')
$$;

revoke all on function app_check_hooks(uuid), app_admin_lost(), app_user_disabled(), app_limit_push(), app_push_used(text[]) from public;
alter function app_check_hooks(uuid) owner to aktenfuchs_internal;
alter function app_admin_lost() owner to aktenfuchs_internal;
alter function app_user_disabled() owner to aktenfuchs_internal;
alter function app_limit_push() owner to aktenfuchs_internal;
alter function app_push_used(text[]) owner to aktenfuchs_internal;
grant execute on function app_check_hooks(uuid), app_push_used(text[]) to aktenfuchs_app;
