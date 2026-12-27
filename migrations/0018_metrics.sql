-- Metrics: numbers about use, documents, cost and people. The role
-- aktenfuchs_metrics reads these views and nothing else, so they give counts,
-- sums, ids of users and channels, and words of our own. docs/metrics.md says
-- what becomes of them. All of them are cached by the reader.

set local lock_timeout = '5s';

-- What was cached costs less. It is a part of tokens_in.
alter table ai_usage add column tokens_cached bigint not null default 0;

-- The last 30 days of the history and of questions, for all tenants together.
create index audit_log_at on audit_log (at);
create index chat_messages_asked on chat_messages (created_at) where role = 'user';

create view metrics_periodic_runs as
  select name, extract(epoch from last_run_at)::float8 as last_run from periodic where last_run_at is not null;

create view metrics_channel_states as
  select kind, case when not enabled then 'off' when last_error is not null then 'failing' else 'ok' end as state, count(*) as n
  from channels group by 1, 2;
create view metrics_channel_problems as
  select id, kind, last_problem as problem from channels where enabled and last_problem is not null;

create view metrics_library as
  select source_kind as source, ai_policy as policy, processing_error as problem, count(*) as n, sum(page_count)::bigint as pages
  from documents where status <> 'trashed' group by 1, 2, 3;
create view metrics_inbox as
  select case when added_at > now() - interval '1 day' then '1d' when added_at > now() - interval '7 days' then '7d'
      when added_at > now() - interval '30 days' then '30d' else 'older' end as age,
    count(*) as n, extract(epoch from now() - min(added_at))::float8 as oldest_seconds
  from documents where status = 'inbox' group by 1;
create view metrics_files as
  select role as kind, count(*) as n, sum(size)::bigint as bytes from document_files group by 1;
create view metrics_connections as
  select kind, state, count(*) as n from (
    select 'webhook' as kind, case when not enabled then 'off' when last_error is not null then 'failing' else 'ok' end as state from webhooks
    union all
    select kind, case when config ->> 'enabled' is distinct from 'true' then 'off' when last_error is not null then 'failing' else 'ok' end from integrations) c
  group by 1, 2;

-- Plain counts: the name of the metric, its labels, the number.
create view metrics_counts as
  select 'users' as metric, case when disabled_at is null then 'active' else 'disabled' end as a, null::text as b, count(*) as n from users group by 2
  union all select 'tenants', kind, null, count(*) from tenants group by 2
  union all select 'sessions', null, null, count(*) from sessions where expires_at > now()
  union all select 'push_devices', null, null, count(*) from push_subscriptions
  union all select 'shares', case when document_id is not null then 'document' when tag_id is not null then 'tag' else 'channel' end, null, count(*)
    from shares where revoked_at is null group by 2
  union all select 'handovers', state, null, count(*) from handovers group by 2
  union all select 'deadlines', kind, case when done_at is not null then 'done' when date < current_date then 'overdue' else 'open' end, count(*)
    from deadlines group by 2, 3
  union all select 'exports', format, state, count(*) from exports group by 2, 3
  union all select 'export_bytes', null, null, coalesce(sum(size), 0)::bigint from export_volumes
  union all select 'chat_actions', kind, state, count(*) from chat_actions group by 2, 3
  union all select 'firefly_suggestions', state, null, count(*) from firefly_suggestions group by 2;

create view metrics_actions as
  select action, user_id is not null as by_person, count(*) filter (where at > now() - interval '1 day') as d1,
    count(*) filter (where at > now() - interval '7 days') as d7, count(*) as d30
  from audit_log where at > now() - interval '30 days' group by 1, 2;

-- What each person did. "any" and "search" only say that there was something:
-- a session knows its last use, and search_usage the last minute with a search.
-- Joined with users, so that nobody is left who was deleted.
create view metrics_user_activity as
  select u.id as user_id, x.activity, count(*) filter (where x.at > now() - interval '1 day') as d1,
    count(*) filter (where x.at > now() - interval '7 days') as d7, count(*) as d30
  from (
    select user_id, case when action = 'created' then 'upload' when action = 'filed' then 'file'
        when action in ('updated', 'facts_changed', 'pages_changed') then 'edit'
        when action in ('shared', 'handover_offered') then 'share' when action = 'trashed' then 'trash' else 'any' end as activity, at
      from audit_log where at > now() - interval '30 days' and user_id is not null
    union all select c.user_id, 'question', m.created_at from chat_messages m join chats c on c.id = m.chat_id
      where m.role = 'user' and m.created_at > now() - interval '30 days'
    union all select user_id, 'any', last_seen_at from sessions
    union all select user_id, 'any', last_used_at from api_tokens
    union all select user_id, 'search', t from search_usage, unnest(at) t) x
  join users u on u.id = x.user_id
  where x.at > now() - interval '30 days' group by 1, 2;

-- Null: tenants that are no person with a login.
create view metrics_user_archive as
  select t.user_id, sum(coalesce(d.n, 0))::bigint as documents, sum(coalesce(b.bytes, 0))::bigint as bytes
  from tenants t left join (select tenant_id, count(*) as n from documents where status <> 'trashed' group by 1) d on d.tenant_id = t.id
    left join (select tenant_id, sum(size) as bytes from blobs group by 1) b on b.tenant_id = t.id
  group by 1;

-- What files itself does so in the transaction of its arrival and says nothing
-- about people.
create view metrics_filing as
  select percentile_cont(array[0.5, 0.9]) within group (order by extract(epoch from d.filed_at - d.added_at))::float8[] as seconds
  from documents d left join document_ingest i on i.document_id = d.id
  where d.filed_at > now() - interval '30 days' and d.status = 'filed' and d.source_kind <> 'import' and i.arrived_at is distinct from d.filed_at;

-- document_ingest.auto is what the pipeline wrote last, see machine.go. What
-- differs by now was changed by a person. field is null for the whole document.
create view metrics_recognition as
  with fields as (
    select d.id, f.field, case when f.found is null and f.value is null then 'missing' when f.found is null then 'added'
        when lower(f.found) is not distinct from lower(f.value) then 'kept' else 'changed' end as result
    from documents d join document_ingest i on i.document_id = d.id
    cross join lateral (values
      ('title', i.auto #>> '{fields,title,value}', nullif(d.title, '')),
      ('date', i.auto #>> '{fields,date,value}', d.doc_date::text),
      ('correspondent', i.auto #>> '{fields,correspondent,value}', d.correspondent_name),
      ('category', i.auto #>> '{fields,category,value}', d.category_id::text)) f(field, found, value)
    where d.filed_at > now() - interval '30 days' and d.status = 'filed' and d.source_kind <> 'import' and i.auto ? 'fields')
  select field, result, count(*) as n from fields group by 1, 2
  union all
  select null, result, count(*) from (select case when bool_or(result in ('changed', 'added')) then 'changed' else 'kept' end as result from fields group by id) d
  group by 2;

-- Cost belongs to who asked. Jobs ask for nobody: then to the person whose
-- document it is. Null: nobody with a login, or somebody who was deleted.
create view metrics_ai_usage as
  with sums as (
    select coalesce(u.id, t.user_id) as user_id, case when a.operation = 'embed' and a.user_id is not null then 'search' else a.operation end as feature,
      a.provider, a.model, a.currency, a.at > now() - interval '1 day' as d1, a.at > now() - interval '7 days' as d7,
      a.at > now() - interval '30 days' as d30, a.at >= date_trunc('month', now()) as month,
      count(*) as requests, sum(a.tokens_in) as tokens_in, sum(a.tokens_cached) as tokens_cached, sum(a.tokens_out) as tokens_out,
      sum(a.pages) as pages, sum(a.cost) as cost
    from ai_usage a left join users u on u.id = a.user_id left join tenants t on t.id = a.tenant_id and a.user_id is null
    group by 1, 2, 3, 4, 5, 6, 7, 8, 9)
  select s.user_id, s.feature, s.provider, s.model, s.currency, w.name as win, sum(s.requests)::bigint as requests, sum(s.tokens_in)::bigint as tokens_in,
    sum(s.tokens_cached)::bigint as tokens_cached, sum(s.tokens_out)::bigint as tokens_out, sum(s.pages)::bigint as pages, sum(s.cost)::float8 as cost
  from sums s cross join lateral (values ('1d', s.d1), ('7d', s.d7), ('30d', s.d30), ('month', s.month), ('total', true)) w(name, has)
  where w.has group by 1, 2, 3, 4, 5, 6;

do $$
declare v text;
begin
  foreach v in array array['metrics_periodic_runs', 'metrics_channel_states', 'metrics_channel_problems', 'metrics_library', 'metrics_inbox',
                           'metrics_files', 'metrics_connections', 'metrics_counts', 'metrics_actions', 'metrics_user_activity',
                           'metrics_user_archive', 'metrics_filing', 'metrics_recognition', 'metrics_ai_usage'] loop
    execute format('alter view %I owner to aktenfuchs_internal', v);
    execute format('grant select on %I to aktenfuchs_metrics', v);
  end loop;
end $$;
