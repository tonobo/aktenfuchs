-- Duplicates: the same paper twice in an archive, for example as an attachment
-- and as a scan. A person decides that; nothing here happens by itself.
--
-- The copy stands behind the main document in the way of a part of a stack
-- (0035), with everything it has. So it is in no list, search or sum, goes where
-- the main document goes, and comes back when that is deleted. part_copy tells
-- it from a real part. documents.duplicate_of was never written and is not used:
-- the API derives its duplicateOf from part_of.
alter table documents
  add column part_copy boolean not null default false,
  add constraint documents_part_copy check (not part_copy or part_of is not null);

-- Whoever takes a document out of a stack need not think of it.
create function app_part_copy_ends() returns trigger language plpgsql set search_path = public, pg_temp as $$
begin
  new.part_copy := false;
  return new;
end $$;
revoke all on function app_part_copy_ends() from public;
create trigger part_copy_ends before update on documents for each row
  when (new.part_copy and new.part_of is null) execute function app_part_copy_ends();

-- What a document is found by. bands are equal for texts that have many pairs of
-- words in common, numbers are hashes of what is printed. No row: it has to be
-- looked at. Empty: too little text.
create table document_prints (
  document_id uuid primary key references documents on delete cascade,
  version     integer not null,
  bands       bigint[] not null,
  numbers     bigint[] not null
);
create index document_prints_bands on document_prints using gin (bands);
select app_protect_document_table('document_prints');

-- In another archive there are other documents to compare with.
create function app_print_moved() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
begin
  delete from document_prints where document_id = new.id;
  return null;
end $$;
revoke all on function app_print_moved() from public;
alter function app_print_moved() owner to aktenfuchs_internal;
create trigger print_moved after update of tenant_id on documents for each row
  when (old.tenant_id <> new.tenant_id) execute function app_print_moved();

-- The documents of the same archive that are most like this one. A function,
-- because row-level security keeps Postgres from using the index.
create function app_like_document(p_document uuid, p_limit integer) returns table (document_id uuid)
language sql stable security definer set search_path = public, pg_temp set plan_cache_mode = force_custom_plan set enable_seqscan = off as $$
  with me as materialized (select d.tenant_id, d.ai_policy, p.bands, p.numbers from documents d join document_prints p on p.document_id = d.id
    where d.id = p_document and d.tenant_id = any (app_edit_tenants()))
  select o.document_id from document_prints o join documents d on d.id = o.document_id cross join me
  where o.bands && (select bands from me) and o.document_id <> p_document and d.tenant_id = me.tenant_id and d.ai_policy = me.ai_policy and d.status in ('inbox', 'filed')
  order by (select count(*) from unnest(o.numbers) n where n = any (me.numbers)) desc,
    (select count(*) from unnest(o.bands) b where b = any (me.bands)) desc, o.document_id
  limit p_limit
$$;

-- Questions that are open.
create table duplicate_proposals (
  id         uuid primary key default uuidv7(),
  tenant_id  uuid not null references tenants on delete cascade,
  documents  uuid[] not null check (cardinality(documents) = 2 and documents[1] < documents[2]), -- one may be gone or elsewhere by now
  created_at timestamptz not null default now(),
  unique (tenant_id, documents)
);
select app_protect_tenant_table('duplicate_proposals');

-- Two documents that are to be kept both. It stays with them wherever they go.
create table duplicate_refusals (
  refusal     uuid not null,
  document_id uuid not null references documents on delete cascade,
  primary key (refusal, document_id)
);
create index duplicate_refusals_document on duplicate_refusals (document_id);
select app_protect_document_table('duplicate_refusals');
create trigger z_changed_insert after insert on duplicate_refusals referencing new table as changed for each statement execute function app_note_changes();
create trigger z_changed_delete after delete on duplicate_refusals referencing old table as changed for each statement execute function app_note_changes();

-- What the main document was given by its copy, so that it can be taken back.
-- It has things of others who see both, so only the functions below read it.
create table duplicate_gifts (
  copy_id    uuid primary key references documents on delete cascade,
  main_id    uuid not null references documents on delete cascade,
  gifts      jsonb not null,
  created_at timestamptz not null default now()
);
create index duplicate_gifts_main on duplicate_gifts (main_id);
select app_protect('duplicate_gifts');

-- Gives the main document what only its copy has: for the owner and for others
-- who see both, each their own. The copy keeps all of it. Nobody gets to see
-- more: a tag that would share the main document is only suggested, and so is a
-- share. Whoever sees only the copy goes on seeing it.
create function app_duplicate_gives(p_copy uuid) returns void language plpgsql security definer set search_path = public, pg_temp as $$
declare
  main documents;
  copy documents;
  given jsonb := '{}';
  part jsonb;
  who uuid[];
begin
  select * into copy from documents where id = p_copy and part_copy and tenant_id = any (app_edit_tenants());
  if not found then raise exception 'no such duplicate' using errcode = 'no_data_found'; end if;
  select * into main from documents where id = copy.part_of;
  who := array(select x.id from (
    select t.tenant_id as id from document_tags t where t.document_id = p_copy
    union select c.tenant_id from document_categories c where c.document_id = p_copy
    union select d.tenant_id from deadlines d where d.document_id = p_copy) x where x.id = main.tenant_id or app_reaches(main.id, x.id));

  with wanted as (
    select t.tenant_id, t.tag_id, t.tenant_id = main.tenant_id and exists (select 1 from shares s where s.tag_id = t.tag_id and s.owner_tenant = t.tenant_id and s.revoked_at is null
        and not exists (select 1 from document_grants g where g.document_id = main.id and g.target_tenant = s.target_tenant and g.permission in (s.permission, 'edit'))) as shares
      from document_tags t where t.document_id = p_copy and t.state = 'confirmed' and t.tenant_id = any (who)),
  confirmed as (
    update document_tags t set state = 'confirmed' from wanted w
      where t.document_id = main.id and t.tag_id = w.tag_id and t.state = 'suggested' and not w.shares returning t.tag_id, 'suggested' as before, t.state),
  added as (
    insert into document_tags (tenant_id, document_id, tag_id, state, source)
      select w.tenant_id, main.id, w.tag_id, case when w.shares then 'suggested' else 'confirmed' end, 'user' from wanted w
      on conflict do nothing returning tag_id, null as before, state)
  select jsonb_agg(x) into part from (select * from confirmed union all select * from added) x;
  given := given || jsonb_build_object('tags', part);

  with added as (
    insert into document_categories (tenant_id, document_id, category_id)
      select tenant_id, main.id, category_id from document_categories where document_id = p_copy and tenant_id <> main.tenant_id and tenant_id = any (who)
      on conflict do nothing returning tenant_id, category_id)
  select jsonb_agg(x) into part from added x;
  given := given || jsonb_build_object('categories', part);

  with added as (
    insert into document_suggestions (document_id, kind, target_tenant, reason)
      select distinct main.id, 'share', g.target_tenant, 'duplicate' from document_grants g where g.document_id = p_copy
        and not exists (select 1 from document_grants h where h.document_id = main.id and h.target_tenant = g.target_tenant)
      on conflict do nothing returning id)
  select jsonb_agg(id) into part from added;
  given := given || jsonb_build_object('suggestions', part);

  update documents set doc_date = coalesce(doc_date, copy.doc_date), correspondent_name = coalesce(correspondent_name, copy.correspondent_name),
      category_id = coalesce(category_id, copy.category_id), updated_at = now()
    where id = main.id;
  given := given || jsonb_build_object('date', case when main.doc_date is null then copy.doc_date end, 'category', case when main.category_id is null then copy.category_id end,
    'correspondent', case when main.correspondent_name is null then copy.correspondent_name end);

  with added as (
    insert into facts (document_id, key, type, value, currency, source, confidence)
      select main.id, key, type, value, currency, source, confidence from facts where document_id = p_copy and source in ('user', 'import', 'einvoice')
      on conflict do nothing returning id, value)
  select jsonb_agg(x) into part from added x;
  given := given || jsonb_build_object('facts', part);

  -- The mail of the copy is a matter of the copy.
  with added as (
    insert into links (document_id, kind, target_document_id, target_id, title, url)
      select main.id, l.kind, l.target_document_id, l.target_id, l.title, l.url from links l
      where l.document_id = p_copy and l.kind <> 'mail' and l.target_document_id is distinct from main.id
        and not exists (select 1 from links h where h.document_id = main.id
          and (h.kind, h.target_document_id, h.target_id, h.url) is not distinct from (l.kind, l.target_document_id, l.target_id, l.url))
      returning id)
  select jsonb_agg(id) into part from added;
  given := given || jsonb_build_object('links', part);

  with wanted as (
    select uuidv7() as made, d.* from deadlines d where d.document_id = p_copy and not d.derived and d.tenant_id = any (who)
      and not exists (select 1 from deadlines h where h.document_id = main.id and h.tenant_id = d.tenant_id and not h.derived and h.date = d.date and h.note is not distinct from d.note)),
  added as (
    insert into deadlines (id, tenant_id, document_id, kind, date, note, done_at, reminded_at, created_by, created_at)
      select made, tenant_id, main.id, kind, date, note, done_at, reminded_at, created_by, created_at from wanted)
  select jsonb_agg(jsonb_build_object('id', made, 'of', id)) into part from wanted;
  given := given || jsonb_build_object('reminders', part);

  -- A bill that was paid stays paid.
  with paid as (
    update deadlines m set done_at = c.done_at from deadlines c
      where m.document_id = main.id and c.document_id = p_copy and m.derived and c.derived and m.kind = c.kind and m.date = c.date and m.done_at is null and c.done_at is not null
      returning m.id, m.done_at)
  select jsonb_agg(x) into part from paid x;
  given := given || jsonb_build_object('paid', part);

  insert into duplicate_gifts (copy_id, main_id, gifts) values (p_copy, main.id, jsonb_strip_nulls(given));
end $$;

-- Takes back from the main document what the copy gave, unless somebody has
-- changed it since. Reminders and what was done meanwhile hold for both. The
-- copy has to be out already, so that a tag that ends here does not end there.
create function app_duplicate_takes_back(p_copy uuid) returns void language plpgsql security definer set search_path = public, pg_temp as $$
declare
  g duplicate_gifts;
begin
  if not exists (select 1 from documents where id = p_copy and part_of is null and tenant_id = any (app_edit_tenants())) then
    raise exception 'no such document' using errcode = 'no_data_found';
  end if;
  delete from duplicate_gifts where copy_id = p_copy returning * into g;
  if not found then return; end if; -- it came with an export

  delete from document_tags t using jsonb_to_recordset(g.gifts->'tags') x (tag_id uuid, before text, state text)
    where t.document_id = g.main_id and t.tag_id = x.tag_id and x.before is null and t.state = x.state;
  update document_tags t set state = x.before from jsonb_to_recordset(g.gifts->'tags') x (tag_id uuid, before text, state text)
    where t.document_id = g.main_id and t.tag_id = x.tag_id and x.before is not null and t.state = x.state and not t.confirmed_by_filing;
  delete from document_categories c using jsonb_to_recordset(g.gifts->'categories') x (tenant_id uuid, category_id uuid)
    where c.document_id = g.main_id and c.tenant_id = x.tenant_id and c.category_id = x.category_id;
  delete from document_suggestions where document_id = g.main_id and state = 'open' and id in (select x::uuid from jsonb_array_elements_text(g.gifts->'suggestions') x);
  update documents set updated_at = now(), doc_date = case when doc_date::text = g.gifts->>'date' then null else doc_date end,
      correspondent_name = case when correspondent_name = g.gifts->>'correspondent' then null else correspondent_name end,
      category_id = case when category_id::text = g.gifts->>'category' then null else category_id end
    where id = g.main_id;
  delete from facts f using jsonb_to_recordset(g.gifts->'facts') x (id uuid, value text) where f.id = x.id and f.document_id = g.main_id and f.value = x.value;
  delete from links where document_id = g.main_id and id in (select x::uuid from jsonb_array_elements_text(g.gifts->'links') x);

  update deadlines c set date = m.date, note = m.note, done_at = m.done_at, reminded_at = m.reminded_at
    from jsonb_to_recordset(g.gifts->'reminders') x (id uuid, "of" uuid) join deadlines m on m.id = x.id
    where c.id = x."of" and c.document_id = p_copy and m.document_id = g.main_id;
  delete from deadlines m using jsonb_to_recordset(g.gifts->'reminders') x (id uuid, "of" uuid) where m.id = x.id and m.document_id = g.main_id;
  update deadlines c set done_at = m.done_at from deadlines m
    where c.document_id = p_copy and m.document_id = g.main_id and c.derived and m.derived and c.kind = m.kind and c.date = m.date and c.done_at is null and m.done_at > g.created_at;
  update deadlines m set done_at = null from jsonb_to_recordset(g.gifts->'paid') x (id uuid, done_at timestamptz)
    where m.id = x.id and m.document_id = g.main_id and m.done_at = x.done_at;
  -- Those that followed from a fact of the copy were made with the gift.
  delete from deadlines m where m.document_id = g.main_id and m.derived and m.created_at = g.created_at
    and not exists (select 1 from facts f where f.document_id = g.main_id and f.date = m.date);
end $$;

revoke all on function app_like_document(uuid, integer), app_duplicate_gives(uuid), app_duplicate_takes_back(uuid) from public;
alter function app_like_document(uuid, integer) owner to aktenfuchs_internal;
alter function app_duplicate_gives(uuid) owner to aktenfuchs_internal;
alter function app_duplicate_takes_back(uuid) owner to aktenfuchs_internal;
grant execute on function app_like_document(uuid, integer), app_duplicate_gives(uuid), app_duplicate_takes_back(uuid) to aktenfuchs_app;
