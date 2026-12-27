-- Core schema of aktenfuchs: all tables, roles and row-level security.
--
-- How isolation works
--   * Requests run as role aktenfuchs_app with the settings app.user_id,
--     app.read_tenants, app.edit_tenants and app.admin_tenants, all local to the
--     transaction. Without them every table looks empty.
--   * A document is visible when its tenant is readable or when document_grants
--     has a row for a readable tenant. Child tables ask "documents", so its
--     policy decides.
--   * Foreign keys and SECURITY DEFINER functions bypass row-level security. A
--     column that names a row of another table therefore has a composite key with
--     tenant_id or a check in the policy, or ids could be probed.
--   * Flows without a tenant use one narrow role each (_jobs, _ingress, _auth,
--     _events, _metrics).
--   * aktenfuchs_internal owns the SECURITY DEFINER functions. It has a policy on
--     every table, so nothing here needs a superuser or BYPASSRLS.
--
-- New tables: create them, then call app_protect_tenant_table or
-- app_protect_document_table. See docs/architecture.md.

create extension if not exists vector;
create extension if not exists pg_trgm;

-- Roles are shared by the whole cluster, so another database may be creating
-- them at the same moment.
do $$
declare r text;
begin
  foreach r in array array['aktenfuchs_internal', 'aktenfuchs_app', 'aktenfuchs_jobs', 'aktenfuchs_ingress',
                           'aktenfuchs_auth', 'aktenfuchs_events', 'aktenfuchs_metrics'] loop
    if not exists (select 1 from pg_roles where rolname = r) then
      begin
        execute format('create role %I nologin', r);
      exception when duplicate_object or unique_violation then null;
      end;
    end if;
  end loop;
  -- The migration role hands functions over to aktenfuchs_internal and may
  -- rewrite rows in later migrations through its policies.
  if not pg_has_role(current_user, 'aktenfuchs_internal', 'USAGE')
     or not pg_has_role(current_user, 'aktenfuchs_internal', 'SET') then
    execute format('grant aktenfuchs_internal to %I with inherit true, set true', current_user);
  end if;
end $$;

grant usage on schema public to aktenfuchs_app, aktenfuchs_jobs, aktenfuchs_ingress, aktenfuchs_auth,
  aktenfuchs_events, aktenfuchs_metrics;
grant usage, create on schema public to aktenfuchs_internal;
alter default privileges in schema public grant select, insert, update, delete on tables to aktenfuchs_internal;
alter default privileges in schema public grant usage, select on sequences to aktenfuchs_internal;

---------------------------------------------------------------------------
-- Context
---------------------------------------------------------------------------

-- A setting that was once set in a session reads as '' afterwards, not null.
create function app_user() returns uuid language sql stable parallel safe
  return nullif(current_setting('app.user_id', true), '')::uuid;
create function app_read_tenants() returns uuid[] language sql stable parallel safe
  return coalesce(string_to_array(nullif(current_setting('app.read_tenants', true), ''), ',')::uuid[], '{}'::uuid[]);
create function app_edit_tenants() returns uuid[] language sql stable parallel safe
  return coalesce(string_to_array(nullif(current_setting('app.edit_tenants', true), ''), ',')::uuid[], '{}'::uuid[]);
create function app_admin_tenants() returns uuid[] language sql stable parallel safe
  return coalesce(string_to_array(nullif(current_setting('app.admin_tenants', true), ''), ',')::uuid[], '{}'::uuid[]);

-- True for requests and jobs acting for tenants, also inside SECURITY DEFINER
-- functions, where current_user is aktenfuchs_internal.
create function app_is_request() returns boolean language sql stable parallel safe
  return current_setting('role', true) = 'aktenfuchs_app';

create function app_regconfig(lang text) returns regconfig language sql immutable parallel safe
  return case lang when 'en' then 'pg_catalog.english'::regconfig else 'pg_catalog.german'::regconfig end;

---------------------------------------------------------------------------
-- Users and tenants
---------------------------------------------------------------------------

create table users (
  id          uuid primary key default uuidv7(),
  name        text not null check (name <> ''),
  email       text not null check (email = lower(email) and email <> ''),
  locale      text not null default 'de' check (locale in ('de', 'en')),
  theme       text not null default 'system' check (theme in ('system', 'light', 'dark')),
  mascot      text not null default 'full' check (mascot in ('full', 'quiet', 'off')),
  is_admin    boolean not null default false,
  disabled_at timestamptz,
  created_at  timestamptz not null default now()
);
create unique index users_email on users (email);

create table user_passwords (
  user_id    uuid primary key references users on delete cascade,
  hash       text not null,
  updated_at timestamptz not null default now()
);

create table user_identities (
  issuer     text not null,
  subject    text not null,
  user_id    uuid not null references users on delete cascade,
  created_at timestamptz not null default now(),
  primary key (issuer, subject)
);
create index user_identities_user on user_identities (user_id);

create table sessions (
  token_hash   text primary key,
  user_id      uuid not null references users on delete cascade,
  created_at   timestamptz not null default now(),
  last_seen_at timestamptz not null default now(),
  expires_at   timestamptz not null
);
create index sessions_user on sessions (user_id);
create index sessions_expires on sessions (expires_at);

create table login_attempts (
  key          text not null,
  attempted_at timestamptz not null default clock_timestamp()
);
create index login_attempts_key on login_attempts (key, attempted_at);

create table tenants (
  id                uuid primary key default uuidv7(),
  kind              text not null check (kind in ('person', 'business', 'virtual')),
  name              text not null check (name <> ''),
  color             text not null default '#d97706',
  user_id           uuid unique references users on delete restrict, -- the person's login, if any
  ai_policy_default text not null default 'standard' check (ai_policy_default in ('standard', 'none')),
  created_at        timestamptz not null default now(),
  check (user_id is null or kind = 'person')
);

create table memberships (
  tenant_id  uuid not null references tenants on delete cascade,
  user_id    uuid not null references users on delete cascade,
  role       text not null check (role in ('viewer', 'editor', 'admin')),
  state      text not null default 'pending' check (state in ('pending', 'active', 'declined')),
  source     text not null default 'user' check (source in ('user', 'oidc', 'import')),
  created_at timestamptz not null default now(),
  primary key (tenant_id, user_id)
);
create index memberships_user on memberships (user_id);

---------------------------------------------------------------------------
-- Vocabulary, channels, passwords
---------------------------------------------------------------------------

create table tags (
  id         uuid primary key default uuidv7(),
  tenant_id  uuid not null references tenants on delete cascade,
  parent_id  uuid,
  name       text not null check (name <> ''),
  color      text not null default '#a8a29e',
  created_at timestamptz not null default now(),
  unique (tenant_id, id),
  foreign key (tenant_id, parent_id) references tags (tenant_id, id) on delete set null (parent_id),
  check (parent_id <> id)
);
create unique index tags_name on tags (tenant_id, lower(name));

create table correspondents (
  id            uuid primary key default uuidv7(),
  tenant_id     uuid not null references tenants on delete cascade,
  name          text not null check (name <> ''),
  aliases       text[] not null default '{}',
  email_domains text[] not null default '{}',
  ibans         text[] not null default '{}',
  created_at    timestamptz not null default now(),
  unique (tenant_id, id)
);
create unique index correspondents_name on correspondents (tenant_id, lower(name));

create table categories (
  id         uuid primary key default uuidv7(),
  tenant_id  uuid not null references tenants on delete cascade,
  key        text, -- set for built-in ones, the UI translates it
  name       text not null check (name <> ''),
  color      text not null default '#a8a29e',
  created_at timestamptz not null default now(),
  unique (tenant_id, id),
  unique (tenant_id, key)
);
create unique index categories_name on categories (tenant_id, lower(name));

create table channels (
  id              uuid primary key default uuidv7(),
  tenant_id       uuid not null references tenants on delete cascade,
  kind            text not null check (kind in ('smtp', 'jmap', 'imap', 'watch', 'escl', 'upload', 'import')),
  name            text not null,
  address         text check (address = lower(address) and address <> ''), -- recipient of kind smtp
  enabled         boolean not null default true,
  ai_policy       text not null default 'standard' check (ai_policy in ('standard', 'none')),
  default_tag_ids uuid[] not null default '{}', -- may name deleted tags, join when reading
  auto_file       text not null default 'off' check (auto_file in ('off', 'confident', 'always')),
  config          jsonb not null default '{}',
  secret          bytea,                        -- sealed, never returned
  state           jsonb not null default '{}',  -- fetch cursors
  last_ok_at      timestamptz,
  last_error      text,
  created_at      timestamptz not null default now(),
  unique (tenant_id, id)
);
create unique index channels_address on channels (address) where address is not null;
create unique index channels_one_upload on channels (tenant_id) where kind = 'upload';

create table pdf_passwords (
  id         uuid primary key default uuidv7(),
  tenant_id  uuid not null references tenants on delete cascade,
  label      text not null,
  secret     bytea not null,
  created_at timestamptz not null default now()
);
create index pdf_passwords_tenant on pdf_passwords (tenant_id);

---------------------------------------------------------------------------
-- Blobs
---------------------------------------------------------------------------

create table blobs (
  tenant_id  uuid not null references tenants on delete cascade,
  sha256     text not null check (sha256 ~ '^[0-9a-f]{64}$'),
  size       bigint not null check (size >= 0),
  created_at timestamptz not null default now(),
  touched_at timestamptz not null default now(), -- last Put, protects against the orphan sweep
  primary key (tenant_id, sha256)
);

create table blob_chunks (
  tenant_id uuid not null,
  sha256    text not null,
  idx       integer not null check (idx >= 0),
  data      bytea not null check (octet_length(data) <= 1048576),
  primary key (tenant_id, sha256, idx),
  foreign key (tenant_id, sha256) references blobs on delete cascade
);
alter table blob_chunks alter column data set storage external;

---------------------------------------------------------------------------
-- Documents
---------------------------------------------------------------------------

create table documents (
  id                 uuid primary key default uuidv7(),
  tenant_id          uuid not null references tenants on delete restrict,
  channel_id         uuid,
  ai_policy          text not null default 'standard' check (ai_policy in ('standard', 'none')),
  title              text not null default '',
  doc_date           date,
  lang               text check (lang in ('de', 'en')),
  status             text not null default 'processing' check (status in ('processing', 'inbox', 'filed', 'trashed')),
  trashed_from       text check (trashed_from in ('processing', 'inbox', 'filed')), -- status to restore
  added_at           timestamptz not null default now(),
  filed_at           timestamptz,
  trashed_at         timestamptz,
  updated_at         timestamptz not null default now(),
  created_by         uuid references users on delete set null,
  page_count         integer not null default 0,
  mime               text not null default 'application/octet-stream', -- of the original
  size               bigint not null default 0,
  original_sha256    text check (original_sha256 ~ '^[0-9a-f]{64}$'),
  -- Name columns are kept in step by triggers, so that a grantee can see them
  -- without seeing the owner's lists. Writing correspondent_name alone finds or
  -- creates the correspondent in the owner's tenant.
  correspondent_id   uuid,
  correspondent_name text,
  category_id        uuid,
  category_name      text,
  category_key       text,
  tag_names          text not null default '', -- confirmed owner tags, for search
  source_kind        text not null default 'upload'
    check (source_kind in ('upload', 'share_target', 'camera', 'mail', 'smtp', 'watch', 'escl', 'import')),
  source             jsonb not null default '{}', -- channelName, from, subject, messageId, filename
  processing_step    text,
  processing_error   text,
  has_einvoice       boolean not null default false,
  missing_attachment boolean not null default false,
  duplicate_of       uuid,
  tsv                tsvector not null default '',
  unique (tenant_id, id),
  foreign key (tenant_id, channel_id) references channels (tenant_id, id) on delete set null (channel_id),
  foreign key (tenant_id, correspondent_id) references correspondents (tenant_id, id) on delete set null (correspondent_id),
  foreign key (tenant_id, category_id) references categories (tenant_id, id) on delete set null (category_id),
  foreign key (tenant_id, duplicate_of) references documents (tenant_id, id) on delete set null (duplicate_of)
);
-- One document per file and tenant: the idempotency key of every import.
create unique index documents_original on documents (tenant_id, original_sha256) where original_sha256 is not null;
create index documents_added on documents (tenant_id, status, added_at desc);
create index documents_date on documents (tenant_id, doc_date desc);
create index documents_channel on documents (channel_id);
create index documents_correspondent on documents (tenant_id, correspondent_id);
create index documents_category on documents (tenant_id, category_id);
create index documents_duplicate on documents (duplicate_of) where duplicate_of is not null;
create index documents_tsv on documents using gin (tsv);
create index documents_title_trgm on documents using gin (title gin_trgm_ops);
create index documents_correspondent_trgm on documents using gin (correspondent_name gin_trgm_ops);

-- Every arrival of the file, the first one included.
create table document_origins (
  id          uuid primary key default uuidv7(),
  document_id uuid not null references documents on delete cascade,
  channel_id  uuid references channels on delete set null,
  source_kind text not null,
  source      jsonb not null default '{}',
  arrived_at  timestamptz not null default now()
);
create index document_origins_document on document_origins (document_id);

create table document_files (
  id          uuid primary key default uuidv7(),
  tenant_id   uuid not null,
  document_id uuid not null,
  role        text not null check (role in ('original', 'archive', 'rendered', 'thumbnail', 'page_image')),
  version     integer not null default 1,
  page        integer not null default 0, -- for page_image
  sha256      text not null,
  mime        text not null,
  size        bigint not null,
  filename    text not null default '',
  created_at  timestamptz not null default now(),
  unique (document_id, role, version, page),
  foreign key (tenant_id, document_id) references documents (tenant_id, id) on update cascade on delete cascade,
  foreign key (tenant_id, sha256) references blobs (tenant_id, sha256)
);
create index document_files_blob on document_files (tenant_id, sha256);

create table pages (
  document_id uuid not null references documents on delete cascade,
  n           integer not null check (n > 0),
  text        text not null,
  source      text not null check (source in ('pdf_text', 'mistral_ocr', 'tesseract', 'import', 'einvoice', 'mail', 'text')),
  confidence  real,
  -- Text of the mail that a document came with, which can be private: only the
  -- owner's side reads it, whomever the document is shared with. Set by trigger.
  owner_only  boolean not null default false,
  primary key (document_id, n)
);

create table chunks (
  id          uuid primary key default uuidv7(),
  tenant_id   uuid not null,
  document_id uuid not null,
  idx         integer not null,
  page_from   integer not null default 1,
  page_to     integer not null default 1,
  text        text not null,
  tsv         tsvector not null default '', -- set by trigger: language of the document plus "simple"
  embedding   vector(1024),
  embed_model text,
  owner_only  boolean not null default false, -- made of such pages, and of no others
  unique (document_id, idx),
  foreign key (tenant_id, document_id) references documents (tenant_id, id) on update cascade on delete cascade
);
create index chunks_tenant on chunks (tenant_id, document_id);
create index chunks_tsv on chunks using gin (tsv);
create index chunks_embedding on chunks using hnsw (embedding vector_cosine_ops);

create table facts (
  id          uuid primary key default uuidv7(),
  document_id uuid not null references documents on delete cascade,
  key         text not null check (key <> ''),
  type        text not null check (type in ('money', 'date', 'text', 'number', 'iban')),
  value       text not null, -- canonical: 89.90, 2025-01-31, IBAN without spaces
  currency    text,
  source      text not null check (source in ('einvoice', 'ai', 'user', 'import', 'local')),
  confidence  real not null default 1 check (confidence between 0 and 1),
  -- Set by trigger from value.
  num         numeric,
  date        date,
  norm        text not null default '',
  created_at  timestamptz not null default now(),
  unique (document_id, key)
);
create index facts_num on facts (key, num) where num is not null;
create index facts_date on facts (key, date) where date is not null;
create index facts_norm_trgm on facts using gin (norm gin_trgm_ops);

create table links (
  id                 uuid primary key default uuidv7(),
  document_id        uuid not null references documents on delete cascade,
  kind               text not null check (kind in ('document', 'url', 'firefly', 'mail')),
  target_document_id uuid references documents on delete cascade,
  target_id          text, -- id in the other system
  title              text not null default '',
  url                text,
  created_at         timestamptz not null default now(),
  check ((kind = 'document') = (target_document_id is not null))
);
create index links_document on links (document_id);
create index links_target on links (target_document_id) where target_document_id is not null;

create table document_suggestions (
  id            uuid primary key default uuidv7(),
  document_id   uuid not null references documents on delete cascade,
  kind          text not null check (kind in ('share', 'owner', 'auto_file_skipped')),
  target_tenant uuid references tenants on delete cascade,
  reason        text not null default '',
  state         text not null default 'open' check (state in ('open', 'done', 'dismissed')),
  created_at    timestamptz not null default now(),
  unique nulls not distinct (document_id, kind, target_tenant)
);

-- tenant_id is the tenant the tag belongs to. If it is not the document's owner,
-- the row is an overlay only that tenant sees, and it never shares anything.
create table document_tags (
  tenant_id   uuid not null,
  document_id uuid not null references documents on delete cascade,
  tag_id      uuid not null,
  state       text not null default 'confirmed' check (state in ('suggested', 'confirmed')),
  source      text not null default 'user' check (source in ('user', 'ai', 'channel', 'import')),
  -- Set when filing turned a suggestion into a confirmed tag, so that "unfile"
  -- can turn exactly these back. Cleared when a person sets the tag.
  confirmed_by_filing boolean not null default false,
  created_at  timestamptz not null default now(),
  primary key (document_id, tag_id),
  check (not confirmed_by_filing or state = 'confirmed'),
  foreign key (tenant_id, tag_id) references tags (tenant_id, id) on delete cascade
);
create index document_tags_tag on document_tags (tag_id, document_id);

-- A recipient's own category on a shared document. The owner's is on documents.
create table document_categories (
  tenant_id   uuid not null,
  document_id uuid not null references documents on delete cascade,
  category_id uuid not null,
  primary key (tenant_id, document_id),
  foreign key (tenant_id, category_id) references categories (tenant_id, id) on delete cascade
);
create index document_categories_document on document_categories (document_id);
create index document_categories_category on document_categories (tenant_id, category_id);

---------------------------------------------------------------------------
-- Sharing
---------------------------------------------------------------------------

create table shares (
  id            uuid primary key default uuidv7(),
  owner_tenant  uuid not null references tenants on delete cascade,
  document_id   uuid references documents on delete cascade,
  tag_id        uuid,
  channel_id    uuid,
  target_tenant uuid not null references tenants on delete cascade,
  permission    text not null default 'read' check (permission in ('read', 'edit')),
  created_by    uuid references users on delete set null,
  created_at    timestamptz not null default now(),
  revoked_at    timestamptz,
  check (num_nonnulls(document_id, tag_id, channel_id) = 1),
  check (owner_tenant <> target_tenant),
  foreign key (owner_tenant, tag_id) references tags (tenant_id, id) on delete cascade,
  foreign key (owner_tenant, channel_id) references channels (tenant_id, id) on delete cascade
);
-- With the owner, so that a row left over from an old owner blocks nobody.
create unique index shares_active on shares (owner_tenant, coalesce(document_id, tag_id, channel_id), target_tenant) where revoked_at is null;
create index shares_owner on shares (owner_tenant);
create index shares_target on shares (target_tenant);
create index shares_document on shares (document_id) where document_id is not null;
create index shares_tag on shares (tag_id) where tag_id is not null;
create index shares_channel on shares (channel_id) where channel_id is not null;

-- Resolved shares, one row per document and share. Written by triggers only.
create table document_grants (
  document_id   uuid not null references documents on delete cascade,
  share_id      uuid not null references shares on delete cascade,
  owner_tenant  uuid not null,
  target_tenant uuid not null references tenants on delete cascade,
  permission    text not null,
  primary key (document_id, share_id)
);
create index document_grants_target on document_grants (target_tenant, document_id);
create index document_grants_share on document_grants (share_id);

create table handovers (
  id          uuid primary key default uuidv7(),
  document_id uuid not null references documents on delete cascade,
  title       text not null, -- the recipient cannot see the document yet
  from_tenant uuid not null references tenants on delete cascade,
  to_tenant   uuid not null references tenants on delete cascade,
  state       text not null default 'open' check (state in ('open', 'accepted', 'declined', 'withdrawn')),
  created_by  uuid references users on delete set null,
  created_at  timestamptz not null default now(),
  decided_at  timestamptz,
  check (from_tenant <> to_tenant)
);
create unique index handovers_open on handovers (document_id) where state = 'open';
create index handovers_to on handovers (to_tenant);
create index handovers_from on handovers (from_tenant);

---------------------------------------------------------------------------
-- Queue, events, audit
---------------------------------------------------------------------------

create table jobs (
  id           uuid primary key default uuidv7(),
  kind         text not null,
  tenant_id    uuid references tenants on delete cascade,
  document_id  uuid references documents on delete cascade,
  payload      jsonb not null default '{}', -- ids and options, no document content
  state        text not null default 'queued' check (state in ('queued', 'running', 'done', 'dead')),
  attempts     integer not null default 0,
  run_at       timestamptz not null default now(),
  locked_until timestamptz,
  worker       text,
  dedupe_key   text,
  last_error   text,
  created_at   timestamptz not null default now(),
  updated_at   timestamptz not null default now()
);
create unique index jobs_dedupe on jobs (tenant_id, kind, dedupe_key) nulls not distinct
  where state = 'queued' and dedupe_key is not null;
create index jobs_queued on jobs (run_at) where state = 'queued';
create index jobs_running on jobs (locked_until) where state = 'running';
create index jobs_document on jobs (document_id);
create index jobs_tenant on jobs (tenant_id, updated_at desc);

create table periodic (
  name         text primary key,
  next_run_at  timestamptz not null default now(),
  locked_until timestamptz,
  worker       text,
  last_run_at  timestamptz,
  last_error   text
);

create table events (
  id          bigint generated always as identity primary key,
  type        text not null,
  tenant_id   uuid,
  document_id uuid, -- no foreign key: the event outlives the document
  user_id     uuid, -- set for events meant for one person
  audience    uuid[] not null default '{}', -- tenants that could see it when it happened
  data        jsonb not null default '{}',  -- ids and states only
  created_at  timestamptz not null default clock_timestamp()
);
create index events_created on events (created_at);

create table audit_log (
  id          uuid primary key default uuidv7(),
  tenant_id   uuid not null references tenants on delete cascade,
  document_id uuid,
  user_id     uuid,
  actor_name  text not null default '',
  action      text not null,
  detail      jsonb not null default '{}',
  at          timestamptz not null default now()
);
create index audit_log_document on audit_log (document_id, at);
create index audit_log_tenant on audit_log (tenant_id, at);

---------------------------------------------------------------------------
-- Chat, deadlines, notifications, integrations
---------------------------------------------------------------------------

create table chats (
  id           uuid primary key default uuidv7(),
  user_id      uuid not null references users on delete cascade,
  title        text not null default '',
  tenant_scope uuid references tenants on delete cascade,
  document_id  uuid references documents on delete set null,
  created_at   timestamptz not null default now(),
  updated_at   timestamptz not null default now()
);
create index chats_user on chats (user_id, updated_at desc);

create table chat_messages (
  id               uuid primary key default uuidv7(),
  chat_id          uuid not null references chats on delete cascade,
  role             text not null check (role in ('user', 'assistant')),
  content          text not null default '',
  citations        jsonb not null default '[]',
  tool_calls       jsonb not null default '[]', -- name and summary, for display
  trace            jsonb not null default '[]', -- provider messages incl. tool results, for the next turn
  source_documents uuid[] not null default '{}', -- everything content and trace were derived from
  excluded_no_ai   integer not null default 0,
  stopped          boolean not null default false, -- content is only the beginning
  error            text,
  created_at       timestamptz not null default now()
);
create index chat_messages_chat on chat_messages (chat_id, created_at);

create table chat_actions (
  id          uuid primary key default uuidv7(),
  chat_id     uuid not null references chats on delete cascade,
  message_id  uuid not null references chat_messages on delete cascade,
  document_id uuid references documents on delete cascade,
  kind        text not null check (kind in ('tag_document', 'create_reminder')),
  summary     text not null,
  payload     jsonb not null default '{}',
  state       text not null default 'open' check (state in ('open', 'done', 'rejected')),
  created_at  timestamptz not null default now()
);
create index chat_actions_message on chat_actions (message_id);

create table deadlines (
  id          uuid primary key default uuidv7(),
  tenant_id   uuid not null references tenants on delete cascade,
  document_id uuid not null references documents on delete cascade,
  kind        text not null check (kind in ('due', 'cancel_by', 'warranty', 'reminder')),
  derived     boolean not null default false, -- from facts, belongs to the document's owner
  date        date not null,
  amount      numeric,
  currency    text,
  note        text,
  done_at     timestamptz,
  reminded_at timestamptz,
  created_by  uuid references users on delete set null,
  created_at  timestamptz not null default now(),
  check (derived = (kind <> 'reminder'))
);
create unique index deadlines_derived on deadlines (document_id, kind) where derived;
create index deadlines_date on deadlines (tenant_id, date);

create table push_subscriptions (
  id         uuid primary key default uuidv7(),
  user_id    uuid not null references users on delete cascade,
  endpoint   text not null unique,
  p256dh     text not null,
  auth       text not null,
  user_agent text not null default '',
  created_at timestamptz not null default now()
);
create index push_subscriptions_user on push_subscriptions (user_id);

create table dismissed_tips (
  user_id      uuid not null references users on delete cascade,
  key          text not null,
  dismissed_at timestamptz not null default now(),
  primary key (user_id, key)
);

create table webhooks (
  id          uuid primary key default uuidv7(),
  tenant_id   uuid not null references tenants on delete cascade,
  url         text not null,
  secret      bytea not null,
  enabled     boolean not null default true,
  last_status integer,     -- HTTP status of the last delivery, 0 if there was no answer
  last_at     timestamptz,
  last_error  text,
  created_at  timestamptz not null default now()
);
create index webhooks_tenant on webhooks (tenant_id);

create table integrations (
  tenant_id  uuid not null references tenants on delete cascade,
  kind       text not null, -- firefly: config is {enabled, baseUrl}, secret the token
  config     jsonb not null default '{}',
  secret     bytea,
  last_ok_at timestamptz,
  last_error text,
  updated_at timestamptz not null default now(),
  primary key (tenant_id, kind)
);

create table api_tokens (
  id           uuid primary key default uuidv7(),
  user_id      uuid not null references users on delete cascade,
  name         text not null,
  token_hash   text not null unique,
  created_at   timestamptz not null default now(),
  expires_at   timestamptz,
  last_used_at timestamptz
);
create index api_tokens_user on api_tokens (user_id);

create table calendar_tokens (
  user_id    uuid primary key references users on delete cascade,
  token_hash text not null unique,
  secret     bytea not null, -- the sealed token, because GET shows the URL again
  created_at timestamptz not null default now()
);

create table exports (
  id          uuid primary key default uuidv7(),
  tenant_id   uuid not null references tenants on delete cascade,
  created_by  uuid references users on delete set null,
  format      text not null check (format in ('tar', 'iso')),
  volume_size bigint,
  state       text not null default 'queued' check (state in ('queued', 'running', 'done', 'failed')),
  error       text,
  created_at  timestamptz not null default now(),
  finished_at timestamptz,
  unique (tenant_id, id)
);
create index exports_tenant on exports (tenant_id, created_at desc);

-- A volume is a blob (sha256) or the file "path" below AKTENFUCHS_EXPORT_DIR. The
-- path follows from the ids, so nobody can point it at another file.
create table export_volumes (
  tenant_id uuid not null references tenants on delete cascade,
  export_id uuid not null,
  n         integer not null check (n > 0),
  filename  text not null check (filename ~ '^[A-Za-z0-9][A-Za-z0-9._-]*$'),
  size      bigint not null,
  sha256    text,
  path      text generated always as (
    case when sha256 is null then tenant_id::text || '/' || export_id::text || '/' || filename end) stored,
  primary key (export_id, n),
  unique (export_id, filename),
  foreign key (tenant_id, export_id) references exports (tenant_id, id) on delete cascade,
  foreign key (tenant_id, sha256) references blobs (tenant_id, sha256)
);
create index export_volumes_blob on export_volumes (tenant_id, sha256) where sha256 is not null;

create table ai_usage (
  id          uuid primary key default uuidv7(),
  tenant_id   uuid references tenants on delete set null,
  document_id uuid,
  user_id     uuid,
  provider    text not null,
  model       text not null,
  operation   text not null, -- chat, extract, embed, ocr
  tokens_in   bigint not null default 0,
  tokens_out  bigint not null default 0,
  pages       integer not null default 0,
  cost        numeric not null default 0,
  currency    text not null default 'EUR',
  at          timestamptz not null default now()
);
create index ai_usage_tenant on ai_usage (tenant_id, at);

create table mail_seen (
  tenant_id  uuid not null references tenants on delete cascade,
  channel_id uuid not null,
  mail_key   text not null, -- id at the server, or Message-ID
  message_id text,
  seen_at    timestamptz not null default now(),
  primary key (channel_id, mail_key),
  foreign key (tenant_id, channel_id) references channels (tenant_id, id) on delete cascade
);

---------------------------------------------------------------------------
-- Row-level security
---------------------------------------------------------------------------

-- Enables and forces RLS and lets the SECURITY DEFINER functions work.
create function app_protect(tbl regclass) returns void language plpgsql as $$
begin
  execute format('alter table %s enable row level security', tbl);
  execute format('alter table %s force row level security', tbl);
  execute format('create policy internal on %s to aktenfuchs_internal using (true) with check (true)', tbl);
  execute format('grant select, insert, update, delete on %s to aktenfuchs_internal', tbl);
end $$;

-- For tables with tenant_id: members read, editors (or admins) write.
create function app_protect_tenant_table(tbl regclass, write_role text default 'edit') returns void language plpgsql as $$
declare w text := case write_role when 'edit' then 'app_edit_tenants' when 'admin' then 'app_admin_tenants' end;
begin
  if w is null then raise exception 'write_role must be edit or admin'; end if;
  perform app_protect(tbl);
  execute format('grant select, insert, update, delete on %s to aktenfuchs_app', tbl);
  execute format('create policy app_read on %s for select to aktenfuchs_app using (tenant_id = any ((select app_read_tenants())::uuid[]))', tbl);
  execute format('create policy app_insert on %s for insert to aktenfuchs_app with check (tenant_id = any ((select %s())::uuid[]))', tbl, w);
  execute format('create policy app_update on %1$s for update to aktenfuchs_app using (tenant_id = any ((select %2$s())::uuid[])) with check (tenant_id = any ((select %2$s())::uuid[]))', tbl, w);
  execute format('create policy app_delete on %s for delete to aktenfuchs_app using (tenant_id = any ((select %s())::uuid[]))', tbl, w);
end $$;

-- For tables with document_id: read what belongs to visible documents. Writing
-- needs the owner's side, or with grantees_write also an edit grant.
create function app_protect_document_table(tbl regclass, grantees_write boolean default false) returns void language plpgsql as $$
declare w text := case when grantees_write then 'app_document_editable(document_id)' else 'app_document_owned(document_id)' end;
begin
  perform app_protect(tbl);
  execute format('grant select, insert, update, delete on %s to aktenfuchs_app', tbl);
  execute format('create policy app_read on %1$s for select to aktenfuchs_app using (exists (select 1 from documents d where d.id = %1$s.document_id))', tbl);
  execute format('create policy app_insert on %s for insert to aktenfuchs_app with check (%s)', tbl, w);
  execute format('create policy app_update on %1$s for update to aktenfuchs_app using (%2$s) with check (%2$s)', tbl, w);
  execute format('create policy app_delete on %s for delete to aktenfuchs_app using (%s)', tbl, w);
end $$;

-- Both run with the caller's rights, so the policy of documents applies too.
create function app_document_owned(doc uuid) returns boolean language sql stable
  return exists (select 1 from documents d where d.id = doc and d.tenant_id = any ((select app_edit_tenants())::uuid[]));
create function app_document_editable(doc uuid) returns boolean language sql stable
  return exists (select 1 from documents d where d.id = doc and (
    d.tenant_id = any ((select app_edit_tenants())::uuid[])
    or exists (select 1 from document_grants g where g.document_id = d.id and g.permission = 'edit'
               and g.target_tenant = any ((select app_edit_tenants())::uuid[]))));

-- Names for display and for picking a share target. Groups only if the caller
-- belongs to them, is invited, or already shares with them.
create function app_directory() returns table (id uuid, kind text, name text, color text, user_id uuid)
language sql stable security definer set search_path = public, pg_temp as $$
  select t.id, t.kind, t.name, t.color, t.user_id from tenants t
  where cardinality(app_read_tenants()) > 0 and (t.kind <> 'virtual'
    or t.id = any (app_read_tenants())
    or exists (select 1 from memberships m where m.tenant_id = t.id and m.user_id = app_user() and m.state = 'pending')
    or exists (select 1 from shares s where s.target_tenant = t.id and s.owner_tenant = any (app_read_tenants())))
$$;

-- Documents and grants
select app_protect('document_grants');
grant select on document_grants to aktenfuchs_app;
create policy app_read on document_grants for select to aktenfuchs_app using (
  owner_tenant = any ((select app_read_tenants())::uuid[]) or target_tenant = any ((select app_read_tenants())::uuid[]));

select app_protect('documents');
grant select, insert, update, delete on documents to aktenfuchs_app;
create policy app_read on documents for select to aktenfuchs_app using (
  tenant_id = any ((select app_read_tenants())::uuid[])
  or (status <> 'trashed' and exists (select 1 from document_grants g where g.document_id = documents.id
      and g.target_tenant = any ((select app_read_tenants())::uuid[]))));
create policy app_insert on documents for insert to aktenfuchs_app
  with check (tenant_id = any ((select app_edit_tenants())::uuid[]));
create policy app_update on documents for update to aktenfuchs_app using (
  tenant_id = any ((select app_edit_tenants())::uuid[])
  or exists (select 1 from document_grants g where g.document_id = documents.id and g.permission = 'edit'
             and g.target_tenant = any ((select app_edit_tenants())::uuid[])));
create policy app_delete on documents for delete to aktenfuchs_app
  using (tenant_id = any ((select app_edit_tenants())::uuid[]));

select app_protect_document_table('pages');
drop policy app_read on pages;
create policy app_read on pages for select to aktenfuchs_app using (exists (select 1 from documents d where d.id = pages.document_id
  and (not pages.owner_only or d.tenant_id = any ((select app_read_tenants())::uuid[]))));
select app_protect_document_table('facts', true);

select app_protect('chunks');
grant select, insert, update, delete on chunks to aktenfuchs_app;
create policy app_read on chunks for select to aktenfuchs_app using ( -- own ones without a subquery per row
  tenant_id = any ((select app_read_tenants())::uuid[]) or (not owner_only and exists (select 1 from documents d where d.id = chunks.document_id)));
create policy app_insert on chunks for insert to aktenfuchs_app with check (tenant_id = any ((select app_edit_tenants())::uuid[]));
create policy app_update on chunks for update to aktenfuchs_app using (tenant_id = any ((select app_edit_tenants())::uuid[]));
create policy app_delete on chunks for delete to aktenfuchs_app using (tenant_id = any ((select app_edit_tenants())::uuid[]));

-- No update, and originals go only with their document (cascades bypass policies).
select app_protect('document_files');
grant select, insert, delete on document_files to aktenfuchs_app;
create policy app_read on document_files for select to aktenfuchs_app
  using (exists (select 1 from documents d where d.id = document_files.document_id));
create policy app_insert on document_files for insert to aktenfuchs_app
  with check (tenant_id = any ((select app_edit_tenants())::uuid[]));
create policy app_delete on document_files for delete to aktenfuchs_app
  using (role <> 'original' and tenant_id = any ((select app_edit_tenants())::uuid[]));

select app_protect('blobs');
grant select, insert, update (touched_at) on blobs to aktenfuchs_app;
create policy app_read on blobs for select to aktenfuchs_app using (
  tenant_id = any ((select app_read_tenants())::uuid[])
  or exists (select 1 from document_files f where f.tenant_id = blobs.tenant_id and f.sha256 = blobs.sha256));
create policy app_insert on blobs for insert to aktenfuchs_app with check (tenant_id = any ((select app_edit_tenants())::uuid[]));
create policy app_update on blobs for update to aktenfuchs_app using (tenant_id = any ((select app_edit_tenants())::uuid[]));

select app_protect('blob_chunks');
grant select, insert on blob_chunks to aktenfuchs_app;
create policy app_read on blob_chunks for select to aktenfuchs_app using (
  tenant_id = any ((select app_read_tenants())::uuid[])
  or exists (select 1 from document_files f where f.tenant_id = blob_chunks.tenant_id and f.sha256 = blob_chunks.sha256));
create policy app_insert on blob_chunks for insert to aktenfuchs_app with check (tenant_id = any ((select app_edit_tenants())::uuid[]));

-- Where a file came from and what we suggest about it concerns the owner only.
select app_protect('document_origins');
grant select, insert on document_origins to aktenfuchs_app;
create policy app_read on document_origins for select to aktenfuchs_app using (
  exists (select 1 from documents d where d.id = document_id and d.tenant_id = any ((select app_read_tenants())::uuid[])));
create policy app_insert on document_origins for insert to aktenfuchs_app with check (app_document_owned(document_id)
  and (channel_id is null or exists (select 1 from channels c where c.id = document_origins.channel_id)));

select app_protect('document_suggestions');
grant select, insert, update (state, reason), delete on document_suggestions to aktenfuchs_app;
create policy app_read on document_suggestions for select to aktenfuchs_app using (
  exists (select 1 from documents d where d.id = document_id and d.tenant_id = any ((select app_read_tenants())::uuid[])));
create policy app_insert on document_suggestions for insert to aktenfuchs_app with check (app_document_owned(document_id)
  and (target_tenant is null or exists (select 1 from app_directory() t where t.id = target_tenant)));
create policy app_update on document_suggestions for update to aktenfuchs_app using (app_document_owned(document_id));
create policy app_delete on document_suggestions for delete to aktenfuchs_app using (app_document_owned(document_id));

select app_protect('links');
grant select, insert, update, delete on links to aktenfuchs_app;
-- That of a mail has its subject, which like its text is not for recipients.
create policy app_read on links for select to aktenfuchs_app using (
  exists (select 1 from documents d where d.id = document_id and (links.kind <> 'mail' or d.tenant_id = any ((select app_read_tenants())::uuid[])))
  and (target_document_id is null or exists (select 1 from documents d where d.id = target_document_id)));
create policy app_insert on links for insert to aktenfuchs_app with check (app_document_owned(document_id)
  and (target_document_id is null or exists (select 1 from documents d where d.id = target_document_id)));
create policy app_update on links for update to aktenfuchs_app using (app_document_owned(document_id))
  with check (app_document_owned(document_id)
    and (target_document_id is null or exists (select 1 from documents d where d.id = target_document_id)));
create policy app_delete on links for delete to aktenfuchs_app using (app_document_owned(document_id));

-- Tags: own ones, plus the owner's confirmed ones on visible documents.
select app_protect('document_tags');
grant select, insert, update, delete on document_tags to aktenfuchs_app;
create policy app_read on document_tags for select to aktenfuchs_app using (
  exists (select 1 from documents d where d.id = document_id
          and (document_tags.tenant_id = any ((select app_read_tenants())::uuid[])
               or (document_tags.state = 'confirmed' and d.tenant_id = document_tags.tenant_id))));
create policy app_insert on document_tags for insert to aktenfuchs_app with check (
  tenant_id = any ((select app_edit_tenants())::uuid[]) and exists (select 1 from documents d where d.id = document_id));
create policy app_update on document_tags for update to aktenfuchs_app using (tenant_id = any ((select app_edit_tenants())::uuid[]))
  with check (tenant_id = any ((select app_edit_tenants())::uuid[]) and exists (select 1 from documents d where d.id = document_id));
create policy app_delete on document_tags for delete to aktenfuchs_app using (tenant_id = any ((select app_edit_tenants())::uuid[]));

select app_protect_tenant_table('tags');
drop policy app_read on tags;
create policy app_read on tags for select to aktenfuchs_app using (
  tenant_id = any ((select app_read_tenants())::uuid[]) or exists (select 1 from document_tags dt where dt.tag_id = tags.id));

select app_protect('document_categories');
grant select, insert, update, delete on document_categories to aktenfuchs_app;
create policy app_read on document_categories for select to aktenfuchs_app using (
  tenant_id = any ((select app_read_tenants())::uuid[]) and exists (select 1 from documents d where d.id = document_id));
create policy app_insert on document_categories for insert to aktenfuchs_app with check (
  tenant_id = any ((select app_edit_tenants())::uuid[]) and exists (select 1 from documents d where d.id = document_id));
create policy app_update on document_categories for update to aktenfuchs_app using (tenant_id = any ((select app_edit_tenants())::uuid[]))
  with check (tenant_id = any ((select app_edit_tenants())::uuid[]) and exists (select 1 from documents d where d.id = document_id));
create policy app_delete on document_categories for delete to aktenfuchs_app using (tenant_id = any ((select app_edit_tenants())::uuid[]));

select app_protect_tenant_table('correspondents');
select app_protect_tenant_table('categories');
select app_protect_tenant_table('pdf_passwords');
select app_protect_tenant_table('mail_seen');
select app_protect_tenant_table('exports');
select app_protect_tenant_table('export_volumes');
select app_protect_tenant_table('channels', 'admin');
select app_protect_tenant_table('webhooks', 'admin');
select app_protect_tenant_table('integrations', 'admin');

-- Only the permission of a share changes. Once revoked it never comes back.
-- app_share_changed carries both on to the grants.
select app_protect('shares');
grant select, insert, update (permission, revoked_at) on shares to aktenfuchs_app;
create policy app_read on shares for select to aktenfuchs_app using (
  owner_tenant = any ((select app_read_tenants())::uuid[]) or target_tenant = any ((select app_read_tenants())::uuid[]));
create policy app_insert on shares for insert to aktenfuchs_app with check (owner_tenant = any ((select app_edit_tenants())::uuid[]));
create policy app_update on shares for update to aktenfuchs_app
  using (revoked_at is null and owner_tenant = any ((select app_edit_tenants())::uuid[]))
  with check (owner_tenant = any ((select app_edit_tenants())::uuid[]));
-- Who gets a share can end it, and nothing else.
create policy app_leave on shares for update to aktenfuchs_app
  using (revoked_at is null and target_tenant = any ((select app_edit_tenants())::uuid[]))
  with check (revoked_at is not null and target_tenant = any ((select app_edit_tenants())::uuid[]));

-- Accepting goes through app_accept_handover.
select app_protect('handovers');
grant select, insert, update (state, decided_at) on handovers to aktenfuchs_app;
create policy app_read on handovers for select to aktenfuchs_app using (
  from_tenant = any ((select app_read_tenants())::uuid[]) or to_tenant = any ((select app_read_tenants())::uuid[]));
create policy app_insert on handovers for insert to aktenfuchs_app with check (
  exists (select 1 from documents d where d.id = document_id and d.tenant_id = from_tenant)
  and from_tenant = any ((select app_edit_tenants())::uuid[])
  and exists (select 1 from app_directory() t where t.id = to_tenant and t.kind <> 'virtual'));
-- Policies are joined with "or", also their checks, so each check says who.
create policy app_decline on handovers for update to aktenfuchs_app
  using (state = 'open' and to_tenant = any ((select app_edit_tenants())::uuid[])) with check (state = 'declined' and to_tenant = any ((select app_edit_tenants())::uuid[]));
create policy app_withdraw on handovers for update to aktenfuchs_app
  using (state = 'open' and from_tenant = any ((select app_edit_tenants())::uuid[])) with check (state = 'withdrawn' and from_tenant = any ((select app_edit_tenants())::uuid[]));

-- Tenants, users, memberships
select app_protect('memberships');
grant select, insert, update (role, state), delete on memberships to aktenfuchs_app;
create policy app_read on memberships for select to aktenfuchs_app using (
  tenant_id = any ((select app_read_tenants())::uuid[]) or user_id = (select app_user()));
create policy app_insert on memberships for insert to aktenfuchs_app with check (tenant_id = any ((select app_admin_tenants())::uuid[]));
create policy app_update on memberships for update to aktenfuchs_app using (
  tenant_id = any ((select app_admin_tenants())::uuid[]) or user_id = (select app_user()));
create policy app_delete on memberships for delete to aktenfuchs_app using (
  tenant_id = any ((select app_admin_tenants())::uuid[]) or user_id = (select app_user()));

select app_protect('tenants');
grant select, update (name, color, ai_policy_default), delete on tenants to aktenfuchs_app;
create policy app_read on tenants for select to aktenfuchs_app using (
  id = any ((select app_read_tenants())::uuid[])
  or exists (select 1 from memberships m where m.tenant_id = tenants.id and m.user_id = (select app_user()) and m.state = 'pending'));
create policy app_update on tenants for update to aktenfuchs_app using (id = any ((select app_admin_tenants())::uuid[]));
create policy app_delete on tenants for delete to aktenfuchs_app using (user_id is null and id = any ((select app_admin_tenants())::uuid[]));

-- Active members see each other. Who is only invited, or invites, gets the name
-- from app_directory_users.
select app_protect('users');
grant select, update (name, locale, theme, mascot) on users to aktenfuchs_app;
create policy app_read on users for select to aktenfuchs_app using (
  id = (select app_user()) or exists (select 1 from memberships m where m.user_id = users.id and m.state = 'active'
    and m.tenant_id = any ((select app_read_tenants())::uuid[])));
create policy app_update on users for update to aktenfuchs_app using (id = (select app_user()));

-- Jobs, events and the audit log are written through functions, see below.
select app_protect('jobs');
grant select, update (state, attempts, run_at, last_error, updated_at) on jobs to aktenfuchs_app;
create policy app_read on jobs for select to aktenfuchs_app using (tenant_id = any ((select app_read_tenants())::uuid[]));
create policy app_retry on jobs for update to aktenfuchs_app using (state = 'dead' and tenant_id = any ((select app_edit_tenants())::uuid[]))
  with check (state = 'queued');

select app_protect('periodic');
select app_protect('events');
select app_protect('audit_log');
grant select on audit_log to aktenfuchs_app;
create policy app_read on audit_log for select to aktenfuchs_app using (tenant_id = any ((select app_read_tenants())::uuid[]));

-- Personal data
select app_protect('chats');
grant select, insert, update (title, updated_at), delete on chats to aktenfuchs_app;
create policy app_read on chats for select to aktenfuchs_app using (user_id = (select app_user()));
create policy app_insert on chats for insert to aktenfuchs_app with check (user_id = (select app_user())
  and (tenant_scope is null or tenant_scope = any ((select app_read_tenants())::uuid[]))
  and (document_id is null or exists (select 1 from documents d where d.id = document_id)));
create policy app_update on chats for update to aktenfuchs_app using (user_id = (select app_user()));
create policy app_delete on chats for delete to aktenfuchs_app using (user_id = (select app_user()));
select app_protect('chat_messages');
grant select, insert, update, delete on chat_messages to aktenfuchs_app;
create policy app_own on chat_messages to aktenfuchs_app using (exists (select 1 from chats c where c.id = chat_id));
select app_protect('chat_actions');
grant select, insert, update (state), delete on chat_actions to aktenfuchs_app;
create policy app_read on chat_actions for select to aktenfuchs_app using (exists (select 1 from chats c where c.id = chat_id));
create policy app_insert on chat_actions for insert to aktenfuchs_app with check (
  exists (select 1 from chat_messages m where m.id = message_id and m.chat_id = chat_actions.chat_id)
  and (document_id is null or exists (select 1 from documents d where d.id = document_id)));
create policy app_update on chat_actions for update to aktenfuchs_app using (exists (select 1 from chats c where c.id = chat_id));
create policy app_delete on chat_actions for delete to aktenfuchs_app using (exists (select 1 from chats c where c.id = chat_id));
select app_protect('dismissed_tips');
grant select, insert, update, delete on dismissed_tips to aktenfuchs_app;
create policy app_own on dismissed_tips to aktenfuchs_app using (user_id = (select app_user()));
select app_protect('api_tokens');
grant select, insert, update, delete on api_tokens to aktenfuchs_app;
create policy app_own on api_tokens to aktenfuchs_app using (user_id = (select app_user()));
select app_protect('calendar_tokens');
grant select, insert, update, delete on calendar_tokens to aktenfuchs_app;
create policy app_own on calendar_tokens to aktenfuchs_app using (user_id = (select app_user()));

-- Written through app_register_push, read by jobs through app_push_targets.
select app_protect('push_subscriptions');
grant select, delete on push_subscriptions to aktenfuchs_app;
create policy app_own on push_subscriptions to aktenfuchs_app using (user_id = (select app_user()));

-- Derived deadlines are visible with the document, reminders to their tenant.
select app_protect('deadlines');
grant select, insert, delete, update (date, amount, currency, note, done_at, reminded_at) on deadlines to aktenfuchs_app;
create policy app_read on deadlines for select to aktenfuchs_app using (
  exists (select 1 from documents d where d.id = document_id) and (derived or tenant_id = any ((select app_read_tenants())::uuid[])));
create policy app_insert on deadlines for insert to aktenfuchs_app with check (
  exists (select 1 from documents d where d.id = document_id and (not derived or d.tenant_id = deadlines.tenant_id))
  and tenant_id = any ((select app_edit_tenants())::uuid[]));
create policy app_update on deadlines for update to aktenfuchs_app using (
  tenant_id = any ((select app_edit_tenants())::uuid[]) or (derived and app_document_editable(document_id)))
  with check (exists (select 1 from documents d where d.id = document_id and (not derived or d.tenant_id = deadlines.tenant_id))
    and (tenant_id = any ((select app_edit_tenants())::uuid[]) or (derived and app_document_editable(document_id))));
create policy app_delete on deadlines for delete to aktenfuchs_app using (
  tenant_id = any ((select app_edit_tenants())::uuid[]) or (derived and app_document_owned(document_id)));

select app_protect('ai_usage');
grant select, insert on ai_usage to aktenfuchs_app;
create policy app_read on ai_usage for select to aktenfuchs_app using (tenant_id = any ((select app_read_tenants())::uuid[]));
create policy app_insert on ai_usage for insert to aktenfuchs_app with check (tenant_id = any ((select app_read_tenants())::uuid[]));

-- System roles
select app_protect('user_passwords');
select app_protect('user_identities');
select app_protect('sessions');
select app_protect('login_attempts');

grant select, insert, update, delete on users, user_passwords, user_identities, sessions, login_attempts to aktenfuchs_auth;
grant select, insert, update on tenants, memberships to aktenfuchs_auth;
grant select, update (last_used_at) on api_tokens to aktenfuchs_auth;
grant select on calendar_tokens to aktenfuchs_auth;
do $$
declare t text;
begin
  foreach t in array array['users', 'user_passwords', 'user_identities', 'sessions', 'login_attempts', 'tenants',
                           'memberships', 'api_tokens', 'calendar_tokens'] loop
    execute format('create policy auth on %I to aktenfuchs_auth using (true) with check (true)', t);
  end loop;
end $$;

grant select, update, delete on jobs to aktenfuchs_jobs;
grant select, insert, update, delete on periodic to aktenfuchs_jobs;
grant select (id, kind) on tenants to aktenfuchs_jobs;
create policy jobs on jobs to aktenfuchs_jobs using (true) with check (true);
create policy jobs on periodic to aktenfuchs_jobs using (true) with check (true);
create policy jobs on tenants for select to aktenfuchs_jobs using (true);

grant select, update (state, last_ok_at, last_error) on channels to aktenfuchs_ingress;
create policy ingress on channels to aktenfuchs_ingress using (true) with check (true);

grant select, delete on events to aktenfuchs_events;
create policy events on events to aktenfuchs_events using (true);

---------------------------------------------------------------------------
-- Trigger functions
---------------------------------------------------------------------------

create function app_require_real_tenant() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
begin
  if exists (select 1 from tenants where id = new.tenant_id and kind = 'virtual') then
    raise exception 'a virtual tenant cannot own %', tg_table_name using errcode = 'check_violation';
  end if;
  return new;
end $$;
do $$
declare t text;
begin
  foreach t in array array['documents', 'channels', 'tags', 'correspondents', 'categories', 'pdf_passwords', 'exports',
                           'webhooks', 'integrations', 'blobs'] loop
    execute format('create trigger a_real_tenant before insert or update of tenant_id on %I for each row execute function app_require_real_tenant()', t);
  end loop;
end $$;

-- Every real tenant starts with an upload channel and the default categories.
create function app_tenant_defaults() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
begin
  if new.kind <> 'virtual' then
    insert into channels (tenant_id, kind, name) values (new.id, 'upload', 'Upload');
    insert into categories (tenant_id, key, name, color) values
      (new.id, 'electricity', 'Strom', '#eab308'), (new.id, 'heating', 'Gas/Heizung', '#f97316'),
      (new.id, 'water', 'Wasser', '#0ea5e9'), (new.id, 'telecom', 'Internet/Telefon', '#6366f1'),
      (new.id, 'insurance', 'Versicherung', '#14b8a6'), (new.id, 'housing', 'Miete/Wohnen', '#a16207'),
      (new.id, 'craftsmen', 'Handwerker', '#78716c'), (new.id, 'health', 'Gesundheit', '#ef4444'),
      (new.id, 'shopping', 'Einkauf', '#ec4899'), (new.id, 'tax', 'Steuer', '#64748b'),
      (new.id, 'other', 'Sonstiges', '#a8a29e');
  end if;
  return null;
end $$;
create trigger tenant_defaults after insert on tenants for each row execute function app_tenant_defaults();

-- Nobody becomes a member without agreeing. Runs with the caller's role:
-- app_create_tenant and the login pass.
create function app_membership_consent() returns trigger language plpgsql as $$
begin
  if current_user = 'aktenfuchs_app' and new.user_id is distinct from app_user() then new.state := 'pending'; end if;
  return new;
end $$;
create trigger a_consent before insert on memberships for each row execute function app_membership_consent();

create function app_membership_guard() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
declare
  t tenants;
  joins boolean := tg_op = 'INSERT' or (tg_op = 'UPDATE' and new.state = 'active' and old.state <> 'active');
begin
  if joins then perform 1 from tenants where id = new.tenant_id for share; end if; -- the person may get a login right now
  select * into t from tenants where id = coalesce(new.tenant_id, old.tenant_id);
  if not found then return coalesce(new, old); end if; -- the tenant is being deleted

  if joins and t.user_id is not null and new.user_id <> t.user_id then
    raise exception 'nobody can be added to the tenant of a person with login' using errcode = 'insufficient_privilege';
  end if;
  if tg_op = 'UPDATE' and app_is_request() then
    if new.state <> old.state and new.user_id is distinct from app_user() then
      raise exception 'only the invited user can answer an invitation' using errcode = 'insufficient_privilege';
    end if;
    if new.role <> old.role and not new.tenant_id = any (app_admin_tenants()) then
      raise exception 'only an admin can change roles' using errcode = 'insufficient_privilege';
    end if;
  end if;

  if tg_op <> 'INSERT' and old.role = 'admin' and old.state = 'active'
     and (tg_op = 'DELETE' or new.role <> 'admin' or new.state <> 'active') then
    if old.user_id = t.user_id then
      raise exception 'a person stays admin of their own tenant' using errcode = 'insufficient_privilege';
    end if;
    perform 1 from tenants where id = t.id for update; -- two admins leaving at once
    if not exists (select 1 from memberships m where m.tenant_id = t.id and m.user_id <> old.user_id
                   and m.role = 'admin' and m.state = 'active') then
      raise exception 'the last admin cannot leave' using errcode = 'check_violation', constraint = 'memberships_last_admin';
    end if;
  end if;
  return coalesce(new, old);
end $$;
create trigger membership_guard before insert or update or delete on memberships
  for each row execute function app_membership_guard();

-- Who joins, creates or leaves a tenant has the new rights at once, not only in
-- the next transaction: they read what they made and tell the others.
create function app_refresh_rights() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
begin
  if app_is_request() and app_user() = coalesce(new.user_id, old.user_id) then
    perform set_config('app.read_tenants', coalesce(string_agg(tenant_id::text, ','), ''), true),
        set_config('app.edit_tenants', coalesce(string_agg(tenant_id::text, ',') filter (where role in ('editor', 'admin')), ''), true),
        set_config('app.admin_tenants', coalesce(string_agg(tenant_id::text, ',') filter (where role = 'admin'), ''), true)
      from memberships where user_id = app_user() and state = 'active';
  end if;
  return null;
end $$;
create trigger refresh_rights after insert or update or delete on memberships
  for each row execute function app_refresh_rights();

-- When a person gets a login, managers stay but open invitations end.
create function app_tenant_got_login() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
begin
  delete from memberships where tenant_id = new.id and user_id <> new.user_id and state <> 'active';
  return null;
end $$;
create trigger tenant_got_login after update of user_id on tenants for each row
  when (new.user_id is not null and new.user_id is distinct from old.user_id) execute function app_tenant_got_login();

-- Runs with the caller's role: cascades and app_* functions pass.
create function app_document_guard() returns trigger language plpgsql as $$
declare
  open constant text[] := array['title', 'doc_date', 'correspondent_name', 'updated_at'];
begin
  -- The update policy also accepts rows with an edit grant, so it does not stop
  -- an owner from pushing a shared document into a foreign tenant.
  if current_user = 'aktenfuchs_app' and new.tenant_id <> old.tenant_id and not new.tenant_id = any (app_edit_tenants()) then
    raise exception 'no editor of the target tenant' using errcode = 'insufficient_privilege';
  end if;
  if current_user = 'aktenfuchs_app' and not old.tenant_id = any (app_edit_tenants())
     and to_jsonb(new) - open <> to_jsonb(old) - open then
    raise exception 'a grantee may change only title, date and correspondent' using errcode = 'insufficient_privilege';
  end if;
  return new;
end $$;
create trigger a_guard before update on documents for each row execute function app_document_guard();

create function app_find_or_create_correspondent(tenant uuid, wanted text, out id uuid, out name text)
language plpgsql security definer set search_path = public, pg_temp as $$
#variable_conflict use_column
begin
  select c.id, c.name into id, name from correspondents c where c.tenant_id = tenant and lower(c.name) = lower(wanted);
  if not found then
    insert into correspondents as c (tenant_id, name) values (tenant, wanted)
      on conflict (tenant_id, lower(name)) do update set name = c.name
      returning c.id, c.name into id, name;
  end if;
end $$;

-- Keeps names, search vector and, on a move, all references consistent.
create function app_document_sync() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
declare
  moved boolean := tg_op = 'UPDATE' and new.tenant_id is distinct from old.tenant_id;
  cfg regconfig := app_regconfig(new.lang);
begin
  if moved then
    with added as (
      insert into blobs (tenant_id, sha256, size)
      select distinct new.tenant_id, b.sha256, b.size from document_files f
        join blobs b on b.tenant_id = f.tenant_id and b.sha256 = f.sha256
        where f.document_id = new.id
      on conflict do nothing returning sha256)
    insert into blob_chunks (tenant_id, sha256, idx, data)
      select new.tenant_id, c.sha256, c.idx, c.data from blob_chunks c join added using (sha256) where c.tenant_id = old.tenant_id;
    select id into new.channel_id from channels where tenant_id = new.tenant_id and kind = 'upload';
    select id into new.category_id from categories c where c.tenant_id = new.tenant_id
      and (c.key = old.category_key or lower(c.name) = lower(old.category_name))
      order by c.key = old.category_key desc nulls last limit 1;
    select coalesce((select dc.category_id from document_categories dc
      where dc.document_id = new.id and dc.tenant_id = new.tenant_id), new.category_id) into new.category_id;
    new.correspondent_id := null;
    new.duplicate_of := null;
    update documents set duplicate_of = null where duplicate_of = new.id;
  end if;

  if tg_op = 'UPDATE' and not moved and new.correspondent_id is distinct from old.correspondent_id and new.correspondent_id is null then
    new.correspondent_name := null;
  elsif new.correspondent_id is not null and (tg_op = 'INSERT' or new.correspondent_id is distinct from old.correspondent_id) then
    select name into new.correspondent_name from correspondents where id = new.correspondent_id and tenant_id = new.tenant_id;
  elsif tg_op = 'INSERT' or moved or new.correspondent_name is distinct from old.correspondent_name then
    new.correspondent_name := nullif(btrim(new.correspondent_name), '');
    new.correspondent_id := null;
    if new.correspondent_name is not null then
      select c.id, c.name into new.correspondent_id, new.correspondent_name
        from app_find_or_create_correspondent(new.tenant_id, new.correspondent_name) c;
    end if;
  end if;

  if new.category_id is null then
    new.category_name := null;
    new.category_key := null;
  else
    select name, key into new.category_name, new.category_key from categories where id = new.category_id and tenant_id = new.tenant_id;
  end if;

  new.tsv := setweight(to_tsvector(cfg, new.title) || to_tsvector('simple', new.title), 'A')
    || setweight(to_tsvector(cfg, coalesce(new.correspondent_name, '')) || to_tsvector('simple', coalesce(new.correspondent_name, '')), 'B')
    || setweight(to_tsvector(cfg, new.tag_names) || to_tsvector('simple', new.tag_names), 'C');
  return new;
end $$;
create trigger b_sync before insert or update on documents for each row execute function app_document_sync();

-- What every active share resolves to.
create view effective_shares as
  select d.id as document_id, s.id as share_id, s.owner_tenant, s.target_tenant, s.permission
    from shares s join documents d on d.id = s.document_id and d.tenant_id = s.owner_tenant
    where s.revoked_at is null
  union all
  select d.id, s.id, s.owner_tenant, s.target_tenant, s.permission
    from shares s join documents d on d.channel_id = s.channel_id and d.tenant_id = s.owner_tenant
    where s.revoked_at is null
  union all
  select d.id, s.id, s.owner_tenant, s.target_tenant, s.permission
    from shares s join document_tags dt on dt.tag_id = s.tag_id and dt.tenant_id = s.owner_tenant and dt.state = 'confirmed'
    join documents d on d.id = dt.document_id and d.tenant_id = s.owner_tenant
    where s.revoked_at is null;

-- Lock order, everywhere: documents (by id), then tags, correspondents and
-- categories, then this lock, then shares, offers and suggestions. Package
-- internal/documents/lock helps with it.
-- Changes to documents take the lock shared, changes to shares exclusively. So
-- a tag set while its share is being revoked cannot leave a stale grant behind.
create function app_share_lock_key(tenant uuid) returns bigint language sql immutable
  return hashtextextended('aktenfuchs.shares.' || tenant::text, 0);

create function app_refresh_document_grants(doc uuid) returns void language plpgsql security definer set search_path = public, pg_temp as $$
declare owner uuid;
begin
  select tenant_id into owner from documents where id = doc;
  if not found then return; end if;
  perform pg_advisory_xact_lock_shared(app_share_lock_key(owner));
  delete from document_grants g where g.document_id = doc
    and not exists (select 1 from effective_shares e where e.document_id = doc and e.share_id = g.share_id);
  insert into document_grants (document_id, share_id, owner_tenant, target_tenant, permission)
    select document_id, share_id, owner_tenant, target_tenant, permission from effective_shares where document_id = doc
    on conflict do nothing;
end $$;

create function app_document_moved() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
begin
  if tg_op = 'UPDATE' and new.tenant_id <> old.tenant_id then
    -- The owner's tags come along by name.
    insert into tags (tenant_id, name, color)
      select new.tenant_id, t.name, t.color from document_tags dt join tags t on t.id = dt.tag_id
      where dt.document_id = new.id and dt.tenant_id = old.tenant_id and dt.state = 'confirmed' order by lower(t.name)
      on conflict do nothing;
    perform 1 from tags where tenant_id = new.tenant_id and lower(name) in (
      select lower(t.name) from document_tags dt join tags t on t.id = dt.tag_id
      where dt.document_id = new.id and dt.tenant_id = old.tenant_id and dt.state = 'confirmed') order by id for key share;
    -- Both at once and in the same order for a move in the other direction.
    perform pg_advisory_xact_lock(k) from (
      select app_share_lock_key(t) as k from unnest(array[old.tenant_id, new.tenant_id]) t order by 1) x;
    update shares set revoked_at = now() where document_id = new.id and revoked_at is null;
    update handovers set state = 'withdrawn', decided_at = now() where document_id = new.id and state = 'open';
    insert into document_tags (tenant_id, document_id, tag_id, state, source)
      select new.tenant_id, new.id, n.id, 'confirmed', dt.source from document_tags dt
        join tags t on t.id = dt.tag_id
        join tags n on n.tenant_id = new.tenant_id and lower(n.name) = lower(t.name)
      where dt.document_id = new.id and dt.tenant_id = old.tenant_id and dt.state = 'confirmed'
      on conflict do nothing;
    delete from document_tags where document_id = new.id and tenant_id = old.tenant_id;
    delete from document_categories where document_id = new.id and tenant_id in (old.tenant_id, new.tenant_id);
    delete from document_suggestions where document_id = new.id;
    -- The title of these names a booking of the old owner's bank account.
    delete from links where document_id = new.id and kind = 'firefly';
    delete from deadlines where document_id = new.id and tenant_id = old.tenant_id and not derived;
    update deadlines set tenant_id = new.tenant_id where document_id = new.id and derived;
    -- A running job finishes for the old tenant; if it has to run again, it does
    -- so for the new one.
    begin
      update jobs set tenant_id = new.tenant_id where document_id = new.id and tenant_id = old.tenant_id and state <> 'done';
    exception when unique_violation then -- the new tenant has a waiting job with that key
      update jobs set tenant_id = new.tenant_id, dedupe_key = null
        where document_id = new.id and tenant_id = old.tenant_id and state <> 'done';
    end;
    update document_origins set channel_id = null where document_id = new.id;
    perform app_refresh_tag_names(new.id);
  end if;
  perform app_refresh_document_grants(new.id);
  return null;
end $$;
create trigger grants_insert after insert on documents for each row
  when (new.channel_id is not null) execute function app_document_moved();
create trigger grants_update after update of tenant_id, channel_id on documents for each row
  when (old.tenant_id is distinct from new.tenant_id or old.channel_id is distinct from new.channel_id)
  execute function app_document_moved();

create function app_refresh_tag_names(doc uuid) returns void language sql security definer set search_path = public, pg_temp as $$
  update documents d set tag_names = n.names
    from (select coalesce(string_agg(t.name, ' ' order by t.name), '') as names
          from documents o join document_tags dt on dt.document_id = o.id and dt.tenant_id = o.tenant_id and dt.state = 'confirmed'
          join tags t on t.id = dt.tag_id where o.id = doc) n
    where d.id = doc and d.tag_names <> n.names
$$;

create function app_document_tags_changed() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
begin
  perform app_refresh_tag_names(coalesce(new.document_id, old.document_id));
  perform app_refresh_document_grants(coalesce(new.document_id, old.document_id));
  return null;
end $$;
create trigger document_tags_changed after insert or update or delete on document_tags
  for each row execute function app_document_tags_changed();

create function app_share_check() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
begin
  if new.document_id is not null and not exists (
      select 1 from documents where id = new.document_id and tenant_id = new.owner_tenant for key share) then -- waits for a move
    raise exception 'only the owner can share a document' using errcode = 'insufficient_privilege';
  end if;
  -- A person can share with a group only as its member, and learns nothing about
  -- others. Jobs act without a user.
  if app_user() is not null then
    if not new.target_tenant = any (app_read_tenants())
       and not exists (select 1 from tenants where id = new.target_tenant and kind <> 'virtual') then
      raise exception 'no such target' using errcode = 'insufficient_privilege';
    end if;
    new.created_by := app_user();
  end if;
  return new;
end $$;
create trigger share_check before insert on shares for each row execute function app_share_check();

create function app_share_changed() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
begin
  perform pg_advisory_xact_lock(app_share_lock_key(new.owner_tenant));
  delete from document_grants where share_id = new.id and new.revoked_at is not null;
  insert into document_grants (document_id, share_id, owner_tenant, target_tenant, permission)
    select document_id, share_id, owner_tenant, target_tenant, permission from effective_shares where share_id = new.id
    on conflict (document_id, share_id) do update set permission = excluded.permission;
  return null;
end $$;
create trigger share_changed after insert or update on shares for each row execute function app_share_changed();

-- What a recipient writes along with the end of a share ends up in the owner's
-- history, so there is nothing to choose.
create function app_share_leave() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
begin
  if app_user() is not null and not new.owner_tenant = any (app_edit_tenants()) then
    if new.permission <> old.permission then
      raise exception 'only the owner can change a share' using errcode = 'insufficient_privilege';
    end if;
    new.revoked_at := now();
  end if;
  return new;
end $$;
create trigger share_leave before update on shares for each row execute function app_share_leave();

-- A recipient who ends a share cannot write into the owner's history or tell
-- the owner. A share that ends because the document moved is not meant here.
create function app_share_left() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
begin
  if app_user() is null or new.owner_tenant = any (app_edit_tenants()) or (new.document_id is not null
      and not exists (select 1 from documents where id = new.document_id and tenant_id = new.owner_tenant)) then
    return null;
  end if;
  insert into audit_log (tenant_id, document_id, user_id, actor_name, action, detail)
    select new.owner_tenant, new.document_id, app_user(), coalesce((select name from users where id = app_user()), ''), 'unshared',
      jsonb_strip_nulls(jsonb_build_object('to', t.name, 'permission', new.permission,
        'subject', case when new.tag_id is not null then 'tag' when new.channel_id is not null then 'channel' end,
        'name', coalesce((select name from tags where id = new.tag_id), (select name from channels where id = new.channel_id))))
    from tenants t where t.id = new.target_tenant;
  insert into events (type, tenant_id, document_id, audience, data)
    select case when d.id is null then 'membership' else 'document' end, new.owner_tenant, d.id, array[new.owner_tenant, new.target_tenant],
      case when d.id is null then '{}' else jsonb_build_object('id', d.id, 'status', d.status, 'step', coalesce(d.processing_step, '')) end
    from (select 1) x left join documents d on d.id = new.document_id;
  return null;
end $$;
create trigger share_left after update of revoked_at on shares for each row
  when (old.revoked_at is null and new.revoked_at is not null) execute function app_share_left();

create function app_correspondent_renamed() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
begin
  update documents set correspondent_name = new.name where tenant_id = new.tenant_id and correspondent_id = new.id;
  return null;
end $$;
create trigger correspondent_renamed after update of name on correspondents for each row
  when (old.name is distinct from new.name) execute function app_correspondent_renamed();

create function app_category_renamed() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
begin
  update documents set category_name = new.name where tenant_id = new.tenant_id and category_id = new.id;
  return null;
end $$;
create trigger category_renamed after update of name, key on categories for each row execute function app_category_renamed();

create function app_tag_renamed() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
begin
  perform app_refresh_tag_names(dt.document_id) from document_tags dt where dt.tag_id = new.id;
  return null;
end $$;
create trigger tag_renamed after update of name on tags for each row
  when (old.name is distinct from new.name) execute function app_tag_renamed();

-- A document that is a mail has nothing else to read, so sharing it means its text.
create function app_page_sync() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
begin
  new.owner_only := new.source = 'mail' and not exists (select 1 from documents where id = new.document_id and mime = 'message/rfc822');
  return new;
end $$;
create trigger page_sync before insert or update on pages for each row execute function app_page_sync();

-- Text search vector, and no embeddings for documents without AI. The row lock
-- makes an embedding job and a switch to "none" wait for each other.
create function app_chunk_sync() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
declare d record;
begin
  select lang, ai_policy into d from documents where id = new.document_id for share;
  if d.ai_policy = 'none' then
    new.embedding := null;
    new.embed_model := null;
  end if;
  new.tsv := to_tsvector(app_regconfig(d.lang), new.text) || to_tsvector('simple', new.text);
  return new;
end $$;
create trigger chunk_sync before insert or update of text, embedding, embed_model, tsv on chunks
  for each row execute function app_chunk_sync();

create function app_document_changed() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
begin
  if new.lang is distinct from old.lang then
    update chunks set tsv = '' where document_id = new.id; -- chunk_sync fills it
  end if;
  if new.ai_policy = 'none' and old.ai_policy <> 'none' then
    update chunks set embedding = null, embed_model = null where document_id = new.id and embedding is not null;
  end if;
  return null;
end $$;
create trigger chunks_follow after update of lang, ai_policy on documents for each row execute function app_document_changed();

create function app_norm(p_text text) returns text language sql immutable parallel safe
  return lower(regexp_replace(p_text, '[^[:alnum:].,]', '', 'g'));

create function app_fact_sync() returns trigger language plpgsql as $$
begin
  new.num := null;
  new.date := null;
  new.value := btrim(new.value);
  case new.type
    when 'money', 'number' then new.num := new.value::numeric;
    when 'date' then new.date := new.value::date;
    when 'iban' then new.value := upper(regexp_replace(new.value, '\s', '', 'g'));
    else null;
  end case;
  new.norm := app_norm(new.value);
  return new;
end $$;
create trigger fact_sync before insert or update on facts for each row execute function app_fact_sync();

---------------------------------------------------------------------------
-- Search
---------------------------------------------------------------------------

-- The read policy of documents once more, for SECURITY DEFINER functions. The
-- two must stay equal; TestSearchFunctionsMatchRowLevelSecurity compares them.
create view visible_documents as
  select d.id, d.tenant_id, d.title, d.correspondent_name, d.tsv from documents d where d.tenant_id = any ((select app_read_tenants())::uuid[])
    or (d.status <> 'trashed' and exists (select 1 from document_grants g where g.document_id = d.id
        and g.target_tenant = any ((select app_read_tenants())::uuid[])));

-- Under row-level security Postgres uses an index only for leakproof operators,
-- and @@, ilike and <% are not. These functions step around it. They return ids
-- and scores of what the caller may see, best first; join documents to filter
-- and to read. p_documents limits the search before p_limit counts: give it the
-- ids that match a filter. Without it the owner's trash is included.
-- The planner does not know how expensive it is to read long texts, hence no
-- sequential scans.
create function app_like(p_text text) returns text language sql immutable parallel safe
  return '%' || replace(replace(replace(p_text, '\', '\\'), '%', '\%'), '_', '\_') || '%';

create function app_fts_chunks(p_query tsquery, p_limit integer default null, p_documents uuid[] default null)
returns table (chunk_id uuid, document_id uuid, rank real)
language sql stable security definer set search_path = public, pg_temp set plan_cache_mode = force_custom_plan set enable_seqscan = off as $$
  with c as materialized ( -- the index first, not the documents one by one
    select id, document_id, tsv from chunks where tsv @@ p_query and (p_documents is null or document_id = any (p_documents))
      and (not owner_only or tenant_id = any (app_read_tenants())))
  select c.id, c.document_id, ts_rank(c.tsv, p_query) as r from c join visible_documents d on d.id = c.document_id
  order by r desc, c.id limit p_limit
$$;
-- Title, correspondent and tags.
create function app_fts_documents(p_query tsquery, p_limit integer default null, p_documents uuid[] default null)
returns table (document_id uuid, rank real)
language sql stable security definer set search_path = public, pg_temp set plan_cache_mode = force_custom_plan set enable_seqscan = off as $$
  select d.id, ts_rank(d.tsv, p_query) as r from visible_documents d
  where d.tsv @@ p_query and (p_documents is null or d.id = any (p_documents))
  order by r desc, d.id limit p_limit
$$;
-- Parts of words and typing errors. Score 1: the text is in there as it is. At
-- the default threshold of 0.6 two swapped letters are too many; 0.5
-- stays set until the end of the transaction.
create function app_trgm_titles(p_text text, p_limit integer default null, p_documents uuid[] default null)
returns table (document_id uuid, score real)
language sql stable security definer set search_path = public, pg_temp set plan_cache_mode = force_custom_plan set enable_seqscan = off as $$
  select set_config('pg_trgm.word_similarity_threshold', '0.5', true);
  select d.id, case when d.title ilike app_like(p_text) then 1 else word_similarity(p_text, d.title) end::real as r
  from visible_documents d
  where p_text <> '' and (d.title ilike app_like(p_text) or p_text <% d.title) and (p_documents is null or d.id = any (p_documents))
  order by r desc, d.id limit p_limit
$$;
create function app_trgm_correspondents(p_text text, p_limit integer default null, p_documents uuid[] default null)
returns table (document_id uuid, score real)
language sql stable security definer set search_path = public, pg_temp set plan_cache_mode = force_custom_plan set enable_seqscan = off as $$
  select set_config('pg_trgm.word_similarity_threshold', '0.5', true);
  select d.id, case when d.correspondent_name ilike app_like(p_text) then 1 else word_similarity(p_text, d.correspondent_name) end::real as r
  from visible_documents d
  where p_text <> '' and (d.correspondent_name ilike app_like(p_text) or p_text <% d.correspondent_name)
    and (p_documents is null or d.id = any (p_documents))
  order by r desc, d.id limit p_limit
$$;
-- p_text is normalized like facts.norm: IBANs, numbers, amounts.
create function app_trgm_facts(p_text text, p_limit integer default null, p_documents uuid[] default null)
returns table (fact_id uuid, document_id uuid, score real)
language sql stable security definer set search_path = public, pg_temp set plan_cache_mode = force_custom_plan set enable_seqscan = off as $$
  select set_config('pg_trgm.word_similarity_threshold', '0.5', true);
  with f as materialized (
    select id, document_id, norm from facts where app_norm(p_text) <> ''
      and (norm like app_like(app_norm(p_text)) or app_norm(p_text) <% norm) and (p_documents is null or document_id = any (p_documents)))
  select f.id, f.document_id, case when f.norm like app_like(app_norm(p_text)) then 1 else word_similarity(app_norm(p_text), f.norm) end::real as r
  from f join visible_documents d on d.id = f.document_id
  order by r desc, f.id limit p_limit
$$;

---------------------------------------------------------------------------
-- Functions for the application
---------------------------------------------------------------------------

-- Where the caller's own tags and category on a document go: null for editors
-- of the owner, who change the document itself, and if it is not visible.
-- Otherwise the person's tenant, or a business the document was shared with
-- directly, unless it was also shared with the person.
create function app_overlay_tenant(p_document uuid) returns uuid language sql stable set search_path = public, pg_temp as $$
  select coalesce(
    (select t.id from document_grants g join tenants t on t.id = g.target_tenant
      where g.document_id = d.id and t.id = any (app_edit_tenants()) and (t.kind = 'business' or t.user_id = app_user())
      order by t.kind = 'person' desc, t.id limit 1),
    (select t.id from tenants t where t.user_id = app_user()))
  from documents d where d.id = p_document and not d.tenant_id = any (app_edit_tenants())
$$;

-- Names of a tenant that may go to an AI provider, for prompts and chat tools.
-- A name that appears only on documents without AI would tell what they are
-- about, so it is left out. Built-in categories stay, under their key. A
-- correspondent needs a document with AI, because most are made automatically.
-- uses counts the documents with AI, for sorting and cutting.
create function app_vocabulary(p_tenant uuid) returns table (kind text, id uuid, name text, key text, uses bigint)
language sql stable security definer set search_path = public, pg_temp as $$
  with used as (
    select dt.tag_id as id, d.id as doc, d.ai_policy <> 'none' as ok from document_tags dt join documents d on d.id = dt.document_id
      where dt.tenant_id = p_tenant
    union select d.correspondent_id, d.id, d.ai_policy <> 'none' from documents d where d.tenant_id = p_tenant and d.correspondent_id is not null
    union select d.category_id, d.id, d.ai_policy <> 'none' from documents d where d.tenant_id = p_tenant and d.category_id is not null
    union select dc.category_id, d.id, d.ai_policy <> 'none' from document_categories dc join documents d on d.id = dc.document_id
      where dc.tenant_id = p_tenant),
  n as (select id, count(*) as total, count(*) filter (where ok) as ok from used group by id),
  names as (
    select 'tag' as kind, id, name, null::text as key from tags where tenant_id = p_tenant
    union all select 'correspondent', id, name, null from correspondents where tenant_id = p_tenant
    union all select 'category', id, name, key from categories where tenant_id = p_tenant)
  select v.kind, v.id, case when n.total > 0 and n.ok = 0 then v.key else v.name end, v.key, coalesce(n.ok, 0)
  from names v left join n using (id)
  where p_tenant = any (app_read_tenants())
    and (n.ok > 0 or v.key is not null or (n.total is null and v.kind <> 'correspondent'))
$$;

-- Creates a tenant for the current user, who becomes its admin. The others in
-- p_admins are invited. Only an instance admin who sets up a person without a
-- login names the managers directly, and then stays outside. Without a user see
-- auth.CreateTenant.
create function app_create_tenant(p_kind text, p_name text, p_color text, p_admins uuid[] default '{}') returns uuid
language plpgsql security definer set search_path = public, pg_temp as $$
declare
  tid uuid;
  me uuid := app_user();
  direct boolean := p_kind = 'person' and exists (select 1 from users where id = me and is_admin and disabled_at is null);
begin
  if me is null then raise exception 'no user' using errcode = 'insufficient_privilege'; end if;
  insert into tenants (kind, name, color) values (p_kind, p_name, coalesce(nullif(p_color, ''), '#d97706')) returning id into tid;
  if not direct or cardinality(p_admins) = 0 or me = any (p_admins) then
    insert into memberships (tenant_id, user_id, role, state) values (tid, me, 'admin', 'active');
  end if;
  insert into memberships (tenant_id, user_id, role, state)
    select distinct tid, u, 'admin', case when direct then 'active' else 'pending' end from unnest(p_admins) u where u <> me;
  return tid;
end $$;

-- Names of users, for the same purpose as app_directory.
create function app_directory_users() returns table (id uuid, name text)
language sql stable security definer set search_path = public, pg_temp as $$
  select u.id, u.name from users u where cardinality(app_read_tenants()) > 0 and u.disabled_at is null
$$;

-- A document's job belongs to its owner. An edit grantee may queue one, but
-- without a payload, and cannot change a job that waits already.
create function app_enqueue(p_id uuid, p_kind text, p_tenant uuid, p_document uuid, p_payload jsonb, p_run_at timestamptz, p_dedupe text)
returns uuid language plpgsql security definer set search_path = public, pg_temp as $$
declare
  jid uuid;
  editor boolean := not app_is_request() or coalesce(p_tenant = any (app_edit_tenants()), false);
begin
  if not editor and (coalesce(p_payload, '{}') <> '{}' or not exists (
      select 1 from document_grants g where g.document_id = p_document and g.owner_tenant = p_tenant
      and g.permission = 'edit' and g.target_tenant = any (app_edit_tenants()))) then
    raise exception 'no permission to queue a job for this tenant' using errcode = 'insufficient_privilege';
  end if;
  if p_document is not null then
    perform 1 from documents where id = p_document and tenant_id = p_tenant for key share; -- waits for a move
    if not found then
      raise exception 'the document does not belong to this tenant' using errcode = 'insufficient_privilege';
    end if;
  end if;
  insert into jobs as j (id, kind, tenant_id, document_id, payload, run_at, dedupe_key)
    values (p_id, p_kind, p_tenant, p_document, coalesce(p_payload, '{}'), coalesce(p_run_at, now()), nullif(p_dedupe, ''))
    on conflict (tenant_id, kind, dedupe_key) where state = 'queued' and dedupe_key is not null
    do update set run_at = least(j.run_at, excluded.run_at), payload = excluded.payload, document_id = excluded.document_id, updated_at = now()
      where editor
    returning j.id into jid;
  return jid;
end $$;

-- p_tenant is the owner of the document, or a tenant of the caller that has its
-- own news about a document it sees. The audience is fixed when the event is
-- written. People who have just lost access can be told by naming them in
-- p_audience; a request can name only tenants that p_tenant has dealt with.
create function app_publish(p_type text, p_tenant uuid, p_document uuid, p_user uuid, p_audience uuid[], p_data jsonb)
returns void language plpgsql security definer set search_path = public, pg_temp as $$
declare
  owned boolean := exists (select 1 from documents where id = p_document and tenant_id = p_tenant);
  member boolean := coalesce(p_tenant = any (app_read_tenants()), false);
begin
  if app_is_request() and not coalesce(case when p_tenant is null
      then p_user = app_user() and p_document is null and coalesce(cardinality(p_audience), 0) = 0
      else (member or owned)
        and (p_document is null or exists (select 1 from visible_documents where id = p_document))
        and (p_user is null or p_user is not distinct from app_user()
          or member and exists (select 1 from memberships m where m.tenant_id = p_tenant and m.user_id = p_user))
        and not exists (select 1 from unnest(p_audience) a where not coalesce(a = any (app_read_tenants()) or member and (
          exists (select 1 from shares s where s.owner_tenant = p_tenant and s.target_tenant = a)
          or exists (select 1 from handovers h where (h.from_tenant, h.to_tenant) in ((p_tenant, a), (a, p_tenant)))), false))
      end, false) then
    raise exception 'no permission to publish this event' using errcode = 'insufficient_privilege';
  end if;
  insert into events (type, tenant_id, document_id, user_id, audience, data)
    select p_type, p_tenant, p_document, p_user, coalesce(array_agg(distinct a), '{}'), coalesce(p_data, '{}')
    from (select p_tenant as a union select unnest(p_audience)
          union select target_tenant from document_grants where owned and document_id = p_document) x where a is not null;
end $$;

create function app_audit(p_tenant uuid, p_document uuid, p_action text, p_detail jsonb)
returns void language plpgsql security definer set search_path = public, pg_temp as $$
begin
  if app_is_request() and not coalesce(
      (p_document is null or exists (select 1 from documents where id = p_document and tenant_id = p_tenant))
      and (p_tenant = any (app_edit_tenants()) or exists (
        select 1 from document_grants g where g.document_id = p_document and g.owner_tenant = p_tenant
        and g.permission = 'edit' and g.target_tenant = any (app_edit_tenants()))), false) then
    raise exception 'no permission to write this audit log' using errcode = 'insufficient_privilege';
  end if;
  insert into audit_log (tenant_id, document_id, user_id, actor_name, action, detail)
    values (p_tenant, p_document, app_user(), coalesce((select name from users where id = app_user()), ''), p_action, coalesce(p_detail, '{}'));
end $$;

-- The recipient of an offer cannot write into the sender's history.
create function app_handover_declined() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
begin
  insert into audit_log (tenant_id, document_id, user_id, actor_name, action, detail)
    values (new.from_tenant, new.document_id, app_user(), coalesce((select name from users where id = app_user()), ''), 'handover_declined',
      jsonb_build_object('fromTenantId', new.from_tenant, 'toTenantId', new.to_tenant));
  return null;
end $$;
create trigger handover_declined after update of state on handovers for each row
  when (old.state = 'open' and new.state = 'declined') execute function app_handover_declined();

-- Locks documents the caller sees for a change, readers included, since they
-- set tags of their own. With p_key also against references from other tables:
-- for a move or a deletion.
create function app_lock_documents(p_ids uuid[], p_key boolean default false) returns void
language plpgsql security definer set search_path = public, pg_temp as $$
begin
  if p_key then
    perform 1 from documents where id = any (p_ids) and id in (select id from visible_documents) order by id for update;
  else
    perform 1 from documents where id = any (p_ids) and id in (select id from visible_documents) order by id for no key update;
  end if;
end $$;

-- Locks an open offer for an editor of either side, the document first. The
-- recipient cannot see that document, so this is not left to the caller.
create function app_lock_handover(p_id uuid, p_key boolean default false) returns void
language plpgsql security definer set search_path = public, pg_temp as $$
declare doc uuid;
begin
  select document_id into doc from handovers where id = p_id and state = 'open'
    and (to_tenant = any (app_edit_tenants()) or from_tenant = any (app_edit_tenants()));
  if not found then return; end if;
  if p_key then
    perform 1 from documents where id = doc for update;
  else
    perform 1 from documents where id = doc for no key update;
  end if;
  perform 1 from handovers where id = p_id for update;
end $$;

-- Moves the document to the recipient, who cannot see it before. Returns its id.
create function app_accept_handover(p_id uuid) returns uuid
language plpgsql security definer set search_path = public, pg_temp as $$
declare h handovers;
begin
  perform app_lock_handover(p_id, true);
  select * into h from handovers where id = p_id and state = 'open' and to_tenant = any (app_edit_tenants()) for update;
  if not found then raise exception 'no such handover' using errcode = 'no_data_found'; end if;
  update handovers set state = 'accepted', decided_at = now() where id = h.id;
  update documents set tenant_id = h.to_tenant, updated_at = now() where id = h.document_id and tenant_id = h.from_tenant;
  if not found then raise exception 'the document has moved on' using errcode = 'no_data_found'; end if;
  insert into audit_log (tenant_id, document_id, user_id, actor_name, action, detail)
    select t, h.document_id, app_user(), coalesce((select name from users where id = app_user()), ''), 'handover_accepted',
      jsonb_build_object('fromTenantId', h.from_tenant, 'toTenantId', h.to_tenant)
    from unnest(array[h.from_tenant, h.to_tenant]) t;
  return h.document_id;
end $$;

-- A device has one endpoint, whoever uses it. The last login gets its messages.
create function app_register_push(p_endpoint text, p_p256dh text, p_auth text, p_user_agent text) returns void
language plpgsql security definer set search_path = public, pg_temp as $$
begin
  if app_user() is null then raise exception 'no user' using errcode = 'insufficient_privilege'; end if;
  insert into push_subscriptions (user_id, endpoint, p256dh, auth, user_agent)
    values (app_user(), p_endpoint, p_p256dh, p_auth, coalesce(p_user_agent, ''))
    on conflict (endpoint) do update set user_id = excluded.user_id, p256dh = excluded.p256dh, auth = excluded.auth,
      user_agent = excluded.user_agent, created_at = now();
end $$;

-- Devices a job may notify, for one user or for all active members of a tenant.
-- Besides its own members the job's tenant reaches whom it invited, shares with
-- or offers a document to. Only for jobs: people never see others' devices.
create function app_push_targets(p_user uuid, p_tenant uuid)
returns table (user_id uuid, locale text, endpoint text, p256dh text, auth text)
language sql stable security definer set search_path = public, pg_temp as $$
  with mine as (select unnest(app_read_tenants()) as id),
  near as (
    select id from mine
    union select s.target_tenant from shares s join mine on mine.id = s.owner_tenant where s.revoked_at is null
    union select h.to_tenant from handovers h join mine on mine.id = h.from_tenant where h.state = 'open')
  select u.id, u.locale, p.endpoint, p.p256dh, p.auth
  from push_subscriptions p join users u on u.id = p.user_id and u.disabled_at is null
  where app_user() is null and exists (
    select 1 from memberships m where m.user_id = u.id
      and ((m.tenant_id = p_tenant and m.state = 'active' and m.tenant_id in (select id from near))
        or (m.user_id = p_user and (m.tenant_id in (select id from near) and m.state = 'active'
                                    or m.tenant_id in (select id from mine) and m.state = 'pending'))))
$$;
-- The push service says that a device is gone.
create function app_drop_push_subscription(p_endpoint text) returns void
language sql security definer set search_path = public, pg_temp as $$
  delete from push_subscriptions where endpoint = p_endpoint and app_user() is null
$$;

-- Removes files no document or export uses any more, e.g. after a permanent
-- delete or a move. A Put within min_age keeps a file alive.
create function app_delete_orphan_blobs(p_tenant uuid, min_age interval) returns bigint
language plpgsql security definer set search_path = public, pg_temp as $$
declare n bigint;
begin
  if app_is_request() and not p_tenant = any (app_admin_tenants()) then
    raise exception 'not an admin of this tenant' using errcode = 'insufficient_privilege';
  end if;
  delete from blobs b where b.tenant_id = p_tenant and b.touched_at < now() - min_age
    and not exists (select 1 from document_files f where f.tenant_id = b.tenant_id and f.sha256 = b.sha256)
    and not exists (select 1 from export_volumes v where v.tenant_id = b.tenant_id and v.sha256 = b.sha256);
  get diagnostics n = row_count;
  return n;
end $$;

---------------------------------------------------------------------------
-- Metrics: numbers only, no names or titles
---------------------------------------------------------------------------

create view metrics_jobs as
  select kind, state, count(*) as n,
    coalesce(extract(epoch from now() - min(run_at) filter (where state = 'queued' and run_at <= now())), 0)::float8 as oldest_seconds
  from jobs where state <> 'done' group by kind, state;
create view metrics_documents as select status, count(*) as n from documents group by status;
create view metrics_blobs as select count(*) as n, coalesce(sum(size), 0)::bigint as bytes from blobs;
create view metrics_channels as
  select id, kind, extract(epoch from coalesce(last_ok_at, created_at))::float8 as last_ok, last_error is not null as failing
  from channels where enabled and kind in ('jmap', 'imap', 'watch', 'escl');

---------------------------------------------------------------------------
-- Ownership and execute rights
---------------------------------------------------------------------------

do $$
declare f record;
begin
  for f in select p.oid::regprocedure as sig from pg_proc p where p.pronamespace = 'public'::regnamespace
           and p.prosecdef and p.proname like 'app\_%' loop
    execute format('revoke all on function %s from public', f.sig);
    execute format('alter function %s owner to aktenfuchs_internal', f.sig);
  end loop;
end $$;
revoke all on function app_protect(regclass), app_protect_tenant_table(regclass, text),
  app_protect_document_table(regclass, boolean) from public;

alter view effective_shares owner to aktenfuchs_internal;
alter view visible_documents owner to aktenfuchs_internal;
alter view metrics_jobs owner to aktenfuchs_internal;
alter view metrics_documents owner to aktenfuchs_internal;
alter view metrics_blobs owner to aktenfuchs_internal;
alter view metrics_channels owner to aktenfuchs_internal;
grant select on metrics_jobs, metrics_documents, metrics_blobs, metrics_channels to aktenfuchs_metrics;

grant execute on function app_create_tenant(text, text, text, uuid[]), app_directory(), app_directory_users(),
  app_lock_documents(uuid[], boolean), app_lock_handover(uuid, boolean), app_accept_handover(uuid), app_delete_orphan_blobs(uuid, interval), app_push_targets(uuid, uuid),
  app_drop_push_subscription(text), app_register_push(text, text, text, text), app_vocabulary(uuid),
  app_fts_chunks(tsquery, integer, uuid[]), app_fts_documents(tsquery, integer, uuid[]),
  app_trgm_titles(text, integer, uuid[]), app_trgm_correspondents(text, integer, uuid[]),
  app_trgm_facts(text, integer, uuid[]) to aktenfuchs_app;
grant execute on function app_enqueue(uuid, text, uuid, uuid, jsonb, timestamptz, text),
  app_publish(text, uuid, uuid, uuid, uuid[], jsonb), app_audit(uuid, uuid, text, jsonb)
  to aktenfuchs_app, aktenfuchs_jobs, aktenfuchs_ingress, aktenfuchs_auth;
