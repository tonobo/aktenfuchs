-- Search read every passage of the caller for each query, see 0008_search_chat.sql.
-- An index over the words of all tenants would tell by its speed what others have.
-- So here each word has its tenant in front: a query touches only the entries of
-- the tenants it names.

-- Longer words would not fit into a tsvector with the tenant; nobody types them.
create function app_keyed(p_tenant uuid, p_words tsvector) returns tsvector language sql immutable parallel safe
  return array_to_tsvector(array(select p_tenant::text || w from unnest(tsvector_to_array(p_words)) w where octet_length(w) < 1000));
-- The words of a phrase in any order: the index does not know positions, so
-- compare the original query, too. For queries without "!".
create function app_keyed(p_tenant uuid, p_query tsquery) returns tsquery language sql immutable parallel safe
  return regexp_replace(regexp_replace(p_query::text, '<(-|\d+)>', '&', 'g'), '''((?:[^''\\]|''''|\\\\)+)''', '''' || p_tenant::text || '\1''', 'g')::tsquery;

-- tsv stays in the row as long as it fits into a page, and the rest gives way:
-- the rank needs it for every passage that is found. sign has one bit for each
-- dimension of the vector, enough to choose the passages whose vectors are worth
-- a comparison. The new column also writes all rows anew, as the storage needs.
alter table chunks alter column tsv set storage main, set (toast_tuple_target = 8160),
  add column sign bit(1024) generated always as (binary_quantize(embedding)::bit(1024)) stored;
create index chunks_sign on chunks (document_id) include (id, tenant_id, owner_only, sign);
-- Without fastupdate, whose list of new entries every query of every tenant reads.
create index chunks_words on chunks using gin (app_keyed(tenant_id, tsv)) with (fastupdate = off);
create index chunks_ends on chunks using gin (app_keyed(tenant_id, ends)) with (fastupdate = off);

-- Documents of the caller's own tenants are found by the index. Those shared with
-- the caller are read one by one as before, because the index would tell how
-- often the owner has the word elsewhere; the passages for the owner's side are
-- left out, like in the read policy of chunks. "in (...) is true" keeps the
-- planner from starting with the documents.
create or replace function app_match_chunks(p_queries tsquery[], p_limit integer, p_documents uuid[])
returns table (query integer, chunk_id uuid, document_id uuid, rank real)
language sql stable security definer set search_path = public, pg_temp set plan_cache_mode = force_custom_plan set enable_seqscan = off set jit = off as $$
  with mine as materialized (
    select d.id, d.tenant_id, d.tenant_id = any ((select app_read_tenants())::uuid[]) as own from visible_documents d where d.id = any (p_documents)),
  q as materialized (select q, i, q::text ~ '<(-|\d+)>' as phrase from unnest(p_queries) with ordinality u(q, i)),
  hits as materialized (
    select q.i, c.id, c.document_id, ts_rank(c.tsv, q.q) as r from (select distinct tenant_id from mine where own) t cross join q
      join chunks c on app_keyed(c.tenant_id, c.tsv) @@ app_keyed(t.tenant_id, q.q) and (c.document_id in (select id from mine where own)) is true
      where not q.phrase or c.tsv @@ q.q
    union all
    select w.i, c.id, c.document_id, w.r from (
      select id, document_id, tsv || ''::tsvector as v from chunks where document_id = any (array(select id from mine where not own)) and not owner_only offset 0) c
    cross join lateral (select q.i, ts_rank(c.v, q.q) as r from q where c.v @@ q.q offset 0) w),
  best as (select h.*, row_number() over (partition by h.i order by h.r desc, h.id) as n from hits h)
  select i::integer - 1, id, document_id, r from best where n <= p_limit
$$;
create or replace function app_word_ends(p_queries tsquery[], p_documents uuid[]) returns table (query integer, document_id uuid)
language sql stable security definer set search_path = public, pg_temp set plan_cache_mode = force_custom_plan set enable_seqscan = off set jit = off as $$
  with mine as materialized (
    select d.id, d.tenant_id, d.tenant_id = any ((select app_read_tenants())::uuid[]) as own from visible_documents d where d.id = any (p_documents)),
  q as materialized (select q, i from unnest(p_queries) with ordinality u(q, i)),
  found as (
    select q.i, c.document_id from (select distinct tenant_id from mine where own) t cross join q
      join chunks c on app_keyed(c.tenant_id, c.ends) @@ app_keyed(t.tenant_id, q.q) and (c.document_id in (select id from mine where own)) is true
    union all
    select w.i, c.document_id from (
      select document_id, ends || ''::tsvector as v from chunks where document_id = any (array(select id from mine where not own)) and not owner_only offset 0) c
    cross join lateral (select q.i from q where c.v @@ q.q offset 0) w)
  select distinct i::integer - 1, document_id from found
$$;
-- The nearest chunks. p_exact compares all vectors, else sign chooses eight times
-- as many as are asked for, and their vectors are compared. The HNSW index would
-- go through the vectors of all tenants.
create or replace function app_near_chunks(p_vector vector, p_limit integer, p_documents uuid[], p_exact boolean)
returns table (chunk_id uuid, document_id uuid, distance float8)
language sql stable security definer set search_path = public, pg_temp set plan_cache_mode = force_custom_plan set enable_seqscan = off set jit = off as $$
  with mine as materialized (select d.id from visible_documents d where d.id = any (p_documents)),
  signs as materialized (
    select id, sign from chunks where document_id = any (array(select id from mine)) and sign is not null
      and (not owner_only or tenant_id = any ((select app_read_tenants())::uuid[]))),
  picked as materialized (
    select id from signs order by case when p_exact then 0 else sign <~> binary_quantize(p_vector)::bit(1024) end
      limit case when p_exact then null else 8 * p_limit end)
  select id, document_id, embedding <=> p_vector as d from chunks where id = any (array(select id from picked)) order by d, id limit p_limit
$$;
