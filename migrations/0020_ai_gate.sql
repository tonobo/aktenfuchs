-- May this request to an AI go out, and who pays for it? One decision for the
-- permission and the caps, made by app_ai_reserve before every request.
--
-- Who pays: a chat and a search the person who asks; a document whoever its
-- tenant belongs to, see app_ai_payer. Amounts are estimates in EUR from the
-- price lists. The month is that of the time zone of the server, which every
-- transaction sets.
--
-- The caps are neither readable nor writable for aktenfuchs_app. The functions
-- check who asks.

set local lock_timeout = '5s';

-- No default on purpose: the trigger fills in what the instance has set, also
-- for the older version of the program, which does not know the column.
alter table users add column ai_allowed boolean;
update users set ai_allowed = true;
alter table users alter column ai_allowed set not null;

create table ai_settings (
  id                boolean primary key default true check (id), -- one row
  new_users_allowed boolean not null default false,
  user_cap          numeric check (user_cap >= 0), -- EUR a month for everybody, null: none
  total_cap         numeric check (total_cap >= 0) -- EUR a month for the installation, null: none
);
insert into ai_settings default values;

-- For whom something else applies than user_cap. A null cap means none at all.
create table ai_user_caps (
  user_id uuid primary key references users on delete cascade,
  cap     numeric check (cap >= 0)
);

-- Requests on their way, with the most they can cost. A row that is not taken
-- away, because the server stopped, ends by itself.
create table ai_reservations (
  id            uuid primary key default uuidv7(),
  payer_id      uuid,
  purpose       text not null,
  eur           numeric not null,
  answer_id     uuid,                           -- requests that belong to one answer of a chat
  crossed_user  boolean not null default false, -- this answer has reached the cap, so it may end
  crossed_total boolean not null default false,
  expires_at    timestamptz not null
);

select app_protect('ai_settings');
select app_protect('ai_user_caps');
select app_protect('ai_reservations');

alter table ai_usage
  add column payer_id uuid,                          -- null: nobody could be found
  add column purpose  text not null default 'document' check (purpose in ('chat', 'document', 'search')),
  add column cost_eur numeric not null default 0,    -- converted when it was booked
  add column priced   boolean not null default true; -- false: the price is a guess

-- Documents that wait for the permission or for room below the cap.
alter table document_ingest
  add column waits_since timestamptz,
  add column waits_for   text check (waits_for in ('not_allowed', 'cap', 'cap_total')),
  add column local_pages integer[] not null default '{}'; -- read here meanwhile, the provider reads them later
create index document_ingest_waits on document_ingest (waits_since) where waits_since is not null;

create function app_ai_new_user() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
begin
  if new.ai_allowed is null then
    new.ai_allowed := new.is_admin or (select new_users_allowed from ai_settings);
  end if;
  return new;
end $$;
create trigger ai_new_user before insert on users for each row execute function app_ai_new_user();

-- Who pays for the documents of a tenant: the person it belongs to. For a child
-- without a login and for a business that is their first admin, better one who
-- may use AI. A virtual tenant has no documents.
create function app_ai_payer(p_tenant uuid) returns uuid
language sql stable security definer set search_path = public, pg_temp as $$
  select coalesce(t.user_id, (select m.user_id from memberships m join users u on u.id = m.user_id
      where m.tenant_id = t.id and m.role = 'admin' and m.state = 'active'
      order by u.disabled_at is not null, not u.ai_allowed, m.created_at, u.id limit 1))
  from tenants t where t.id = p_tenant
$$;

update ai_usage a set
  purpose = case when operation = 'chat' then 'chat' when operation = 'embed' and user_id is not null then 'search' else 'document' end,
  -- 0.9 is the default of AKTENFUCHS_EUR_PER_USD.
  cost_eur = case when currency = 'USD' then cost * 0.9 else cost end,
  payer_id = case when operation in ('chat', 'embed') and user_id is not null then user_id else app_ai_payer(tenant_id) end;
create index ai_usage_month on ai_usage (at) include (payer_id, purpose, cost_eur);

-- Everything that decides. If nobody could be found, only the cap of the
-- installation counts.
create function app_ai_state(p_payer uuid) returns table (allowed boolean, cap numeric, spent numeric, held numeric,
  total_cap numeric, total_spent numeric, total_held numeric)
language sql stable security definer set search_path = public, pg_temp as $$
  select coalesce((select u.ai_allowed from users u where u.id = p_payer), true),
    case when p_payer is null then null when c.user_id is not null then c.cap else s.user_cap end,
    coalesce(m.own, 0), coalesce(r.own, 0), s.total_cap, coalesce(m.whole, 0), coalesce(r.whole, 0)
  from ai_settings s left join ai_user_caps c on c.user_id = p_payer
  cross join (select sum(u.cost_eur) filter (where u.payer_id = p_payer) as own, sum(u.cost_eur) as whole
    from ai_usage u where u.at >= date_trunc('month', now())) m
  cross join (select sum(x.eur) filter (where x.payer_id = p_payer) as own, sum(x.eur) as whole
    from ai_reservations x where x.expires_at > clock_timestamp()) r
$$;

-- Why nothing may go out, or null.
create function app_ai_refusal(p_payer uuid) returns text
language sql stable security definer set search_path = public, pg_temp as $$
  select case when not s.allowed then 'not_allowed' when s.spent >= s.cap then 'cap' when s.total_spent >= s.total_cap then 'cap_total' end
  from app_ai_state(p_payer) s
$$;

-- Takes what a request can cost at most, or says why it may not go out. "busy":
-- there is room, but others that are on their way may need it. So a cap is
-- passed by the one request that reaches it, and by the rest of the answer it
-- belongs to.
create function app_ai_reserve(p_tenant uuid, p_purpose text, p_eur numeric, p_answer uuid, p_seconds integer, out reservation uuid, out refused text)
language plpgsql security definer set search_path = public, pg_temp as $$
declare
  who uuid := app_user();
  s record;
  mine record;
  may_user boolean := false;
  may_total boolean := false;
begin
  if p_purpose = 'document' and p_tenant is not null then
    if not coalesce(p_tenant = any (app_read_tenants()), false) then
      raise exception 'not a tenant of the caller' using errcode = 'insufficient_privilege';
    end if;
    who := app_ai_payer(p_tenant);
  elsif who is null then
    raise exception 'nobody asks' using errcode = 'insufficient_privilege';
  end if;
  -- The vector of a search costs next to nothing and must not wait.
  if p_purpose <> 'search' then
    perform pg_advisory_xact_lock(hashtextextended('aktenfuchs.ai', 0));
  end if;
  select * into s from app_ai_state(who);
  if not s.allowed then
    refused := 'not_allowed';
    return;
  end if;
  if p_answer is not null then
    select coalesce(bool_or(r.crossed_user), false) as u, coalesce(bool_or(r.crossed_total), false) as t into mine
      from ai_reservations r where r.answer_id = p_answer and r.payer_id = who and r.expires_at > clock_timestamp();
    may_user := mine.u;
    may_total := mine.t;
  end if;
  if s.spent >= s.cap and not may_user then
    refused := 'cap';
  elsif s.total_spent >= s.total_cap and not may_total then
    refused := 'cap_total';
  elsif p_purpose <> 'search' and (s.spent + s.held >= s.cap and not may_user or s.total_spent + s.total_held >= s.total_cap and not may_total) then
    refused := 'busy';
  end if;
  if refused is not null then return; end if;
  delete from ai_reservations r where r.expires_at < clock_timestamp();
  insert into ai_reservations (payer_id, purpose, eur, answer_id, expires_at)
    values (who, p_purpose, p_eur, p_answer, clock_timestamp() + make_interval(secs => p_seconds)) returning id into reservation;
end $$;

-- Books what a request has really cost and gives its reservation back.
create function app_ai_settle(p_reservation uuid, p_tenant uuid, p_document uuid, p_purpose text, p_provider text, p_model text, p_operation text,
  p_in bigint, p_cached bigint, p_out bigint, p_pages integer, p_cost numeric, p_currency text, p_eur numeric, p_priced boolean) returns void
language plpgsql security definer set search_path = public, pg_temp as $$
declare
  r ai_reservations;
  who uuid := app_user();
  s record;
begin
  perform pg_advisory_xact_lock(hashtextextended('aktenfuchs.ai', 0));
  delete from ai_reservations x where x.id = p_reservation returning * into r;
  if p_purpose = 'document' and p_tenant is not null then
    if not coalesce(p_tenant = any (app_read_tenants()), false) then
      raise exception 'not a tenant of the caller' using errcode = 'insufficient_privilege';
    end if;
    -- Decided when it went out. The reservation is gone if that took too long.
    who := case when r.id is not null then r.payer_id else app_ai_payer(p_tenant) end;
  end if;
  select * into s from app_ai_state(who);
  insert into ai_usage (tenant_id, document_id, user_id, provider, model, operation, tokens_in, tokens_cached, tokens_out, pages, cost, currency,
      payer_id, purpose, cost_eur, priced)
    values (coalesce(p_tenant, (select t.id from tenants t where t.user_id = app_user())), p_document, app_user(), p_provider, p_model, p_operation,
      p_in, p_cached, p_out, p_pages, p_cost, p_currency, who, p_purpose, p_eur, p_priced);
  if r.answer_id is not null and (s.spent < s.cap and s.spent + p_eur >= s.cap or s.total_spent < s.total_cap and s.total_spent + p_eur >= s.total_cap) then
    insert into ai_reservations (payer_id, purpose, eur, answer_id, crossed_user, crossed_total, expires_at)
      values (who, p_purpose, 0, r.answer_id, coalesce(s.spent + p_eur >= s.cap, false), coalesce(s.total_spent + p_eur >= s.total_cap, false),
        clock_timestamp() + interval '1 hour');
  end if;
end $$;

-- Nothing was sent, or nothing came back that costs something.
create function app_ai_release(p_reservation uuid) returns void
language sql security definer set search_path = public, pg_temp as $$
  delete from ai_reservations where id = p_reservation
$$;

-- Why the documents of a tenant could not go on now, or null.
create function app_ai_tenant_refusal(p_tenant uuid) returns text
language sql stable security definer set search_path = public, pg_temp as $$
  select app_ai_refusal(app_ai_payer(p_tenant)) where p_tenant = any (app_read_tenants())
$$;

create function app_ai_is_admin() returns boolean
language sql stable security definer set search_path = public, pg_temp as $$
  select exists (select 1 from users where id = app_user() and is_admin and disabled_at is null)
$$;

-- What the caller sees about themselves, and who could change it.
create function app_ai_mine() returns table (allowed boolean, cap numeric, chat numeric, document numeric, search numeric, refusal text,
  waiting bigint, pays_for text[], admins text[], priced boolean, dollars boolean, month date, resumes date)
language sql stable security definer set search_path = public, pg_temp as $$
  select s.allowed, s.cap, m.chat, m.document, m.search, app_ai_refusal(app_user()),
    (select count(*) from document_ingest i join documents d on d.id = i.document_id
      where i.waits_since is not null and d.status <> 'trashed' and app_ai_payer(d.tenant_id) = app_user()),
    array(select t.name from tenants t join memberships x on x.tenant_id = t.id and x.user_id = app_user() and x.role = 'admin' and x.state = 'active'
      where t.kind <> 'virtual' and app_ai_payer(t.id) = app_user() order by t.user_id is null, lower(t.name)),
    array(select u.name from users u where u.is_admin and u.disabled_at is null order by u.created_at, u.id limit 3),
    m.priced, m.dollars, date_trunc('month', now())::date, (date_trunc('month', now()) + interval '1 month')::date
  from app_ai_state(app_user()) s cross join (
    select coalesce(sum(a.cost_eur) filter (where a.purpose = 'chat'), 0) as chat, coalesce(sum(a.cost_eur) filter (where a.purpose = 'document'), 0) as document,
      coalesce(sum(a.cost_eur) filter (where a.purpose = 'search'), 0) as search, coalesce(bool_and(a.priced), true) as priced,
      coalesce(bool_or(a.currency <> 'EUR'), false) as dollars
    from ai_usage a where a.at >= date_trunc('month', now()) and a.payer_id = app_user()) m
  where app_user() is not null
$$;

-- One row for each person and, if there is something, one without a person for
-- what could not be assigned. Amounts only, and only for admins.
create function app_ai_costs() returns table (user_id uuid, name text, disabled boolean, allowed boolean, by_issuer boolean, cap_mode text, own_cap numeric, cap numeric,
  chat numeric, document numeric, search numeric, waiting bigint)
language sql stable security definer set search_path = public, pg_temp as $$
  with spent as (
    select a.payer_id, sum(a.cost_eur) filter (where a.purpose = 'chat') as chat, sum(a.cost_eur) filter (where a.purpose = 'document') as document,
      sum(a.cost_eur) filter (where a.purpose = 'search') as search
    from ai_usage a where a.at >= date_trunc('month', now()) group by 1),
  parked as (
    select app_ai_payer(w.tenant_id) as payer_id, sum(w.n)::bigint as n
    from (select d.tenant_id, count(*) as n from document_ingest i join documents d on d.id = i.document_id
      where i.waits_since is not null and d.status <> 'trashed' group by 1) w group by 1),
  payers as (
    select u.id from users u union select s.payer_id from spent s union select p.payer_id from parked p)
  select u.id, u.name, coalesce(u.disabled_at is not null, false), coalesce(u.ai_allowed, true),
    exists (select 1 from user_identities y where y.user_id = u.id), -- signs in with OIDC
    case when c.user_id is null then 'default' when c.cap is null then 'none' else 'own' end, c.cap,
    case when u.id is null then null when c.user_id is null then g.user_cap else c.cap end,
    coalesce(sum(s.chat), 0), coalesce(sum(s.document), 0), coalesce(sum(s.search), 0), coalesce(sum(p.n), 0)::bigint
  from payers x cross join ai_settings g left join users u on u.id = x.id left join ai_user_caps c on c.user_id = u.id
    left join spent s on s.payer_id is not distinct from x.id left join parked p on p.payer_id is not distinct from x.id
  where app_ai_is_admin()
  group by u.id, u.name, u.disabled_at, u.ai_allowed, c.user_id, c.cap, g.user_cap -- deleted people and nobody are one row
  order by u.id is null, coalesce(sum(s.chat), 0) + coalesce(sum(s.document), 0) + coalesce(sum(s.search), 0) desc, lower(u.name), u.id
$$;

create function app_ai_limits() returns table (new_users_allowed boolean, user_cap numeric, total_cap numeric, dollars boolean, month date, resumes date)
language sql stable security definer set search_path = public, pg_temp as $$
  select s.new_users_allowed, s.user_cap, s.total_cap,
    exists (select 1 from ai_usage a where a.at >= date_trunc('month', now()) and a.currency <> 'EUR'),
    date_trunc('month', now())::date, (date_trunc('month', now()) + interval '1 month')::date
  from ai_settings s where app_ai_is_admin()
$$;

-- Models of this month whose price is a guess.
create function app_ai_unpriced() returns table (provider text, model text, eur numeric)
language sql stable security definer set search_path = public, pg_temp as $$
  select a.provider, a.model, sum(a.cost_eur) from ai_usage a
  where a.at >= date_trunc('month', now()) and not a.priced and app_ai_is_admin() group by 1, 2 order by 3 desc, 2
$$;

-- p has only what changes: newUsersAllowed, userCap, totalCap.
create function app_ai_set_limits(p jsonb) returns void
language plpgsql security definer set search_path = public, pg_temp as $$
begin
  if not app_ai_is_admin() then raise exception 'only for administrators' using errcode = 'insufficient_privilege'; end if;
  update ai_settings set
    new_users_allowed = case when p ? 'newUsersAllowed' then (p ->> 'newUsersAllowed')::boolean else new_users_allowed end,
    user_cap = case when p ? 'userCap' then (p ->> 'userCap')::numeric else user_cap end,
    total_cap = case when p ? 'totalCap' then (p ->> 'totalCap')::numeric else total_cap end;
end $$;

-- p has only what changes: allowed, capMode (default, none, own) with cap.
-- False: there is no such person.
create function app_ai_set_user(p_user uuid, p jsonb) returns boolean
language plpgsql security definer set search_path = public, pg_temp as $$
begin
  if not app_ai_is_admin() then raise exception 'only for administrators' using errcode = 'insufficient_privilege'; end if;
  perform 1 from users where id = p_user for update;
  if not found then return false; end if;
  if p ? 'allowed' then update users set ai_allowed = (p ->> 'allowed')::boolean where id = p_user; end if;
  if p ->> 'capMode' = 'default' then
    delete from ai_user_caps where user_id = p_user;
  elsif p ? 'capMode' then
    insert into ai_user_caps (user_id, cap) values (p_user, case when p ->> 'capMode' = 'own' then (p ->> 'cap')::numeric end)
      on conflict (user_id) do update set cap = excluded.cap;
  end if;
  return true;
end $$;

-- For the metrics. Null: the installation.
create view metrics_ai_caps as
  select u.id as user_id, coalesce(m.eur, 0)::float8 as cost_eur, (case when c.user_id is null then s.user_cap else c.cap end)::float8 as cap_eur
  from users u cross join ai_settings s left join ai_user_caps c on c.user_id = u.id
    left join (select payer_id, sum(cost_eur) as eur from ai_usage where at >= date_trunc('month', now()) group by 1) m on m.payer_id = u.id
  union all
  select null, coalesce((select sum(cost_eur) from ai_usage where at >= date_trunc('month', now())), 0)::float8, total_cap::float8 from ai_settings;
create view metrics_ai_cap_state as
  select coalesce((select sum(cost_eur) from ai_usage where at >= date_trunc('month', now()) and payer_id is null), 0)::float8 as unassigned_eur,
    coalesce((select sum(eur) from ai_reservations where expires_at > now()), 0)::float8 as reserved_eur,
    (select count(*) from document_ingest i join documents d on d.id = i.document_id
      where i.waits_since is not null and d.status <> 'trashed') as waiting_documents;
alter view metrics_ai_caps owner to aktenfuchs_internal;
alter view metrics_ai_cap_state owner to aktenfuchs_internal;
grant select on metrics_ai_caps, metrics_ai_cap_state to aktenfuchs_metrics;

do $$
declare f regprocedure;
begin
  for f in select oid from pg_proc where pronamespace = 'public'::regnamespace and proname like 'app\_ai\_%' loop
    execute format('revoke all on function %s from public', f);
    execute format('alter function %s owner to aktenfuchs_internal', f);
  end loop;
end $$;
grant execute on function app_ai_reserve(uuid, text, numeric, uuid, integer),
  app_ai_settle(uuid, uuid, uuid, text, text, text, text, bigint, bigint, bigint, integer, numeric, text, numeric, boolean),
  app_ai_release(uuid), app_ai_tenant_refusal(uuid), app_ai_mine(), app_ai_costs(), app_ai_limits(), app_ai_unpriced(),
  app_ai_set_limits(jsonb), app_ai_set_user(uuid, jsonb) to aktenfuchs_app;
