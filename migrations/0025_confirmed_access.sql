-- What a group of the sign-on service gives counts only for a time after the
-- last login, because aktenfuchs sees the groups only then. Otherwise somebody
-- who has left the group could go on with API tokens and connected apps, which
-- never log in.
--
-- A time that has passed is not the same as disabled_at: nothing is switched off
-- or forgotten for good, mailboxes and printers go on, and the next login brings
-- everything back. Null: no limit. Package auth sets both.

-- As in 0021: nobody waits long behind the lock on users.
do $$
declare old_timeout text := current_setting('lock_timeout');
begin
  for attempt in 1..60 loop
    begin
      perform set_config('lock_timeout', '1s', true);
      alter table users
        add column access_until   timestamptz, -- sessions, tokens, calendars, connected apps
        add column ai_until       timestamptz, -- AI at the cost of the installation
        add column sign_in_warned timestamptz; -- the person has been told, once per login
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

-- Whether what somebody set up has to rest, such as a webhook. The next login
-- wakes it up.
create function app_access_rests(p_user uuid) returns boolean
language sql stable security definer set search_path = public, pg_temp as $$
  select exists (select 1 from users u where u.id = p_user and not u.is_admin and u.access_until <= now())
$$;

-- As in 0020, but the permission also needs a login that is recent enough.
create function app_ai_current(u users) returns boolean
language sql stable set search_path = public, pg_temp as $$
  select u.ai_allowed and (u.is_admin or coalesce(least(u.access_until, u.ai_until) > now(), true))
$$;

create or replace function app_ai_payer(p_tenant uuid) returns uuid
language sql stable security definer set search_path = public, pg_temp as $$
  select coalesce(t.user_id, (select m.user_id from memberships m join users u on u.id = m.user_id
      where m.tenant_id = t.id and m.role = 'admin' and m.state = 'active'
      order by u.disabled_at is not null, not app_ai_current(u), m.created_at, u.id limit 1))
  from tenants t where t.id = p_tenant
$$;

-- Only the permission changes in app_ai_state. The rest of it belongs to
-- migrations 0020 and 0022, so it is not repeated here.
do $$
declare
  old constant text := 'select u.ai_allowed from users u where u.id = p_payer';
  def text := pg_get_functiondef('app_ai_state(uuid)'::regprocedure);
begin
  if position(old in def) = 0 then
    raise exception 'app_ai_state is not the expected one';
  end if;
  execute replace(def, old, 'select app_ai_current(u) from users u where u.id = p_payer');
end $$;

-- Messages name documents, so they rest as well.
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
  where app_user() is null and exists (
    select 1 from memberships m where m.user_id = u.id
      and ((m.tenant_id = p_tenant and m.state = 'active' and m.tenant_id in (select id from near))
        or (m.user_id = p_user and (m.tenant_id in (select id from near) and m.state = 'active'
                                    or m.tenant_id in (select id from mine) and m.state = 'pending'))))
$$;

revoke all on function app_access_rests(uuid), app_ai_current(users) from public;
alter function app_access_rests(uuid) owner to aktenfuchs_internal;
alter function app_ai_current(users) owner to aktenfuchs_internal;
grant execute on function app_access_rests(uuid) to aktenfuchs_app;
