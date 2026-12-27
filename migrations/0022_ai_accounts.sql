-- People can bring their own AI: an account at a provider with their own key,
-- for their own archive and for those of children and businesses they manage.
--
-- Where something goes is decided by app_ai_route for every request: documents
-- to the provider of the tenant they belong to, a question and a search to the
-- one of the person who asks. A tenant with an account never falls back to the
-- installation: if the account is gone, or its owner no longer manages the
-- tenant, its documents wait.
--
-- With an own account neither the permission nor the caps of the installation
-- count, and its cost is not in the sums of the installation. It can have a cap
-- of its own.

set local lock_timeout = '5s';

create table ai_accounts (
  id            uuid primary key default uuidv7(),
  user_id       uuid not null unique references users on delete cascade, -- pays, and nobody else may change it
  kind          text not null check (kind in ('hetzner', 'other')),
  base_url      text not null default '',       -- only of other; that of Hetzner is configured
  secret        bytea not null,                 -- sealed by the program: the key, and the one for scans
  has_scan_key  boolean not null default false,
  model_chat    text not null default '',       -- empty: the configured one
  model_extract text not null default '',
  model_embed   text not null default '',       -- of other: empty if it has not the one of the installation
  traits        jsonb not null default '{}',    -- what a test found out about the provider
  cap           numeric check (cap >= 0),       -- EUR a month, null: none
  problem       text check (problem in ('key', 'budget', 'model', 'unreachable', 'answer')),
  problem_at    timestamptz,
  created_at    timestamptz not null default now(),
  check (kind = 'hetzner' or base_url <> '' and model_chat <> '' and model_extract <> '')
);

-- own without an account: it was taken away, so documents wait until an admin
-- of the tenant decides. others: documents that are shared may also go to the
-- own AI of those who can see them.
create table ai_tenants (
  tenant_id  uuid primary key references tenants on delete cascade,
  own        boolean not null default false,
  account_id uuid references ai_accounts on delete set null,
  others     boolean not null default false,
  check (own or account_id is null)
);
create index ai_tenants_account on ai_tenants (account_id);

select app_protect('ai_accounts');
select app_protect('ai_tenants');

alter table ai_settings add column own_allowed boolean not null default true;
alter table ai_usage add column account_id uuid; -- of whoever has paid directly; stays when the account is gone
alter table ai_reservations add column account_id uuid;
drop index ai_usage_month;
create index ai_usage_month on ai_usage (at) include (payer_id, purpose, cost_eur, account_id);
alter table document_ingest drop constraint document_ingest_waits_for_check,
  add constraint document_ingest_waits_for_check check (waits_for in ('not_allowed', 'cap', 'cap_total', 'own_cap', 'own_stopped', 'own_off'));

create function app_ai_is_own(p_tenant uuid) returns boolean
language sql stable security definer set search_path = public, pg_temp as $$
  select coalesce((select t.own from ai_tenants t where t.tenant_id = p_tenant), false)
$$;

-- The account of a tenant if it may be used: its owner is active and the tenant
-- is theirs or managed by them.
create function app_ai_account(p_tenant uuid) returns uuid
language sql stable security definer set search_path = public, pg_temp as $$
  select a.id from ai_tenants x join ai_accounts a on a.id = x.account_id join users u on u.id = a.user_id and u.disabled_at is null
    join tenants t on t.id = x.tenant_id
  where x.tenant_id = p_tenant and x.own and (t.user_id = a.user_id or t.user_id is null and exists (select 1 from memberships m
    where m.tenant_id = t.id and m.user_id = a.user_id and m.role = 'admin' and m.state = 'active'))
$$;

-- The tenant that decides about a request. Checks that the caller may ask.
create function app_ai_decider(p_tenant uuid, p_purpose text) returns uuid
language plpgsql stable security definer set search_path = public, pg_temp as $$
begin
  if p_purpose = 'document' and p_tenant is not null then
    if not coalesce(p_tenant = any (app_read_tenants()), false) then
      raise exception 'not a tenant of the caller' using errcode = 'insufficient_privilege';
    end if;
    return p_tenant;
  end if;
  if app_user() is null then raise exception 'nobody asks' using errcode = 'insufficient_privilege'; end if;
  return (select t.id from tenants t where t.user_id = app_user());
end $$;

-- How the provider of a request is reached. No account: that of the
-- installation, or none at all if own is true.
create function app_ai_route(p_tenant uuid, p_purpose text) returns table (own boolean, account uuid, kind text, base_url text, secret bytea,
  has_scan_key boolean, model_chat text, model_extract text, model_embed text, traits jsonb, problem text)
language sql stable security definer set search_path = public, pg_temp as $$
  select app_ai_is_own(d.id), a.id, a.kind, a.base_url, a.secret, a.has_scan_key, a.model_chat, a.model_extract, a.model_embed, a.traits, a.problem
  from (select app_ai_decider(p_tenant, p_purpose) as id offset 0) d left join ai_accounts a on a.id = app_ai_account(d.id)
$$;

-- Why nothing may go out to the own provider of a tenant, or null.
create function app_ai_own_refusal(p_tenant uuid) returns text
language sql stable security definer set search_path = public, pg_temp as $$
  select case when not s.own_allowed then 'own_off' when a.id is null then 'own_stopped'
    when a.cap <= (select coalesce(sum(u.cost_eur), 0) from ai_usage u where u.at >= date_trunc('month', now()) and u.account_id = a.id) then 'own_cap' end
  from ai_settings s left join ai_accounts a on a.id = app_ai_account(p_tenant)
$$;

-- Tenants whose documents must not go to an account (null: the installation)
-- when the caller asks something. Allowed are those that use it themselves,
-- those whose admins allow the AI of others, and those the caller manages, as
-- long as they have no AI of their own.
create function app_ai_closed(p_account uuid) returns uuid[]
language sql stable security definer set search_path = public, pg_temp as $$
  select coalesce(array_agg(t.id), '{}') from tenants t left join ai_tenants x on x.tenant_id = t.id
  where not coalesce(x.others, false) and case when coalesce(x.own, false) then p_account is null or app_ai_account(t.id) is distinct from p_account
    else p_account is not null and not coalesce(t.id = any (app_admin_tenants()), false) end
$$;

-- The same for the AI that answers the caller.
create function app_ai_closed_to_me() returns uuid[]
language sql stable security definer set search_path = public, pg_temp as $$
  select app_ai_closed((select app_ai_account(t.id) from tenants t where t.user_id = app_user()))
$$;

-- What the documents of a tenant can have. embeds: search by meaning too.
create function app_ai_tenant_has(p_tenant uuid) returns table (own boolean, embeds boolean)
language sql stable security definer set search_path = public, pg_temp as $$
  select app_ai_is_own(p_tenant), exists (select 1 from ai_accounts a where a.id = app_ai_account(p_tenant) and (a.kind = 'hetzner' or a.model_embed <> ''))
  where p_tenant = any (app_read_tenants())
$$;

create function app_ai_has_own() returns boolean
language sql stable security definer set search_path = public, pg_temp as $$
  select coalesce((select app_ai_is_own(t.id) from tenants t where t.user_id = app_user()), false)
$$;

create or replace function app_ai_tenant_refusal(p_tenant uuid) returns text
language sql stable security definer set search_path = public, pg_temp as $$
  select case when app_ai_is_own(p_tenant) then app_ai_own_refusal(p_tenant) else app_ai_refusal(app_ai_payer(p_tenant)) end
  where p_tenant = any (app_read_tenants())
$$;

-- As in 0020. p_account is what the request was made for: if that has changed
-- meanwhile, the answer is "changed" and nothing goes out.
drop function app_ai_reserve(uuid, text, numeric, uuid, integer);
create function app_ai_reserve(p_tenant uuid, p_purpose text, p_eur numeric, p_answer uuid, p_seconds integer, p_account uuid,
  out reservation uuid, out refused text)
language plpgsql security definer set search_path = public, pg_temp as $$
declare
  decider uuid := app_ai_decider(p_tenant, p_purpose);
  who uuid := app_user();
  s record;
  mine record;
  may_user boolean := false;
  may_total boolean := false;
begin
  -- The vector of a search costs next to nothing and must not wait.
  if p_purpose <> 'search' then
    perform pg_advisory_xact_lock(hashtextextended('aktenfuchs.ai', 0));
  end if;
  if app_ai_is_own(decider) then
    refused := app_ai_own_refusal(decider);
    if refused in ('own_off', 'own_stopped') then return; end if;
    refused := null; -- the cap is looked at below, an answer may end
    if app_ai_account(decider) is distinct from p_account then
      refused := 'changed';
      return;
    end if;
    select true as allowed, a.user_id, a.cap,
        (select coalesce(sum(u.cost_eur), 0) from ai_usage u where u.at >= date_trunc('month', now()) and u.account_id = a.id) as spent,
        (select coalesce(sum(x.eur), 0) from ai_reservations x where x.expires_at > clock_timestamp() and x.account_id = a.id) as held,
        null::numeric as total_cap, 0::numeric as total_spent, 0::numeric as total_held
      into s from ai_accounts a where a.id = p_account;
    who := s.user_id;
  else
    if p_account is not null then
      refused := 'changed';
      return;
    end if;
    if p_purpose = 'document' and p_tenant is not null then who := app_ai_payer(p_tenant); end if;
    select * into s from app_ai_state(who);
  end if;
  if not s.allowed then
    refused := 'not_allowed';
    return;
  end if;
  if p_answer is not null then
    select coalesce(bool_or(r.crossed_user), false) as u, coalesce(bool_or(r.crossed_total), false) as t into mine
      from ai_reservations r where r.answer_id = p_answer and r.payer_id = who and r.account_id is not distinct from p_account and r.expires_at > clock_timestamp();
    may_user := mine.u;
    may_total := mine.t;
  end if;
  if s.spent >= s.cap and not may_user then
    refused := case when p_account is null then 'cap' else 'own_cap' end;
  elsif s.total_spent >= s.total_cap and not may_total then
    refused := 'cap_total';
  elsif p_purpose <> 'search' and (s.spent + s.held >= s.cap and not may_user or s.total_spent + s.total_held >= s.total_cap and not may_total) then
    refused := 'busy';
  end if;
  if refused is not null then return; end if;
  delete from ai_reservations r where r.expires_at < clock_timestamp();
  insert into ai_reservations (payer_id, purpose, eur, answer_id, expires_at, account_id)
    values (who, p_purpose, p_eur, p_answer, clock_timestamp() + make_interval(secs => p_seconds), p_account) returning id into reservation;
end $$;

drop function app_ai_settle(uuid, uuid, uuid, text, text, text, text, bigint, bigint, bigint, integer, numeric, text, numeric, boolean);
create function app_ai_settle(p_reservation uuid, p_tenant uuid, p_document uuid, p_purpose text, p_provider text, p_model text, p_operation text,
  p_in bigint, p_cached bigint, p_out bigint, p_pages integer, p_cost numeric, p_currency text, p_eur numeric, p_priced boolean, p_account uuid) returns void
language plpgsql security definer set search_path = public, pg_temp as $$
declare
  r ai_reservations;
  who uuid := app_user();
  s record;
begin
  perform pg_advisory_xact_lock(hashtextextended('aktenfuchs.ai', 0));
  delete from ai_reservations x where x.id = p_reservation returning * into r;
  if p_purpose = 'document' and p_tenant is not null and not coalesce(p_tenant = any (app_read_tenants()), false) then
    raise exception 'not a tenant of the caller' using errcode = 'insufficient_privilege';
  end if;
  -- Decided when it went out. The reservation is gone if that took too long.
  if r.id is not null then
    who := r.payer_id;
  elsif p_account is not null then
    who := (select a.user_id from ai_accounts a where a.id = p_account);
  elsif p_purpose = 'document' and p_tenant is not null then
    who := app_ai_payer(p_tenant);
  end if;
  if p_account is null then
    select x.cap, x.spent, x.total_cap, x.total_spent into s from app_ai_state(who) x;
  else
    select (select a.cap from ai_accounts a where a.id = p_account) as cap, null::numeric as total_cap, 0::numeric as total_spent,
        (select coalesce(sum(u.cost_eur), 0) from ai_usage u where u.at >= date_trunc('month', now()) and u.account_id = p_account) as spent into s;
  end if;
  insert into ai_usage (tenant_id, document_id, user_id, provider, model, operation, tokens_in, tokens_cached, tokens_out, pages, cost, currency,
      payer_id, purpose, cost_eur, priced, account_id)
    values (coalesce(p_tenant, (select t.id from tenants t where t.user_id = app_user())), p_document, app_user(), p_provider, p_model, p_operation,
      p_in, p_cached, p_out, p_pages, p_cost, p_currency, who, p_purpose, p_eur, p_priced, p_account);
  if r.answer_id is not null and (s.spent < s.cap and s.spent + p_eur >= s.cap or s.total_spent < s.total_cap and s.total_spent + p_eur >= s.total_cap) then
    insert into ai_reservations (payer_id, purpose, eur, answer_id, crossed_user, crossed_total, expires_at, account_id)
      values (who, p_purpose, 0, r.answer_id, coalesce(s.spent + p_eur >= s.cap, false), coalesce(s.total_spent + p_eur >= s.total_cap, false),
        clock_timestamp() + interval '1 hour', p_account);
  end if;
end $$;

-- Notes that the provider of an account does not work, or with null that it
-- does. Only for requests of the caller.
create function app_ai_note(p_tenant uuid, p_purpose text, p_account uuid, p_problem text) returns void
language sql security definer set search_path = public, pg_temp as $$
  update ai_accounts a set problem = p_problem, problem_at = case when p_problem is not null then now() end
  where a.id = p_account and app_ai_account(app_ai_decider(p_tenant, p_purpose)) = a.id and a.problem is distinct from p_problem
$$;

-- What the caller has set up, without the keys.
create function app_ai_own_mine() returns table (kind text, base_url text, has_scan_key boolean, model_chat text, model_extract text, model_embed text, traits jsonb,
  cap numeric, problem text, problem_at timestamptz, refusal text, chat numeric, document numeric, search numeric, priced boolean, dollars boolean, waiting bigint)
language sql stable security definer set search_path = public, pg_temp as $$
  select a.kind, a.base_url, a.has_scan_key, a.model_chat, a.model_extract, a.model_embed, a.traits, a.cap, a.problem, a.problem_at,
    app_ai_own_refusal((select t.id from tenants t where t.user_id = app_user())), m.chat, m.document, m.search, m.priced, m.dollars,
    (select count(*) from document_ingest i join documents d on d.id = i.document_id join ai_tenants x on x.tenant_id = d.tenant_id and x.account_id = a.id
      where i.waits_since is not null and d.status <> 'trashed')
  from ai_accounts a cross join lateral (
    select coalesce(sum(u.cost_eur) filter (where u.purpose = 'chat'), 0) as chat, coalesce(sum(u.cost_eur) filter (where u.purpose = 'document'), 0) as document,
      coalesce(sum(u.cost_eur) filter (where u.purpose = 'search'), 0) as search, coalesce(bool_and(u.priced), true) as priced, coalesce(bool_or(u.currency <> 'EUR'), false) as dollars
    from ai_usage u where u.at >= date_trunc('month', now()) and u.account_id = a.id) m
  where a.user_id = app_user()
$$;

-- The sealed keys, for the one who has entered them.
create function app_ai_own_secret() returns bytea
language sql stable security definer set search_path = public, pg_temp as $$ select secret from ai_accounts where user_id = app_user() $$;

-- The tenants the caller manages and where their documents go: installation,
-- mine, other (the account of another admin) or stopped.
create function app_ai_my_tenants() returns table (id uuid, name text, person boolean, goes text, owner text, others boolean)
language sql stable security definer set search_path = public, pg_temp as $$
  select t.id, t.name, t.user_id is not null, case when not coalesce(x.own, false) then 'installation' when a.id is null then 'stopped' when a.user_id = app_user() then 'mine' else 'other' end,
    coalesce(u.name, ''), coalesce(x.others, false)
  from tenants t left join ai_tenants x on x.tenant_id = t.id left join ai_accounts a on a.id = app_ai_account(t.id) left join users u on u.id = a.user_id
  where t.kind <> 'virtual' and t.id = any (app_admin_tenants()) and (t.user_id is null or t.user_id = app_user())
  order by t.user_id is null, lower(t.name), t.id
$$;

create function app_ai_own_allowed() returns boolean
language sql stable security definer set search_path = public, pg_temp as $$ select own_allowed from ai_settings $$;

-- p: kind, baseUrl, modelChat, modelExtract, modelEmbed, traits, hasScanKey. The
-- account of the caller, made or changed; their own archive uses it at once.
create function app_ai_own_save(p jsonb, p_secret bytea) returns void
language plpgsql security definer set search_path = public, pg_temp as $$
declare acc uuid;
begin
  if app_user() is null then raise exception 'no user' using errcode = 'insufficient_privilege'; end if;
  insert into ai_accounts as a (user_id, kind, base_url, secret, has_scan_key, model_chat, model_extract, model_embed, traits)
    values (app_user(), p ->> 'kind', p ->> 'baseUrl', p_secret, (p ->> 'hasScanKey')::boolean, p ->> 'modelChat', p ->> 'modelExtract', p ->> 'modelEmbed', p -> 'traits')
    on conflict (user_id) do update set kind = excluded.kind, base_url = excluded.base_url, secret = excluded.secret, has_scan_key = excluded.has_scan_key,
      model_chat = excluded.model_chat, model_extract = excluded.model_extract, model_embed = excluded.model_embed, traits = excluded.traits,
      problem = null, problem_at = null
    returning a.id into acc;
  insert into ai_tenants as x (tenant_id, own, account_id) select t.id, true, acc from tenants t where t.user_id = app_user()
    on conflict (tenant_id) do update set own = true, account_id = acc;
end $$;

create function app_ai_own_cap(p_cap numeric) returns boolean
language sql security definer set search_path = public, pg_temp as $$
  with u as (update ai_accounts set cap = p_cap where user_id = app_user() returning 1) select exists (select 1 from u)
$$;

-- Where the documents of a managed tenant go: installation or mine. False: the
-- caller does not manage it, or has no account.
create function app_ai_tenant_set(p_tenant uuid, p_goes text, p_others boolean) returns boolean
language plpgsql security definer set search_path = public, pg_temp as $$
declare
  acc uuid := (select a.id from ai_accounts a where a.user_id = app_user());
begin
  if not coalesce(p_tenant = any (app_admin_tenants()), false) or p_goes = 'mine' and acc is null
      or not exists (select 1 from tenants t where t.id = p_tenant and t.kind <> 'virtual' and (t.user_id is null or t.user_id = app_user())) then
    return false;
  end if;
  insert into ai_tenants (tenant_id) values (p_tenant) on conflict do nothing;
  if p_others is not null then update ai_tenants set others = p_others where tenant_id = p_tenant; end if;
  if p_goes = 'mine' then
    update ai_tenants set own = true, account_id = acc where tenant_id = p_tenant;
  elsif p_goes = 'installation' then
    update ai_tenants set own = false, account_id = null where tenant_id = p_tenant;
  end if;
  return true;
end $$;

-- The person has decided it, so everything goes to the installation again.
create function app_ai_own_remove() returns void
language plpgsql security definer set search_path = public, pg_temp as $$
begin
  update ai_tenants x set own = false, account_id = null
    where x.account_id = (select a.id from ai_accounts a where a.user_id = app_user()) or x.tenant_id = (select t.id from tenants t where t.user_id = app_user());
  delete from ai_accounts where user_id = app_user();
end $$;

-- The rest is as in 0018 and 0020, but without what people pay for themselves.
create or replace function app_ai_state(p_payer uuid) returns table (allowed boolean, cap numeric, spent numeric, held numeric,
  total_cap numeric, total_spent numeric, total_held numeric)
language sql stable security definer set search_path = public, pg_temp as $$
  select coalesce((select u.ai_allowed from users u where u.id = p_payer), true),
    case when p_payer is null then null when c.user_id is not null then c.cap else s.user_cap end,
    coalesce(m.own, 0), coalesce(r.own, 0), s.total_cap, coalesce(m.whole, 0), coalesce(r.whole, 0)
  from ai_settings s left join ai_user_caps c on c.user_id = p_payer
  cross join (select sum(u.cost_eur) filter (where u.payer_id = p_payer) as own, sum(u.cost_eur) as whole
    from ai_usage u where u.at >= date_trunc('month', now()) and u.account_id is null) m
  cross join (select sum(x.eur) filter (where x.payer_id = p_payer) as own, sum(x.eur) as whole
    from ai_reservations x where x.expires_at > clock_timestamp() and x.account_id is null) r
$$;

create or replace function app_ai_mine() returns table (allowed boolean, cap numeric, chat numeric, document numeric, search numeric, refusal text,
  waiting bigint, pays_for text[], admins text[], priced boolean, dollars boolean, month date, resumes date)
language sql stable security definer set search_path = public, pg_temp as $$
  select s.allowed, s.cap, m.chat, m.document, m.search, app_ai_refusal(app_user()),
    (select count(*) from document_ingest i join documents d on d.id = i.document_id
      where i.waits_since is not null and not starts_with(i.waits_for, 'own_') and d.status <> 'trashed' and app_ai_payer(d.tenant_id) = app_user()),
    array(select t.name from tenants t join memberships x on x.tenant_id = t.id and x.user_id = app_user() and x.role = 'admin' and x.state = 'active'
      where t.kind <> 'virtual' and not app_ai_is_own(t.id) and app_ai_payer(t.id) = app_user() order by t.user_id is null, lower(t.name)),
    array(select u.name from users u where u.is_admin and u.disabled_at is null order by u.created_at, u.id limit 3),
    m.priced, m.dollars, date_trunc('month', now())::date, (date_trunc('month', now()) + interval '1 month')::date
  from app_ai_state(app_user()) s cross join (
    select coalesce(sum(a.cost_eur) filter (where a.purpose = 'chat'), 0) as chat, coalesce(sum(a.cost_eur) filter (where a.purpose = 'document'), 0) as document,
      coalesce(sum(a.cost_eur) filter (where a.purpose = 'search'), 0) as search, coalesce(bool_and(a.priced), true) as priced,
      coalesce(bool_or(a.currency <> 'EUR'), false) as dollars
    from ai_usage a where a.at >= date_trunc('month', now()) and a.payer_id = app_user() and a.account_id is null) m
  where app_user() is not null
$$;

create or replace function app_ai_costs() returns table (user_id uuid, name text, disabled boolean, allowed boolean, by_issuer boolean, cap_mode text, own_cap numeric, cap numeric,
  chat numeric, document numeric, search numeric, waiting bigint)
language sql stable security definer set search_path = public, pg_temp as $$
  with spent as (
    select a.payer_id, sum(a.cost_eur) filter (where a.purpose = 'chat') as chat, sum(a.cost_eur) filter (where a.purpose = 'document') as document,
      sum(a.cost_eur) filter (where a.purpose = 'search') as search
    from ai_usage a where a.at >= date_trunc('month', now()) and a.account_id is null group by 1),
  parked as (
    select app_ai_payer(w.tenant_id) as payer_id, sum(w.n)::bigint as n
    from (select d.tenant_id, count(*) as n from document_ingest i join documents d on d.id = i.document_id
      where i.waits_since is not null and not starts_with(i.waits_for, 'own_') and d.status <> 'trashed' group by 1) w group by 1),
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

drop function app_ai_limits();
create function app_ai_limits() returns table (new_users_allowed boolean, own_allowed boolean, user_cap numeric, total_cap numeric, dollars boolean, month date, resumes date)
language sql stable security definer set search_path = public, pg_temp as $$
  select s.new_users_allowed, s.own_allowed, s.user_cap, s.total_cap,
    exists (select 1 from ai_usage a where a.at >= date_trunc('month', now()) and a.currency <> 'EUR' and a.account_id is null),
    date_trunc('month', now())::date, (date_trunc('month', now()) + interval '1 month')::date
  from ai_settings s where app_ai_is_admin()
$$;

create or replace function app_ai_unpriced() returns table (provider text, model text, eur numeric)
language sql stable security definer set search_path = public, pg_temp as $$
  select a.provider, a.model, sum(a.cost_eur) from ai_usage a
  where a.at >= date_trunc('month', now()) and not a.priced and a.account_id is null and app_ai_is_admin() group by 1, 2 order by 3 desc, 2
$$;

create or replace function app_ai_set_limits(p jsonb) returns void
language plpgsql security definer set search_path = public, pg_temp as $$
begin
  if not app_ai_is_admin() then raise exception 'only for administrators' using errcode = 'insufficient_privilege'; end if;
  update ai_settings set
    own_allowed = case when p ? 'ownAllowed' then (p ->> 'ownAllowed')::boolean else own_allowed end,
    new_users_allowed = case when p ? 'newUsersAllowed' then (p ->> 'newUsersAllowed')::boolean else new_users_allowed end,
    user_cap = case when p ? 'userCap' then (p ->> 'userCap')::numeric else user_cap end,
    total_cap = case when p ? 'totalCap' then (p ->> 'totalCap')::numeric else total_cap end;
end $$;

create or replace view metrics_ai_caps as
  select u.id as user_id, coalesce(m.eur, 0)::float8 as cost_eur, (case when c.user_id is null then s.user_cap else c.cap end)::float8 as cap_eur
  from users u cross join ai_settings s left join ai_user_caps c on c.user_id = u.id
    left join (select payer_id, sum(cost_eur) as eur from ai_usage where at >= date_trunc('month', now()) and account_id is null group by 1) m on m.payer_id = u.id
  union all
  select null, coalesce((select sum(cost_eur) from ai_usage where at >= date_trunc('month', now()) and account_id is null), 0)::float8, total_cap::float8 from ai_settings;
create or replace view metrics_ai_cap_state as
  select coalesce((select sum(cost_eur) from ai_usage where at >= date_trunc('month', now()) and account_id is null and payer_id is null), 0)::float8 as unassigned_eur,
    coalesce((select sum(eur) from ai_reservations where expires_at > now() and account_id is null), 0)::float8 as reserved_eur,
    (select count(*) from document_ingest i join documents d on d.id = i.document_id
      where i.waits_since is not null and d.status <> 'trashed') as waiting_documents;

create or replace view metrics_ai_usage as
  with sums as (
    select coalesce(u.id, t.user_id) as user_id, case when a.operation = 'embed' and a.user_id is not null then 'search' else a.operation end as feature,
      a.provider, a.model, a.currency, a.at > now() - interval '1 day' as d1, a.at > now() - interval '7 days' as d7,
      a.at > now() - interval '30 days' as d30, a.at >= date_trunc('month', now()) as month,
      count(*) as requests, sum(a.tokens_in) as tokens_in, sum(a.tokens_cached) as tokens_cached, sum(a.tokens_out) as tokens_out,
      sum(a.pages) as pages, sum(a.cost) as cost
    from ai_usage a left join users u on u.id = a.user_id left join tenants t on t.id = a.tenant_id and a.user_id is null
    where a.account_id is null -- what people pay for themselves is no cost of the installation
    group by 1, 2, 3, 4, 5, 6, 7, 8, 9)
  select s.user_id, s.feature, s.provider, s.model, s.currency, w.name as win, sum(s.requests)::bigint as requests, sum(s.tokens_in)::bigint as tokens_in,
    sum(s.tokens_cached)::bigint as tokens_cached, sum(s.tokens_out)::bigint as tokens_out, sum(s.pages)::bigint as pages, sum(s.cost)::float8 as cost
  from sums s cross join lateral (values ('1d', s.d1), ('7d', s.d7), ('30d', s.d30), ('month', s.month), ('total', true)) w(name, has)
  where w.has group by 1, 2, 3, 4, 5, 6;

do $$
declare f regprocedure;
begin
  for f in select oid from pg_proc where pronamespace = 'public'::regnamespace and proname like 'app\_ai\_%' loop
    execute format('revoke all on function %s from public', f);
    execute format('alter function %s owner to aktenfuchs_internal', f);
  end loop;
end $$;
grant execute on function app_ai_reserve(uuid, text, numeric, uuid, integer, uuid),
  app_ai_settle(uuid, uuid, uuid, text, text, text, text, bigint, bigint, bigint, integer, numeric, text, numeric, boolean, uuid),
  app_ai_route(uuid, text), app_ai_closed(uuid), app_ai_closed_to_me(), app_ai_tenant_has(uuid), app_ai_has_own(), app_ai_note(uuid, text, uuid, text), app_ai_limits(),
  app_ai_own_mine(), app_ai_own_secret(), app_ai_my_tenants(), app_ai_own_allowed(), app_ai_own_save(jsonb, bytea), app_ai_own_cap(numeric),
  app_ai_tenant_set(uuid, text, boolean), app_ai_own_remove() to aktenfuchs_app;
