-- Apps that somebody has connected with /mcp through OAuth. The server is
-- internal/mcp/oauth. Secrets are stored as hashes only.

set local lock_timeout = '5s';

-- What is known about an app that asks. Everything in it was chosen by a
-- stranger. Rows that nobody uses go away by themselves.
create table oauth_clients (
  client_id     text primary key,
  document      boolean not null,          -- client_id is the address of its description
  name          text not null,
  redirect_uris text[] not null check (cardinality(redirect_uris) between 1 and 10),
  created_at    timestamptz not null default now(),
  fresh_until   timestamptz,               -- of a description, then it is fetched again
  used_at       timestamptz                -- somebody has allowed it
);
create index oauth_clients_unused on oauth_clients (created_at) where used_at is null;

-- One consent of one person. It names the app itself, because a row of
-- oauth_clients may end earlier. Deleting a grant ends the access at once.
create table oauth_grants (
  id              uuid primary key default uuidv7(),
  user_id         uuid not null references users on delete cascade,
  client_id       text not null,
  app_name        text not null,
  app_host        text not null,
  resource        text not null,           -- the only address its tokens are good for
  tenants         uuid[],                  -- null: all of the person, later ones too
  redirect_uri    text not null,
  code_hash       text not null unique,    -- stays, so that a second use is noticed
  code_challenge  text not null,
  code_expires_at timestamptz not null,
  created_at      timestamptz not null default now(),
  connected_at    timestamptz,             -- the code was used
  last_used_at    timestamptz
);
create index oauth_grants_user on oauth_grants (user_id);

create table oauth_tokens (
  token_hash text primary key,
  grant_id   uuid not null references oauth_grants on delete cascade,
  kind       text not null check (kind in ('access', 'refresh')),
  created_at timestamptz not null default now(),
  expires_at timestamptz not null,
  spent_at   timestamptz                   -- a refresh token was exchanged for the next one
);
create index oauth_tokens_grant on oauth_tokens (grant_id);
create index oauth_tokens_expires on oauth_tokens (expires_at);

select app_protect('oauth_clients');
select app_protect('oauth_grants');
select app_protect('oauth_tokens');

-- People see and end their own.
grant select (id, user_id, client_id, app_name, app_host, tenants, created_at, connected_at, last_used_at), delete on oauth_grants to aktenfuchs_app;
create policy app_own on oauth_grants to aktenfuchs_app using (user_id = (select app_user())) with check (false);

grant select, insert, update, delete on oauth_clients, oauth_grants, oauth_tokens to aktenfuchs_auth;
create policy auth on oauth_clients to aktenfuchs_auth using (true) with check (true);
create policy auth on oauth_grants to aktenfuchs_auth using (true) with check (true);
create policy auth on oauth_tokens to aktenfuchs_auth using (true) with check (true);

create view metrics_mcp_connections as
  select 'oauth' as kind, count(*) as n from oauth_grants where connected_at is not null
  union all select 'token', count(*) from api_tokens where expires_at is null or expires_at > now();

-- As in 0018, with the use of connected apps.
create or replace view metrics_user_activity as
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
    union all select user_id, 'any', last_used_at from oauth_grants
    union all select user_id, 'search', t from search_usage, unnest(at) t) x
  join users u on u.id = x.user_id
  where x.at > now() - interval '30 days' group by 1, 2;

alter view metrics_mcp_connections owner to aktenfuchs_internal;
grant select on metrics_mcp_connections to aktenfuchs_metrics;
