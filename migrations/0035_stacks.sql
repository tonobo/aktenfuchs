-- Stacks: several documents joined to one. The result is a document of its own,
-- its parts stay unchanged behind it and come back when it is taken apart.

alter table documents drop constraint documents_status_check;
alter table documents
  add constraint documents_status_check check (status in ('processing', 'inbox', 'filed', 'trashed', 'part')),
  add column part_of   uuid,
  add column part_no   integer, -- from 1, in the order of the pages
  add column part_from text check (part_from in ('inbox', 'filed')), -- status when it is taken apart
  add column part_closed boolean not null default false, -- without AI only because the stack was closed
  add constraint documents_part_closed check (not part_closed or part_of is not null and ai_policy = 'none'),
  add constraint documents_part check ((status = 'part') = (part_of is not null) and (part_of is null) = (part_no is null)
    and (part_of is null) = (part_from is null) and part_of <> id),
  -- A stack belongs to one tenant and moves as a whole. No cascade when the
  -- result is deleted: whoever deletes it has to decide about the parts.
  add constraint documents_part_of foreign key (tenant_id, part_of) references documents (tenant_id, id) on update cascade;
create unique index documents_parts on documents (part_of, part_no) where part_of is not null;

-- One part without AI closes the result, at once and also later. Its text is the
-- text of the parts.
create function app_part_policy() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
begin
  if new.part_of is not null and new.ai_policy = 'none' then
    update documents set ai_policy = 'none', updated_at = now() where id = new.part_of and ai_policy <> 'none';
    if found then
      insert into audit_log (tenant_id, document_id, user_id, actor_name, action, detail)
        values (new.tenant_id, new.part_of, app_user(), coalesce((select name from users where id = app_user()), ''), 'policy_changed', '{"policy": "none"}');
    end if;
  end if;
  if new.ai_policy <> 'none' and exists (select 1 from documents where part_of = new.id and ai_policy = 'none') then
    raise exception 'a part is without AI' using errcode = 'check_violation', constraint = 'documents_part_policy';
  end if;
  return null;
end $$;
alter function app_part_policy() owner to aktenfuchs_internal;
revoke execute on function app_part_policy() from public;
create trigger part_policy after insert or update of ai_policy, part_of on documents
  for each row execute function app_part_policy();

-- As in 0005, but the parts of a stack are not deleted with it: they go into the
-- trash, where each of them can be brought back.
create or replace function app_delete_document(p_id uuid) returns void
language plpgsql security definer set search_path = public, pg_temp as $$
declare
  owner uuid;
  files record;
  f record;
begin
  select tenant_id into owner from documents
    where id = p_id and status = 'trashed' and tenant_id = any (app_edit_tenants()) for update;
  if not found then raise exception 'no such document in the trash' using errcode = 'no_data_found'; end if;
  update documents set status = 'trashed', trashed_from = part_from, trashed_at = now(), updated_at = now(),
    part_of = null, part_no = null, part_from = null, part_closed = false where part_of = p_id;
  select array_agg(x.sha256) as sha, array_agg(x.at) as at into files
    from (select sha256, max(created_at) as at from document_files where document_id = p_id group by sha256) x;
  delete from documents where id = p_id;
  for f in select x.sha, x.at from unnest(files.sha, files.at) as x(sha, at) loop
    begin
      -- A later Put means that the same file is arriving again. The sweep
      -- takes it if nothing comes of that.
      delete from blobs b where b.tenant_id = owner and b.sha256 = f.sha
        and (b.touched_at <= f.at or b.touched_at < now() - interval '1 hour')
        and not exists (select 1 from document_files d where d.tenant_id = b.tenant_id and d.sha256 = b.sha256)
        and not exists (select 1 from export_volumes v where v.tenant_id = b.tenant_id and v.sha256 = b.sha256);
    exception when foreign_key_violation then null; -- in use since a moment ago
    end;
  end loop;
end $$;

-- What counts documents counts a stack once.
create or replace view metrics_library as
  select source_kind as source, ai_policy as policy, processing_error as problem, count(*) as n, sum(page_count)::bigint as pages
  from documents where status not in ('trashed', 'part') group by 1, 2, 3;
create or replace view metrics_user_archive as
  select t.user_id, sum(coalesce(d.n, 0))::bigint as documents, sum(coalesce(b.bytes, 0))::bigint as bytes
  from tenants t left join (select tenant_id, count(*) as n from documents where status not in ('trashed', 'part') group by 1) d on d.tenant_id = t.id
    left join (select tenant_id, sum(size) as bytes from blobs group by 1) b on b.tenant_id = t.id
  group by 1;
create or replace function app_names_open(d documents) returns boolean language sql stable set search_path = public, pg_temp as $$
  select d.ai_policy <> 'none' and d.status not in ('trashed', 'part') and case when d.mime = 'message/rfc822' then not app_mail_none(d.id) else true end
$$;

-- Whether a tenant sees a document: as its owner, through a share, or as the
-- person behind a tenant who belongs to one of these.
create function app_reaches(p_document uuid, p_tenant uuid) returns boolean language sql stable set search_path = public, pg_temp as $$
  with t as (select tenant_id as id from documents where id = p_document
    union select target_tenant from document_grants where document_id = p_document)
  select exists (select 1 from t where id = p_tenant)
    or exists (select 1 from t join memberships m on m.tenant_id = t.id and m.state = 'active' join tenants p on p.user_id = m.user_id where p.id = p_tenant)
$$;

-- What some tenants have noted on the parts goes to the stack: own tags, the
-- category and reminders. A tag that shares goes along only if it was on every part.
create function app_stack_things(p_whole uuid, p_tenants uuid[]) returns void language plpgsql security definer set search_path = public, pg_temp as $$
begin
  insert into document_tags as t (tenant_id, document_id, tag_id, state, source)
    select t.tenant_id, p_whole, t.tag_id, 'confirmed', 'user' from document_tags t join documents p on p.id = t.document_id
    where p.part_of = p_whole and t.state = 'confirmed' and t.tenant_id = any (p_tenants)
    group by t.tenant_id, t.tag_id
    having count(*) = (select count(*) from documents where part_of = p_whole)
      or not exists (select 1 from shares s where s.tag_id = t.tag_id and s.revoked_at is null)
    on conflict (document_id, tag_id) do update set state = 'confirmed', source = 'user' where t.state = 'suggested';
  insert into document_categories (tenant_id, document_id, category_id)
    select distinct on (c.tenant_id) c.tenant_id, p_whole, c.category_id from document_categories c join documents p on p.id = c.document_id
    where p.part_of = p_whole and c.tenant_id <> p.tenant_id and c.tenant_id = any (p_tenants)
    order by c.tenant_id, p.part_no
    on conflict do nothing;
  insert into deadlines (tenant_id, document_id, kind, date, note, done_at, reminded_at, created_by, created_at)
    select distinct on (d.tenant_id, d.date, d.note) d.tenant_id, p_whole, d.kind, d.date, d.note, d.done_at, d.reminded_at, d.created_by, d.created_at
    from deadlines d join documents p on p.id = d.document_id
    where p.part_of = p_whole and not d.derived and d.tenant_id = any (p_tenants)
      and not exists (select 1 from deadlines h where h.document_id = p_whole and h.tenant_id = d.tenant_id and not h.derived
        and h.date = d.date and h.note is not distinct from d.note)
    order by d.tenant_id, d.date, d.note, p.part_no;
end $$;

-- All of that when a stack is made, for everybody who sees it.
create function app_stack_takes(p_whole uuid) returns void language plpgsql security definer set search_path = public, pg_temp as $$
declare
  owner uuid;
begin
  select tenant_id into owner from documents where id = p_whole and tenant_id = any (app_edit_tenants());
  if not found then raise exception 'no such document' using errcode = 'no_data_found'; end if;
  perform app_stack_things(p_whole, array[owner]); -- first, for others may see the stack through these tags
  perform app_stack_things(p_whole, array(select x.id from (
    select t.tenant_id as id from document_tags t join documents p on p.id = t.document_id where p.part_of = p_whole
    union select c.tenant_id from document_categories c join documents p on p.id = c.document_id where p.part_of = p_whole
    union select d.tenant_id from deadlines d join documents p on p.id = d.document_id where p.part_of = p_whole) x
    where x.id <> owner and app_reaches(p_whole, x.id)));
  -- The mail of a part is a matter of that part.
  insert into links (document_id, kind, target_document_id, target_id, title, url)
    select p_whole, x.kind, x.target_document_id, x.target_id, x.title, x.url from (
      select distinct on (l.kind, l.target_document_id, l.target_id, l.url) l.* from links l join documents p on p.id = l.document_id
      where p.part_of = p_whole and l.kind <> 'mail'
        and not exists (select 1 from documents o where o.id = l.target_document_id and (o.part_of = p_whole or o.id = p_whole))
      order by l.kind, l.target_document_id, l.target_id, l.url, p.part_no) x
    where not exists (select 1 from links h where h.document_id = p_whole
      and (h.kind, h.target_document_id, h.target_id, h.url) is not distinct from (x.kind, x.target_document_id, x.target_id, x.url));
end $$;

-- Whoever sees a stack only later does not lose what they had on a part, which
-- is hidden behind it from now on. Those who saw it already are left alone: what
-- they have taken off the stack does not come back.
create function app_stack_granted() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
begin
  if not exists (select 1 from documents where part_of = new.document_id) then return null; end if;
  perform app_stack_things(new.document_id, array(
    with to_tenant(share, id) as (
      select g.share_id, g.target_tenant from document_grants g where g.document_id = new.document_id
      union select g.share_id, p.id from document_grants g join memberships m on m.tenant_id = g.target_tenant and m.state = 'active' join tenants p on p.user_id = m.user_id
        where g.document_id = new.document_id)
    select id from to_tenant where share = new.share_id except select id from to_tenant where share <> new.share_id));
  return null;
end $$;
create trigger stack_granted after insert on document_grants for each row execute function app_stack_granted();

-- A bill that was paid stays paid, whenever its deadline is found in the stack.
create function app_stack_done() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
begin
  if tg_op = 'INSERT' or new.date is distinct from old.date then
    select d.done_at, d.reminded_at into new.done_at, new.reminded_at from deadlines d join documents p on p.id = d.document_id
      where p.part_of = new.document_id and d.derived and d.kind = new.kind and d.date = new.date and (d.done_at is not null or d.reminded_at is not null)
      order by d.done_at nulls last limit 1;
  end if;
  return new;
end $$;
create trigger stack_done before insert or update of date on deadlines for each row when (new.derived and new.done_at is null) execute function app_stack_done();
revoke all on function app_stack_things(uuid, uuid[]), app_stack_takes(uuid), app_stack_granted(), app_stack_done() from public;
alter function app_stack_things(uuid, uuid[]) owner to aktenfuchs_internal;
alter function app_stack_granted() owner to aktenfuchs_internal;
alter function app_stack_takes(uuid) owner to aktenfuchs_internal;
alter function app_stack_done() owner to aktenfuchs_internal;
grant execute on function app_stack_takes(uuid) to aktenfuchs_app;

-- The outermost stack that a document is in, or the document itself.
create function app_whole(p_document uuid) returns uuid language sql stable set search_path = public, pg_temp as $$
  with recursive up as (select id, part_of from documents where id = p_document
    union all select d.id, d.part_of from up join documents d on d.id = up.part_of)
  select id from up where part_of is null
$$;

-- All documents of the stacks that some documents belong to, themselves
-- included. Whatever changes a stack and its parts locks them together.
create function app_stacks(p_ids uuid[]) returns uuid[] language sql stable set search_path = public, pg_temp as $$
  with recursive up as (select id, part_of from documents where id = any (p_ids)
    union select d.id, d.part_of from up join documents d on d.id = up.part_of),
  down as (select id from up
    union select d.id from down join documents d on d.part_of = down.id)
  select array(select id from down)
$$;

-- The trash ends what others see of a document, and that of a stack what they
-- see of its parts.
create function app_put_away(p_part uuid) returns boolean language sql stable security definer set search_path = public, pg_temp as $$
  select exists (select 1 from documents where id = app_whole(p_part) and status = 'trashed')
$$;
revoke all on function app_put_away(uuid) from public;
alter function app_put_away(uuid) owner to aktenfuchs_internal;
grant execute on function app_put_away(uuid) to aktenfuchs_app;
alter policy app_read on documents using (
  tenant_id = any ((select app_read_tenants())::uuid[])
  or (status <> 'trashed' and exists (select 1 from document_grants g where g.document_id = documents.id
      and g.target_tenant = any ((select app_read_tenants())::uuid[])) and (status <> 'part' or not app_put_away(id))));
create or replace view visible_documents as
  select d.id, d.tenant_id, d.title, d.correspondent_name, d.tsv from documents d where d.tenant_id = any ((select app_read_tenants())::uuid[])
    or (d.status <> 'trashed' and exists (select 1 from document_grants g where g.document_id = d.id
        and g.target_tenant = any ((select app_read_tenants())::uuid[])) and (d.status <> 'part' or not app_put_away(d.id)));

-- Whoever stops sharing a stack does not want its pages to appear one by one.
-- Somebody who had only some of the pages before keeps these.
create function app_stack_unshared() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
begin
  if exists (select 1 from documents p where p.part_of = new.document_id
      and not exists (select 1 from shares s where s.document_id = p.id and s.target_tenant = new.target_tenant and s.revoked_at is null)) then
    return null;
  end if;
  update shares set revoked_at = new.revoked_at, permission = case when new.permission = 'read' then 'read' else permission end
    where revoked_at is null and target_tenant = new.target_tenant and document_id in (select id from documents where part_of = new.document_id);
  return null;
end $$;
create trigger stack_unshared after update of revoked_at, permission on shares for each row
  when (new.document_id is not null and old.revoked_at is null and (new.revoked_at is not null or old.permission = 'edit' and new.permission = 'read'))
  execute function app_stack_unshared();

-- The same for a tag that shares. If the document has moved or is gone, there is
-- nothing to do: its parts went along.
create function app_stack_untagged() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
begin
  if exists (select 1 from documents where id = old.document_id and tenant_id = old.tenant_id)
      and exists (select 1 from shares where tag_id = old.tag_id and revoked_at is null) then
    delete from document_tags where tag_id = old.tag_id and tenant_id = old.tenant_id and state = 'confirmed'
      and document_id in (select id from documents where part_of = old.document_id);
  end if;
  return null;
end $$;
create trigger stack_untagged after delete on document_tags for each row when (old.state = 'confirmed') execute function app_stack_untagged();
create trigger stack_untagged_too after update of state on document_tags for each row
  when (old.state = 'confirmed' and new.state <> 'confirmed') execute function app_stack_untagged();

-- As in 0001, but whoever joins documents may share the stack with a group that
-- has all of them already, without being in it.
create or replace function app_share_check() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
begin
  if new.document_id is not null and not exists (
      select 1 from documents where id = new.document_id and tenant_id = new.owner_tenant for key share) then -- waits for a move
    raise exception 'only the owner can share a document' using errcode = 'insufficient_privilege';
  end if;
  if app_user() is not null then
    if not new.target_tenant = any (app_read_tenants())
       and not exists (select 1 from tenants where id = new.target_tenant and kind <> 'virtual')
       and not (exists (select 1 from documents where part_of = new.document_id) and not exists (select 1 from documents p where p.part_of = new.document_id
         and not exists (select 1 from shares s where s.document_id = p.id and s.target_tenant = new.target_tenant and s.revoked_at is null))) then
      raise exception 'no such target' using errcode = 'insufficient_privilege';
    end if;
    new.created_by := app_user();
  end if;
  return new;
end $$;

-- As in 0001, but with the parts, which move along.
create or replace function app_lock_handover(p_id uuid, p_key boolean default false) returns void
language plpgsql security definer set search_path = public, pg_temp as $$
declare doc uuid;
begin
  select document_id into doc from handovers where id = p_id and state = 'open'
    and (to_tenant = any (app_edit_tenants()) or from_tenant = any (app_edit_tenants()));
  if not found then return; end if;
  if p_key then
    perform 1 from documents where id = any (app_stacks(array[doc])) order by id for update;
  else
    perform 1 from documents where id = any (app_stacks(array[doc])) order by id for no key update;
  end if;
  perform 1 from handovers where id = p_id for update;
end $$;

-- An archive without AI closes what comes into it, a part because of its stack.
create function app_part_moved() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
begin
  update documents set part_closed = true where id = new.id and part_of is not null and ai_policy = 'none';
  return null;
end $$;
create trigger part_moved after update of tenant_id on documents for each row
  when (old.tenant_id <> new.tenant_id and new.part_of is not null and new.ai_policy <> 'none') execute function app_part_moved();

revoke all on function app_stack_unshared(), app_stack_untagged(), app_part_moved() from public;
alter function app_stack_unshared() owner to aktenfuchs_internal;
alter function app_stack_untagged() owner to aktenfuchs_internal;
alter function app_part_moved() owner to aktenfuchs_internal;

-- As in 0012. An export leaves out the parts of a stack in the trash, so they
-- appear and disappear with it.
create or replace function app_note_changed_documents() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
begin
  insert into document_changes (document_id)
    select n.id from after_update n join before_update o using (id)
    where (n.tenant_id, n.title, n.doc_date, n.added_at, n.filed_at, n.updated_at, n.status, n.ai_policy, n.lang, n.page_count, n.correspondent_name,
        n.category_name, n.category_key, n.has_einvoice, n.missing_attachment, n.processing_error, n.source_kind, n.source, n.original_sha256, n.mime, n.size)
      is distinct from (o.tenant_id, o.title, o.doc_date, o.added_at, o.filed_at, o.updated_at, o.status, o.ai_policy, o.lang, o.page_count, o.correspondent_name,
        o.category_name, o.category_key, o.has_einvoice, o.missing_attachment, o.processing_error, o.source_kind, o.source, o.original_sha256, o.mime, o.size)
    union
    select k.document_id from after_update n join before_update o using (id) join links k on k.target_document_id = n.id
    where (n.tenant_id, n.original_sha256, n.status = 'trashed') is distinct from (o.tenant_id, o.original_sha256, o.status = 'trashed')
    union
    select p.id from after_update n join before_update o using (id) cross join lateral unnest(app_stacks(array[n.id])) p(id)
    where (n.status = 'trashed') is distinct from (o.status = 'trashed') and p.id <> n.id;
  return null;
end $$;
