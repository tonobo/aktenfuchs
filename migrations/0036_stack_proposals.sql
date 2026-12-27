-- Stacks that aktenfuchs has found: those it asks about, and those it has joined
-- itself.
create table stack_proposals (
  id         uuid primary key default uuidv7(),
  tenant_id  uuid not null references tenants on delete cascade,
  documents  uuid[] not null check (cardinality(documents) > 1), -- in order; some may be gone or elsewhere by now
  missing    integer[] not null default '{}', -- printed page numbers that nobody has
  state      text not null default 'open' check (state in ('open', 'joined')),
  whole      uuid references documents on delete cascade, -- what was made of them
  created_at timestamptz not null default now()
);
create unique index stack_proposals_open on stack_proposals (tenant_id, documents) where state = 'open';
create index stack_proposals_tenant on stack_proposals (tenant_id, state);
create index stack_proposals_whole on stack_proposals (whole) where whole is not null;
select app_protect_tenant_table('stack_proposals');

-- Documents that are no stack, because somebody has said so, or has taken them
-- apart. It stays with the documents wherever they go.
create table stack_refusals (
  refusal     uuid not null,
  document_id uuid not null references documents on delete cascade,
  size        integer not null, -- how many documents it was about; some may be gone or elsewhere by now
  primary key (refusal, document_id)
);
create index stack_refusals_document on stack_refusals (document_id);
select app_protect_document_table('stack_refusals');

-- A stack of filed documents is filed as well, once it has been read.
alter table document_ingest add column file_after boolean not null default false;

-- An export has the refusals.
create trigger z_changed_insert after insert on stack_refusals referencing new table as changed for each statement execute function app_note_changes();
create trigger z_changed_delete after delete on stack_refusals referencing old table as changed for each statement execute function app_note_changes();
