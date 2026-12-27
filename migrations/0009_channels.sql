-- Channels: who polls which mailbox or folder, and watch folders of their own.

-- When a channel is due and which process works on it. The lease makes several
-- ingest processes safe: a channel is polled by one at a time, and if that one
-- dies, another takes over when the lease ends.
create table channel_polls (
  channel_id   uuid primary key references channels on delete cascade,
  next_at      timestamptz not null default now(),
  failures     integer not null default 0, -- in a row, for the pause
  worker       text,
  claimed_at   timestamptz,
  locked_until timestamptz
);
create index channel_polls_due on channel_polls (next_at);
select app_protect('channel_polls');
grant select, update on channel_polls to aktenfuchs_ingress;
create policy ingress on channel_polls to aktenfuchs_ingress using (true) with check (true);

-- After the server has renumbered a mailbox, mails are known by Message-ID.
create index mail_seen_message on mail_seen (channel_id, message_id) where message_id is not null;

-- A new or changed channel is due at once.
create function app_channel_due() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
begin
  if new.kind in ('imap', 'jmap', 'watch') then
    insert into channel_polls (channel_id) values (new.id)
      on conflict (channel_id) do update set next_at = clock_timestamp(), failures = 0;
  end if;
  return null;
end $$;
revoke all on function app_channel_due() from public;
alter function app_channel_due() owner to aktenfuchs_internal;
create trigger channel_due after insert or update of config, secret, enabled on channels
  for each row execute function app_channel_due();
insert into channel_polls (channel_id) select id from channels where kind in ('imap', 'jmap', 'watch');

-- Everybody who manages a tenant can enter a path. Without this check they
-- could enter the folder of somebody else, or one above or below it.
create function app_channel_path() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
declare p text := lower(new.config ->> 'path') || '/';
begin
  if new.kind = 'watch' then
    perform pg_advisory_xact_lock(hashtextextended('app_channel_path', 0));
    if exists (select 1 from channels c where c.kind = 'watch' and c.id <> new.id
               and (starts_with(lower(c.config ->> 'path') || '/', p) or starts_with(p, lower(c.config ->> 'path') || '/'))) then
      raise exception 'the folder belongs to another channel' using errcode = 'unique_violation';
    end if;
  end if;
  return new;
end $$;
revoke all on function app_channel_path() from public;
alter function app_channel_path() owner to aktenfuchs_internal;
create trigger channel_path before insert or update of config, kind on channels
  for each row execute function app_channel_path();

-- An address belongs to its first owner for good, also when the channel is
-- deleted: a printer may still send there. Only a hash is kept, which outlives
-- the tenant, and nobody but the trigger sees it.
create table channel_addresses (
  address_hash bytea primary key,
  tenant_id    uuid not null -- no foreign key on purpose
);
select app_protect('channel_addresses');
create function app_channel_address() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
declare h bytea := sha256(convert_to(new.address, 'UTF8'));
begin
  if h is not null then
    insert into channel_addresses values (h, new.tenant_id) on conflict do nothing;
    if exists (select 1 from channel_addresses a where a.address_hash = h and a.tenant_id <> new.tenant_id) then
      raise exception 'the address belonged to somebody else' using errcode = 'unique_violation';
    end if;
  end if;
  return new;
end $$;
revoke all on function app_channel_address() from public;
alter function app_channel_address() owner to aktenfuchs_internal;
create trigger channel_address before insert or update of address, tenant_id on channels
  for each row execute function app_channel_address();
insert into channel_addresses select sha256(convert_to(address, 'UTF8')), tenant_id from channels where address is not null;
