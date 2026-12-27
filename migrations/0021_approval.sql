-- New accounts wait until an admin lets them in.
--
-- Whoever waits is switched off as well (disabled_at), which every way in checks
-- already: sessions, tokens, calendars, reminders, devices, and also the version
-- of the program that still runs while this one is rolled out. waiting_since only
-- tells the two apart: waiting, or blocked by an admin.
--
-- Both have a default, so that an account nobody has decided about waits. That
-- too is for the older version, which does not know the columns.

create table access_settings (
  id           boolean primary key default true check (id), -- one row
  new_accounts text not null default 'wait' check (new_accounts in ('wait', 'start'))
);
select app_protect('access_settings');
grant select, update on access_settings to aktenfuchs_auth;
create policy auth on access_settings to aktenfuchs_auth using (true) with check (true);
insert into access_settings default values;

-- Nobody who answers for the tenant may use aktenfuchs: its mail addresses,
-- mailboxes, scanners and folders rest, or documents would come in and cost
-- something. A tenant without any member is left alone.
create function app_tenant_asleep(p_tenant uuid) returns boolean
language sql stable security definer set search_path = public, pg_temp as $$
  select exists (select 1 from memberships m where m.tenant_id = p_tenant and m.state = 'active')
    and not exists (select 1 from memberships m join users u on u.id = m.user_id
      where m.tenant_id = p_tenant and m.state = 'active' and u.disabled_at is null)
$$;

-- An access exclusive lock on users stops everybody. If somebody is in the way,
-- let go and try again, so that nobody waits behind this for long.
do $$
declare old_timeout text := current_setting('lock_timeout');
begin
  for attempt in 1..60 loop
    begin
      perform set_config('lock_timeout', '1s', true);
      lock table users, channels in access exclusive mode;
      alter table users
        add column waiting_since timestamptz,                -- null: decided
        add column announced_at  timestamptz,                -- the admins have been told, which happens once
        add column invited       boolean not null default false, -- an admin has entered the address
        add constraint users_waiting check (waiting_since is null or disabled_at is not null);
      alter table users alter column disabled_at set default now(), alter column waiting_since set default now();
      create policy asleep on channels as restrictive for select to aktenfuchs_ingress using (not app_tenant_asleep(tenant_id));
      exit;
    exception when lock_not_available or deadlock_detected then
      if attempt = 60 then
        raise exception 'a table is in use for too long; end the query or the dump that holds it and migrate again';
      end if;
      perform pg_sleep(0.5 + random());
    end;
  end loop;
  perform set_config('lock_timeout', old_timeout, true);
end $$;

create function app_user_access() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
begin
  -- Admins never wait, or a new installation could lock everybody out.
  if new.is_admin and new.waiting_since is not null then
    new.waiting_since := null;
    new.disabled_at := null;
  end if;
  -- The older version switches somebody on without knowing that they wait.
  if new.disabled_at is null then new.waiting_since := null; end if;

  -- The payload is that of package push. Each admin's own tenant sends it.
  if new.waiting_since is not null and new.announced_at is null then
    insert into jobs (kind, tenant_id, payload, dedupe_key)
      select 'push.send', t.id, jsonb_build_object('text', 'account_waiting', 'user', a.id, 'href', '/settings/admin', 'tag', 'account_waiting'),
        a.id || ' account_waiting ' || new.id
      from users a join tenants t on t.user_id = a.id where a.is_admin and a.disabled_at is null
    on conflict (tenant_id, kind, dedupe_key) where state = 'queued' and dedupe_key is not null do nothing;
    new.announced_at := now();
  end if;
  -- Open pages: the admins' lists, and the end of what the person has open.
  if new.waiting_since is distinct from (case when tg_op = 'UPDATE' then old.waiting_since end) then
    insert into events (type, user_id) select 'membership', a.id from users a where a.is_admin and a.disabled_at is null and a.id <> new.id;
  end if;
  if tg_op = 'UPDATE' and (new.disabled_at is null) <> (old.disabled_at is null) then
    insert into events (type, user_id) values ('membership', new.id);
  end if;
  return new;
end $$;
create trigger user_access before insert or update of is_admin, disabled_at, waiting_since on users
  for each row execute function app_user_access();

-- How many wait, for admins only. They cannot read users of others otherwise.
create function app_accounts_waiting() returns integer
language sql stable security definer set search_path = public, pg_temp as $$
  select count(*)::integer from users where waiting_since is not null
    and exists (select 1 from users me where me.id = app_user() and me.is_admin and me.disabled_at is null)
$$;

revoke all on function app_tenant_asleep(uuid), app_user_access(), app_accounts_waiting() from public;
alter function app_tenant_asleep(uuid) owner to aktenfuchs_internal;
alter function app_user_access() owner to aktenfuchs_internal;
alter function app_accounts_waiting() owner to aktenfuchs_internal;
grant execute on function app_tenant_asleep(uuid) to aktenfuchs_ingress;
grant execute on function app_accounts_waiting() to aktenfuchs_app;
