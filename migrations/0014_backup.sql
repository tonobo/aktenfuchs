-- Backups: a role that may read everything, the state of the backups, and the
-- pause after a restore.
--
-- aktenfuchs_backup reads all rows of all tenants in one transaction and writes
-- only the backup_* tables. Its policy is on every table, and app_protect gives
-- it to new ones; a backup refuses to run if a table lacks it.

do $$
begin
  if not exists (select 1 from pg_roles where rolname = 'aktenfuchs_backup') then
    begin
      create role aktenfuchs_backup nologin;
    exception when duplicate_object or unique_violation then null;
    end;
  end if;
end $$;
grant usage on schema public to aktenfuchs_backup;
grant select on schema_migrations to aktenfuchs_backup;

create or replace function app_protect(tbl regclass) returns void language plpgsql as $$
begin
  execute format('alter table %s enable row level security', tbl);
  execute format('alter table %s force row level security', tbl);
  execute format('create policy internal on %s to aktenfuchs_internal using (true) with check (true)', tbl);
  execute format('create policy backup_read on %s for select to aktenfuchs_backup using (true)', tbl);
  execute format('grant select, insert, update, delete on %s to aktenfuchs_internal', tbl);
  execute format('grant select on %s to aktenfuchs_backup', tbl);
end $$;

---------------------------------------------------------------------------
-- State. None of it is part of a backup.
---------------------------------------------------------------------------

create table backup_targets (
  id            uuid primary key default uuidv7(),
  name          text not null check (name <> ''),
  kind          text not null default 's3' check (kind in ('s3')),
  config        jsonb not null,             -- address, without keys
  secret        bytea not null,             -- sealed access key
  enabled       boolean not null default true,
  allow_unlocked boolean not null default false, -- somebody accepted a target without protection
  -- Locks are made longer when a third is over, so 45 days leave always 30.
  lock_days     integer not null default 90 check (lock_days between 45 and 3650),
  year_lock_days integer check (year_lock_days between 45 and 36500),
  keep_daily    integer not null default 7 check (keep_daily between 1 and 366),
  keep_weekly   integer not null default 5 check (keep_weekly between 0 and 520),
  keep_monthly  integer not null default 12 check (keep_monthly between 0 and 1200),
  hour          smallint not null default 2 check (hour between 0 and 23),
  created_at    timestamptz not null default now(),
  tested_at     timestamptz,
  test          jsonb,                      -- what the last test found
  settings      jsonb,                      -- of the bucket, as they were at the setup
  requested_at  timestamptz,                -- somebody wants a snapshot now
  started_at    timestamptz,
  next_try_at   timestamptz,                -- after a failure
  last_error    text,                       -- in words, without contents
  last_error_at timestamptz,
  last_ok_at    timestamptz,
  checked_at    timestamptz,
  problems      jsonb not null default '[]', -- of the last check: [{check, detail}]
  progress      jsonb
);

-- Key pairs that snapshots are encrypted with. There is one that is not
-- retired. The private half exists only sealed for the recovery keys.
create table backup_pairs (
  id          text primary key,
  public_key  bytea not null,
  signing_key bytea not null,
  signing_secret bytea,                     -- sealed with the secret key; none once retired
  created_at  timestamptz not null default now(),
  retired_at  timestamptz,
  check ((signing_secret is null) = (retired_at is not null))
);
create unique index backup_pairs_current on backup_pairs ((true)) where retired_at is null;

create table backup_recovery_keys (
  id           text primary key,
  name         text not null check (name <> ''),
  public_key   bytea not null,
  created_at   timestamptz not null default now(),
  confirmed_at timestamptz                  -- somebody typed it in again
);
create unique index backup_recovery_keys_name on backup_recovery_keys (lower(name));

create table backup_slots (
  pair_id     text not null references backup_pairs on delete cascade,
  recovery_id text not null references backup_recovery_keys on delete cascade,
  sealed      bytea not null,
  primary key (pair_id, recovery_id)
);

-- Everything stored at a target. A row without stored_at is an upload that may
-- have ended in the middle.
create table backup_objects (
  id           bigint generated always as identity primary key,
  target_id    uuid not null references backup_targets on delete cascade,
  pair_id      text not null references backup_pairs,
  name         text not null,
  content      text,                        -- SHA-256 of the plain content
  file         text,                        -- checksum a stored file should have
  gzip         boolean not null default false,
  size         bigint not null default 0,
  sha256       text,
  plain_size   bigint not null default 0,
  version      text not null default '',
  tag          text not null default '',
  locked_until timestamptz,
  created_at   timestamptz not null default now(),
  stored_at    timestamptz,
  bad          boolean not null default false,
  unique (target_id, name)
);
create index backup_objects_content on backup_objects (target_id, pair_id, content) where stored_at is not null;
create index backup_objects_file on backup_objects (target_id, pair_id, file) where file is not null;

create table backup_snapshots (
  target_id    uuid not null references backup_targets on delete cascade,
  id           text not null,
  pair_id      text not null references backup_pairs,
  created_at   timestamptz not null,
  yearly       boolean not null default false,
  sha256       text not null,               -- of the manifest
  size         bigint not null,
  version      text not null default '',
  locked_until timestamptz,
  objects      bigint[] not null,           -- ids of backup_objects, sorted
  bytes        bigint not null,             -- of all objects
  added_bytes  bigint not null,             -- of new objects
  documents    integer not null,
  files        integer not null,
  damaged      integer not null default 0,  -- files that were damaged already
  trashed      integer not null default 0,
  removed_files integer not null default 0, -- since the snapshot before
  changed_documents integer not null default 0,
  unusual      text,                        -- why the changes since then look like an attack
  proof_hash   text not null,
  proved_at    timestamptz,                 -- somebody opened it with a recovery key
  checked_at   timestamptz,
  bad          boolean not null default false,
  primary key (target_id, id)
);

-- One run at a time, whoever starts it.
create table backup_lease (
  only_one     boolean primary key default true check (only_one),
  holder       text,
  locked_until timestamptz
);
insert into backup_lease default values;

-- A row means that this database was restored. Until somebody resumes, nothing
-- fetches or sends: the old installation may still run.
create table restore_state (
  only_one    boolean primary key default true check (only_one),
  snapshot    text not null,
  restored_at timestamptz not null default now(),
  resumed_at  timestamptz
);

do $$
declare t text;
begin
  foreach t in array array['backup_targets', 'backup_pairs', 'backup_recovery_keys', 'backup_slots', 'backup_objects',
                           'backup_snapshots', 'backup_lease', 'restore_state'] loop
    perform app_protect(t::regclass);
    execute format('grant select, insert, update, delete on %I to aktenfuchs_backup', t);
    execute format('create policy backup_write on %I to aktenfuchs_backup using (true) with check (true)', t);
  end loop;
end $$;

create function app_paused() returns boolean language sql stable security definer set search_path = public, pg_temp as $$
  select exists (select 1 from restore_state where resumed_at is null)
$$;
revoke all on function app_paused() from public;
alter function app_paused() owner to aktenfuchs_internal;
grant execute on function app_paused() to aktenfuchs_jobs, aktenfuchs_ingress, aktenfuchs_backup;

---------------------------------------------------------------------------
-- Existing tables. A policy needs a lock that also keeps readers out. If one of
-- them is in the way, everything is let go and tried again, so that nobody waits
-- behind this for long.
---------------------------------------------------------------------------

do $$
declare
  tables text;
  t regclass;
  old_timeout text := current_setting('lock_timeout');
begin
  select string_agg(c.oid::regclass::text, ', ' order by c.relname) into tables from pg_class c
    where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p') and c.relname <> 'schema_migrations'
    and not exists (select 1 from pg_policy p where p.polrelid = c.oid and p.polname = 'backup_read');
  for attempt in 1..60 loop
    begin
      perform set_config('lock_timeout', '1s', true);
      execute 'lock table ' || tables || ' in access exclusive mode';
      foreach t in array string_to_array(tables, ', ')::regclass[] loop
        execute format('create policy backup_read on %s for select to aktenfuchs_backup using (true)', t);
        execute format('grant select on %s to aktenfuchs_backup', t);
      end loop;
      -- Only claiming needs an update, so these stop new work and nothing else.
      create policy paused on channel_polls as restrictive for update to aktenfuchs_ingress
        using (not (select app_paused())) with check (true);
      create policy paused on jobs as restrictive for update to aktenfuchs_jobs
        using (kind not in ('webhook', 'firefly.match', 'push.send') or not (select app_paused())) with check (true);
      create policy paused on periodic as restrictive for update to aktenfuchs_jobs
        using (name not in ('deadlines.remind', 'firefly.scan') or not (select app_paused())) with check (true);
      exit;
    exception when lock_not_available or deadlock_detected then
      if attempt = 60 then
        raise exception 'a table is in use for too long; end the query or the dump that holds it and migrate again';
      end if;
      perform pg_sleep(0.5 + random());
    end;
  end loop;
  perform set_config('lock_timeout', old_timeout, true);
end $$;

---------------------------------------------------------------------------
-- Metrics
---------------------------------------------------------------------------

create view metrics_backup as
  select t.id,
    extract(epoch from coalesce(t.last_ok_at, t.created_at))::float8 as last_ok,
    extract(epoch from coalesce(t.checked_at, t.created_at))::float8 as checked,
    extract(epoch from coalesce((select max(s.proved_at) from backup_snapshots s where s.target_id = t.id), t.created_at))::float8 as proved,
    coalesce((t.test ->> 'holds')::boolean, false) as protected,
    (select count(*) from backup_snapshots s where s.target_id = t.id) as snapshots,
    (select coalesce(sum(o.size), 0)::bigint from backup_objects o where o.target_id = t.id and o.stored_at is not null) as bytes,
    t.problems
  from backup_targets t where t.enabled;
alter view metrics_backup owner to aktenfuchs_internal;
grant select on metrics_backup to aktenfuchs_metrics;
