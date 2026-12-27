-- Search and chat: ends of compound words, exact facts, turns and scope of chats.

-- German puts the main word last: "Rechnung" should find "Stromrechnung". Read
-- backwards, the end of a word is its beginning, which a tsquery can find.
create function app_reversed(p_text text) returns tsvector language sql immutable parallel safe
  return strip(to_tsvector('pg_catalog.simple'::regconfig, reverse(p_text)));
alter table chunks add column ends tsvector generated always as (app_reversed(text)) stored;

-- These functions look only at documents that the caller may see and that are in
-- p_documents. An index over the texts of all tenants would be faster for rare
-- words in large archives, but the time would tell what others have. Instead
-- every text is read once for all words of the query: "|| ''" unpacks it, and
-- "offset 0" keeps the planner from doing that again for each word.
create function app_match_chunks(p_queries tsquery[], p_limit integer, p_documents uuid[])
returns table (query integer, chunk_id uuid, document_id uuid, rank real)
language sql stable security definer set search_path = public, pg_temp set plan_cache_mode = force_custom_plan set enable_seqscan = off set jit = off as $$
  with mine as materialized (select d.id from visible_documents d where d.id = any (p_documents)),
  hits as materialized (
    select w.i, c.id, c.document_id, w.r from (
      select id, document_id, tsv || ''::tsvector as v from chunks where document_id = any (array(select id from mine)) offset 0) c
    cross join lateral (
      select q.i, ts_rank(c.v, q.q) as r from unnest(p_queries) with ordinality q(q, i) where c.v @@ q.q offset 0) w),
  best as (select h.*, row_number() over (partition by h.i order by h.r desc, h.id) as n from hits h)
  select i::integer - 1, id, document_id, r from best where n <= p_limit
$$;
-- p_queries hold reversed words.
create function app_word_ends(p_queries tsquery[], p_documents uuid[]) returns table (query integer, document_id uuid)
language sql stable security definer set search_path = public, pg_temp set plan_cache_mode = force_custom_plan set enable_seqscan = off set jit = off as $$
  with mine as materialized (select d.id from visible_documents d where d.id = any (p_documents))
  select distinct w.i::integer - 1, c.document_id from (
    select document_id, ends || ''::tsvector as v from chunks where document_id = any (array(select id from mine)) offset 0) c
  cross join lateral (select q.i from unnest(p_queries) with ordinality q(q, i) where c.v @@ q.q offset 0) w
$$;
-- Amounts and numbers as they are, not only similar ones. p_norms is normalized
-- like facts.norm.
create function app_exact_facts(p_norms text[], p_amounts numeric[], p_documents uuid[])
returns table (document_id uuid, norm text, amount numeric)
language sql stable security definer set search_path = public, pg_temp set plan_cache_mode = force_custom_plan set enable_seqscan = off set jit = off as $$
  with mine as materialized (select d.id from visible_documents d where d.id = any (p_documents)),
  f as materialized (select f.document_id, f.norm, f.type, f.num from facts f where f.document_id = any (array(select id from mine)))
  select f.document_id, f.norm, null::numeric from f where f.norm = any (p_norms)
  union
  select f.document_id, null, f.num from f where f.type = 'money' and f.num = any (p_amounts)
$$;
-- The nearest chunks. Among few documents p_exact compares all of them, else the
-- HNSW index is used; set hnsw.iterative_scan then, or the filter may leave
-- nothing over.
create function app_near_chunks(p_vector vector, p_limit integer, p_documents uuid[], p_exact boolean)
returns table (chunk_id uuid, document_id uuid, distance float8)
language sql stable security definer set search_path = public, pg_temp set plan_cache_mode = force_custom_plan set enable_seqscan = off set jit = off as $$
  with few as materialized (
    select id, document_id, embedding from chunks where p_exact and document_id = any (p_documents) and embedding is not null),
  near as materialized (
    (select id, document_id, embedding <=> p_vector as distance from few order by 3 limit p_limit)
    union all
    (select id, document_id, embedding <=> p_vector from chunks
      where not p_exact and document_id = any (p_documents) and embedding is not null order by embedding <=> p_vector limit p_limit))
  select n.id, n.document_id, n.distance from near n join visible_documents d on d.id = n.document_id order by n.distance, n.id
$$;
revoke all on function app_match_chunks(tsquery[], integer, uuid[]), app_word_ends(tsquery[], uuid[]), app_exact_facts(text[], numeric[], uuid[]),
  app_near_chunks(vector, integer, uuid[], boolean) from public;
grant execute on function app_match_chunks(tsquery[], integer, uuid[]), app_word_ends(tsquery[], uuid[]), app_exact_facts(text[], numeric[], uuid[]),
  app_near_chunks(vector, integer, uuid[], boolean) to aktenfuchs_app;
alter function app_near_chunks(vector, integer, uuid[], boolean) owner to aktenfuchs_internal;
alter function app_match_chunks(tsquery[], integer, uuid[]) owner to aktenfuchs_internal;
alter function app_word_ends(tsquery[], uuid[]) owner to aktenfuchs_internal;
alter function app_exact_facts(text[], numeric[], uuid[]) owner to aktenfuchs_internal;

-- A chat about one document must not turn into a chat about everything when
-- the document is deleted and document_id becomes null.
alter table chats add column about_document boolean not null default false;
update chats set about_document = true where document_id is not null;

-- The scope of a chat can change, but only to a tenant the user can read. A
-- policy would also refuse a new title after the user has left the tenant.
create function app_chat_scope() returns trigger language plpgsql as $$
begin
  if new.tenant_scope is not null and not new.tenant_scope = any (app_read_tenants()) then
    raise exception 'tenant not readable' using errcode = 'insufficient_privilege';
  end if;
  return new;
end $$;
create trigger chat_scope before update of tenant_scope on chats for each row
  when (new.tenant_scope is distinct from old.tenant_scope and current_setting('role', true) = 'aktenfuchs_app')
  execute function app_chat_scope();
grant update (tenant_scope) on chats to aktenfuchs_app;

-- An answer belongs to its question, wherever the clock or a slow process puts
-- it. A question never has two.
alter table chat_messages add column question_id uuid references chat_messages on delete cascade;
create unique index chat_messages_answer on chat_messages (question_id);
-- Documents whose passages were removed from the trace, because the owner of the
-- chat has lost them.
alter table chat_messages add column forgotten uuid[] not null default '{}';

-- Turns that wait or run, in the order of ticket. One runs in a chat, whichever
-- process it is in. A process that has died stops renewing expires_at.
create table chat_turns (
  id         uuid primary key default uuidv7(),
  chat_id    uuid not null references chats on delete cascade,
  user_id    uuid not null references users on delete cascade,
  ticket     bigint not null generated always as identity,
  running    boolean not null default false,
  stop       boolean not null default false, -- asks the process to end it early
  expires_at timestamptz not null
);
create index chat_turns_user on chat_turns (user_id);
create index chat_turns_chat on chat_turns (chat_id);
select app_protect('chat_turns');
grant select, insert, update (running, stop, expires_at), delete on chat_turns to aktenfuchs_app;
create policy app_own on chat_turns to aktenfuchs_app using (user_id = (select app_user()))
  with check (user_id = (select app_user()) and exists (select 1 from chats c where c.id = chat_id));

-- When a user's searches have used the provider, for the limit.
create table search_usage (
  user_id uuid primary key references users on delete cascade,
  at      timestamptz[] not null
);
select app_protect('search_usage');
grant select, insert, update on search_usage to aktenfuchs_app;
create policy app_own on search_usage to aktenfuchs_app using (user_id = (select app_user())) with check (user_id = (select app_user()));

-- With whom a document would be shared by this tag: tags of the owner can carry
-- shares. Nobody if the caller does not edit the owner's side, because then the
-- tag goes to the caller's own list. The lock is that of changes to shares: with
-- p_lock the answer is true until the end of the transaction.
create function app_tag_shares(p_document uuid, p_tag text, p_lock boolean) returns table (tenant uuid, name text)
language plpgsql security definer set search_path = public, pg_temp as $$
declare owner uuid;
begin
  select tenant_id into owner from documents where id = p_document and tenant_id = any (app_edit_tenants());
  if not found then return; end if;
  if p_lock then perform pg_advisory_xact_lock_shared(app_share_lock_key(owner)); end if;
  return query select t.id, t.name from tags g
    join shares s on s.owner_tenant = g.tenant_id and s.tag_id = g.id and s.revoked_at is null
    join tenants t on t.id = s.target_tenant
    where g.tenant_id = owner and lower(g.name) = lower(p_tag) order by t.name, t.id;
end $$;
revoke all on function app_tag_shares(uuid, text, boolean) from public;
grant execute on function app_tag_shares(uuid, text, boolean) to aktenfuchs_app;
alter function app_tag_shares(uuid, text, boolean) owner to aktenfuchs_internal;
