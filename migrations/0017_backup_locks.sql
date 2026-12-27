-- Backups: what the target says about its locks, the archives of a run that
-- failed, and whether there should be a backup at all.
--
-- Only tables of backups change, and each change is one of the catalog.

set local lock_timeout = '5s';

-- When the lock was last read back from the target. locked_until is what the
-- target said then, not what it was asked for.
alter table backup_objects add column lock_checked_at timestamptz;
alter table backup_snapshots add column lock_checked_at timestamptz;

-- Part of a yearly archive that is complete for one tenant, so that the next
-- attempt can use it: {year, tenant, filename, documents, damaged}.
alter table backup_objects add column archive jsonb;

alter table backup_targets
  add column shortest_lock timestamptz, -- of everything that is needed, at the last check
  add column lock_lost_at timestamptz,  -- when a lock was last found shorter than it was
  add column lock_lost text;

-- Somebody has set up a backup and has not said that there shall be none any
-- more. Without a target this is an alarm that does not end by itself.
alter table backup_lease add column expected boolean not null default false;
update backup_lease set expected = exists (select 1 from backup_targets);

-- A target that is switched off stays in the metrics: its backup gets old, too.
create or replace view metrics_backup as
  select t.id,
    extract(epoch from coalesce(t.last_ok_at, t.created_at))::float8 as last_ok,
    extract(epoch from coalesce(t.checked_at, t.created_at))::float8 as checked,
    extract(epoch from coalesce((select max(s.proved_at) from backup_snapshots s where s.target_id = t.id), t.created_at))::float8 as proved,
    coalesce((t.test ->> 'holds')::boolean, false) as protected,
    (select count(*) from backup_snapshots s where s.target_id = t.id) as snapshots,
    (select coalesce(sum(o.size), 0)::bigint from backup_objects o where o.target_id = t.id and o.stored_at is not null) as bytes,
    t.problems,
    t.enabled,
    extract(epoch from t.shortest_lock)::float8 as shortest_lock,
    t.last_error is not null as failing
  from backup_targets t;

create view metrics_backup_expected as select expected from backup_lease;
create view metrics_periodic as select name, last_error is not null as failing from periodic;
alter view metrics_backup_expected owner to aktenfuchs_internal;
alter view metrics_periodic owner to aktenfuchs_internal;
grant select on metrics_backup_expected, metrics_periodic to aktenfuchs_metrics;
