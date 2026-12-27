-- Jobs in turns, an end for documents that a provider never answers, and a cap
-- for the cost of AI from the start.

set local lock_timeout = '5s';

---------------------------------------------------------------------------
-- Jobs
---------------------------------------------------------------------------

-- The program compares this list with its own files before it starts to work.
grant select on schema_migrations to aktenfuchs_jobs;

alter table jobs
  add column fetched    boolean not null default false, -- for a document that nobody has brought themselves; waits behind the others of its tenant
  add column started_at timestamptz,                    -- the last run
  add column outages    integer not null default 0;     -- runs that the other side did not answer, see jobs.Outage
update jobs j set fetched = true from documents d where d.id = j.document_id and d.source_kind in ('mail', 'import') and j.state = 'queued';

-- For claim: the next job of a tenant and kind, and when it had its last turn.
create index jobs_next on jobs (tenant_id, kind, fetched, run_at) where state = 'queued';
create index jobs_turn on jobs (tenant_id, kind, started_at desc) where started_at is not null;
drop index jobs_queued;
-- Whoever presses "try again" waits for it.
grant update (fetched, outages) on jobs to aktenfuchs_app;

-- As in 0001, and with fetched.
create or replace function app_enqueue(p_id uuid, p_kind text, p_tenant uuid, p_document uuid, p_payload jsonb, p_run_at timestamptz, p_dedupe text)
returns uuid language plpgsql security definer set search_path = public, pg_temp as $$
declare
  jid uuid;
  editor boolean := not app_is_request() or coalesce(p_tenant = any (app_edit_tenants()), false);
  source text;
begin
  if not editor and (coalesce(p_payload, '{}') <> '{}' or not exists (
      select 1 from document_grants g where g.document_id = p_document and g.owner_tenant = p_tenant
      and g.permission = 'edit' and g.target_tenant = any (app_edit_tenants()))) then
    raise exception 'no permission to queue a job for this tenant' using errcode = 'insufficient_privilege';
  end if;
  if p_document is not null then
    select d.source_kind into source from documents d where d.id = p_document and d.tenant_id = p_tenant for key share; -- waits for a move
    if not found then
      raise exception 'the document does not belong to this tenant' using errcode = 'insufficient_privilege';
    end if;
  end if;
  insert into jobs as j (id, kind, tenant_id, document_id, payload, run_at, dedupe_key, fetched)
    values (p_id, p_kind, p_tenant, p_document, coalesce(p_payload, '{}'), coalesce(p_run_at, now()), nullif(p_dedupe, ''),
      app_user() is null and coalesce(source in ('mail', 'import'), false))
    on conflict (tenant_id, kind, dedupe_key) where state = 'queued' and dedupe_key is not null
    do update set run_at = least(j.run_at, excluded.run_at), payload = excluded.payload, document_id = excluded.document_id, updated_at = now(),
        fetched = j.fetched and excluded.fetched
      where editor
    returning j.id into jid;
  return jid;
end $$;

-- A task that has never ended counts from the moment it was made known.
create or replace view metrics_periodic_runs as
  select name, extract(epoch from coalesce(last_run_at, next_run_at))::float8 as last_run from periodic;

-- ended: an admin has said that there shall be no backup, see 0029.
create or replace view metrics_backup_expected as select expected, ended_at is not null as ended from backup_lease;

---------------------------------------------------------------------------
-- Cost of AI
---------------------------------------------------------------------------

-- Without a cap one night can cost hundreds of euros. So there is one from the
-- start, and the administration says so until an admin has chosen one, or none.
alter table ai_settings
  alter column total_cap set default 50,
  add column total_cap_chosen boolean not null default false;
update ai_settings set total_cap_chosen = total_cap is not null, total_cap = coalesce(total_cap, 50);

-- As in 0022, with cap_chosen.
drop function app_ai_limits();
create function app_ai_limits() returns table (new_users_allowed boolean, own_allowed boolean, user_cap numeric, total_cap numeric, dollars boolean, month date, resumes date,
  total_cap_chosen boolean)
language sql stable security definer set search_path = public, pg_temp as $$
  select s.new_users_allowed, s.own_allowed, s.user_cap, s.total_cap,
    exists (select 1 from ai_usage a where a.at >= date_trunc('month', now()) and a.currency <> 'EUR' and a.account_id is null),
    date_trunc('month', now())::date, (date_trunc('month', now()) + interval '1 month')::date, s.total_cap_chosen
  from ai_settings s where app_ai_is_admin()
$$;

create or replace function app_ai_set_limits(p jsonb) returns void
language plpgsql security definer set search_path = public, pg_temp as $$
begin
  if not app_ai_is_admin() then raise exception 'only for administrators' using errcode = 'insufficient_privilege'; end if;
  update ai_settings set
    own_allowed = case when p ? 'ownAllowed' then (p ->> 'ownAllowed')::boolean else own_allowed end,
    new_users_allowed = case when p ? 'newUsersAllowed' then (p ->> 'newUsersAllowed')::boolean else new_users_allowed end,
    user_cap = case when p ? 'userCap' then (p ->> 'userCap')::numeric else user_cap end,
    total_cap = case when p ? 'totalCap' then (p ->> 'totalCap')::numeric else total_cap end,
    total_cap_chosen = total_cap_chosen or p ? 'totalCap';
end $$;

-- As in 0022. lapsed: allowed, but without a recent login it does not count, see
-- app_ai_current.
drop function app_ai_costs();
create function app_ai_costs() returns table (user_id uuid, name text, disabled boolean, allowed boolean, by_issuer boolean, cap_mode text, own_cap numeric, cap numeric,
  chat numeric, document numeric, search numeric, waiting bigint, lapsed boolean)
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
    coalesce(sum(s.chat), 0), coalesce(sum(s.document), 0), coalesce(sum(s.search), 0), coalesce(sum(p.n), 0)::bigint,
    coalesce((select l.ai_allowed and l.disabled_at is null and not app_ai_current(l) from users l where l.id = u.id), false)
  from payers x cross join ai_settings g left join users u on u.id = x.id left join ai_user_caps c on c.user_id = u.id
    left join spent s on s.payer_id is not distinct from x.id left join parked p on p.payer_id is not distinct from x.id
  where app_ai_is_admin()
  group by u.id, u.name, u.disabled_at, u.ai_allowed, c.user_id, c.cap, g.user_cap -- deleted people and nobody are one row
  order by u.id is null, coalesce(sum(s.chat), 0) + coalesce(sum(s.document), 0) + coalesce(sum(s.search), 0) desc, lower(u.name), u.id
$$;

-- Whether the caller may order AI for documents of an archive at the cost of
-- whoever pays for it: its admins, and people who may use AI themselves.
create function app_ai_may_order(p_tenant uuid) returns boolean
language sql stable security definer set search_path = public, pg_temp as $$
  select app_user() is null or coalesce(p_tenant = any (app_admin_tenants()), false) or exists (select 1 from users u where u.id = app_user() and app_ai_current(u))
$$;

do $$
declare f regprocedure;
begin
  foreach f in array array['app_ai_limits()', 'app_ai_costs()', 'app_ai_may_order(uuid)']::regprocedure[] loop
    execute format('revoke all on function %s from public', f);
    execute format('alter function %s owner to aktenfuchs_internal', f);
  end loop;
end $$;
grant execute on function app_ai_limits(), app_ai_costs(), app_ai_may_order(uuid) to aktenfuchs_app;
