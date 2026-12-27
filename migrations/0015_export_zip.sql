-- Exports as ZIP files, on request with a file for each year.

do $$
declare name text;
begin
  select conname into strict name from pg_constraint
    where conrelid = 'exports'::regclass and contype = 'c' and pg_get_constraintdef(oid) like '%iso%';
  execute format('alter table exports drop constraint %I', name);
end $$;

alter table exports
  add constraint exports_format_check check (format in ('zip', 'tar', 'iso')),
  add column by_year boolean not null default false;

-- The years of the documents in it. Empty volumes and older ones have none.
alter table export_volumes
  add column from_year smallint,
  add column to_year smallint;
