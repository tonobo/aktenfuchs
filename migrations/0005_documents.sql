-- Documents, tenants and sharing: steps that need more than the caller's rights.

-- Deletes a document from the trash for good, with the files nobody else uses.
-- Editors may do this, while app_delete_orphan_blobs is for admins and spares
-- fresh files.
create function app_delete_document(p_id uuid) returns void
language plpgsql security definer set search_path = public, pg_temp as $$
declare
  owner uuid;
  files record;
  f record;
begin
  select tenant_id into owner from documents
    where id = p_id and status = 'trashed' and tenant_id = any (app_edit_tenants()) for update;
  if not found then raise exception 'no such document in the trash' using errcode = 'no_data_found'; end if;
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

-- Who accepts a handover does not know whom the document was shared with. They
-- lose it, so they are told while the grants are still there.
create function app_handover_accepted() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
begin
  insert into events (type, tenant_id, document_id, audience, data)
    select 'document', new.from_tenant, d.id,
      array(select new.from_tenant union select g.target_tenant from document_grants g where g.document_id = d.id),
      jsonb_build_object('id', d.id, 'status', d.status, 'step', coalesce(d.processing_step, ''))
    from documents d where d.id = new.document_id;
  return null;
end $$;
create trigger handover_accepted after update of state on handovers for each row
  when (old.state = 'open' and new.state = 'accepted') execute function app_handover_accepted();

-- Two changes of memberships are made by people outside the tenant, who cannot
-- publish its events: an instance admin sets up a person without login, and
-- somebody declines an invitation.
create function app_membership_news() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
begin
  insert into events (type, tenant_id, user_id, audience) values ('membership', new.tenant_id,
    case when new.state = 'active' then new.user_id end, array[new.tenant_id]);
  return null;
end $$;
create trigger membership_named after insert on memberships for each row
  when (new.state = 'active' and app_is_request() and new.user_id is distinct from app_user())
  execute function app_membership_news();
create trigger membership_declined after update of state on memberships for each row
  when (old.state = 'pending' and new.state = 'declined') execute function app_membership_news();

-- What is shared, by name, for both sides. The recipient sees neither the
-- owner's channels nor a tag without documents.
create function app_share_names() returns table (share_id uuid, name text)
language sql stable security definer set search_path = public, pg_temp as $$
  select s.id, coalesce(t.name, c.name) from shares s
    left join tags t on t.id = s.tag_id left join channels c on c.id = s.channel_id
  where s.revoked_at is null and s.document_id is null
    and (s.owner_tenant = any (app_read_tenants()) or s.target_tenant = any (app_read_tenants()))
$$;

-- When tags are merged, channels go on with the remaining one. Editors may
-- merge tags, but only admins see to channels.
create function app_replace_default_tag(p_from uuid, p_into uuid) returns void
language plpgsql security definer set search_path = public, pg_temp as $$
declare owner uuid;
begin
  select a.tenant_id into owner from tags a join tags b on b.tenant_id = a.tenant_id
    where a.id = p_from and b.id = p_into and a.tenant_id = any (app_edit_tenants());
  if not found then raise exception 'no such tags' using errcode = 'no_data_found'; end if;
  update channels set default_tag_ids = case when p_into = any (default_tag_ids) then array_remove(default_tag_ids, p_from)
      else array_replace(default_tag_ids, p_from, p_into) end
    where tenant_id = owner and p_from = any (default_tag_ids);
end $$;

-- How much somebody has sent to others in the current hour: shares, invitations
-- and offers, and apart from that how often many documents at once.
create table sent (
  user_id uuid primary key references users on delete cascade,
  since   timestamptz not null default now(),
  n       integer not null default 0,
  bulk    integer not null default 0
);
select app_protect('sent');

-- Counts p_n more, or one bulk call, and returns the sum of the hour; 0 for
-- jobs. The row stays locked, so call it last in a transaction.
create function app_count_sent(p_n integer, p_bulk boolean default false) returns integer
language plpgsql security definer set search_path = public, pg_temp as $$
declare total integer := 0;
begin
  if p_n is null or p_n < 0 or p_bulk is null then
    raise exception 'cannot be counted' using errcode = 'insufficient_privilege';
  end if;
  if app_user() is not null then
    insert into sent (user_id) values (app_user()) on conflict (user_id) do nothing;
    update sent set since = now(), n = 0, bulk = 0 where user_id = app_user() and since <= now() - interval '1 hour';
    update sent set n = n + case when p_bulk then 0 else p_n end, bulk = bulk + p_bulk::int
      where user_id = app_user() returning case when p_bulk then bulk else n end into total;
  end if;
  return total;
end $$;

do $$
declare f regprocedure;
begin
  foreach f in array array['app_delete_document(uuid)', 'app_handover_accepted()', 'app_membership_news()',
                           'app_share_names()', 'app_replace_default_tag(uuid, uuid)', 'app_count_sent(integer, boolean)']::regprocedure[] loop
    execute format('revoke all on function %s from public', f);
    execute format('alter function %s owner to aktenfuchs_internal', f);
  end loop;
end $$;
grant execute on function app_delete_document(uuid), app_share_names(), app_replace_default_tag(uuid, uuid), app_count_sent(integer, boolean) to aktenfuchs_app;
