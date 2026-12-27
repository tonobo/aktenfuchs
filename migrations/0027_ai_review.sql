-- What a review of the permission, the caps and the own AI has found.

set local lock_timeout = '5s';

---------------------------------------------------------------------------
-- The text of a mail goes to no AI if a document that came with it is
-- "without AI". Each attachment carries that text, and a mail can be a document
-- itself, so the policy of the document alone does not tell.
---------------------------------------------------------------------------

-- Which documents came with the same mail. A document can have come with
-- several, and arrive again with another one. mail is
--   key:  the hash of what the sender wrote, see ingest_mails; for documents
--         that are older than this table or come back from an export, and whose
--         mail has no Message-ID, the hash of its text on them
--   id:   the hash of the Message-ID
--   doc:  only in what is older than this table: a mail with its parts
-- archive is the tenant it arrived at. It stays after a handover, and the same
-- mail in the archive of somebody else is another one.
create table document_mails (
  archive     uuid not null,
  mail        text not null,
  document_id uuid not null references documents on delete cascade,
  primary key (archive, mail, document_id)
);
create index document_mails_document on document_mails (document_id);
select app_protect('document_mails'); -- the program only asks app_mail_closed

-- All archives that a document has been in are taken for that of its arrival.
with home as materialized (
    select id as doc, tenant_id as archive from documents
    union select d.id, a.tenant_id from audit_log a join documents d on d.id = a.document_id where a.action in ('moved', 'handover_accepted')),
  mails as (
    select 'id:' || md5(o.source ->> 'messageId') as mail, o.document_id as doc from document_origins o where o.source ->> 'messageId' <> ''
    union select 'id:' || md5(d.source ->> 'messageId'), d.id from documents d where d.source ->> 'messageId' <> ''
    union select 'key:' || m.mail_key, m.document_id from ingest_mails m
    union select 'key:text:' || md5(p.text), d.id from pages p join documents d on d.id = p.document_id where p.owner_only and p.text <> '' and coalesce(d.source ->> 'messageId', '') = ''
    union select 'doc:' || d.id, x.id from documents d join links l on l.document_id = d.id and l.kind = 'document' cross join lateral (values (d.id), (l.target_document_id)) x(id) where d.mime = 'message/rfc822')
insert into document_mails (archive, mail, document_id) select h.archive, m.mail, m.doc from mails m join home h on h.doc = m.doc;

-- Whoever stores a document need not think of these.
create function app_mail_of_origin() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
begin
  insert into document_mails (archive, mail, document_id) select d.tenant_id, 'id:' || md5(new.source ->> 'messageId'), d.id from documents d where d.id = new.document_id
    on conflict do nothing;
  return null;
end $$;
create trigger mail_of_origin after insert on document_origins for each row when (new.source ->> 'messageId' <> '') execute function app_mail_of_origin();

-- Notes the mails of a document of the caller: by the keys of ingest_mails, and
-- those that p_from came with, of which it was made.
create function app_join_mails(p_document uuid, p_keys text[], p_from uuid[]) returns void
language plpgsql security definer set search_path = public, pg_temp as $$
declare home uuid := (select d.tenant_id from documents d where d.id = p_document and d.tenant_id = any (app_edit_tenants()));
begin
  if home is null then raise exception 'not a document of the caller' using errcode = 'insufficient_privilege'; end if;
  insert into document_mails (archive, mail, document_id)
    select home, 'key:' || k, p_document from unnest(p_keys) k
    union select m.archive, m.mail, p_document from document_mails m join documents d on d.id = m.document_id and d.tenant_id = any (app_edit_tenants()) where m.document_id = any (p_from)
    order by 1, 2 on conflict do nothing;
end $$;

-- Whether the mails that a document came with are closed to the AI.
create function app_mail_none(p_document uuid) returns boolean
language sql stable security definer set search_path = public, pg_temp as $$
  select exists (select 1 from document_mails a join document_mails b on b.archive = a.archive and b.mail = a.mail
    join documents d on d.id = b.document_id and d.ai_policy <> 'standard' where a.document_id = p_document)
$$;

-- The same for a caller who sees the document. Of an attachment that is the text
-- and the subject of the mail, of a document that is a mail (message/rfc822)
-- everything.
create function app_mail_closed(p_document uuid) returns boolean
language sql stable security definer set search_path = public, pg_temp as $$
  select app_mail_none(p_document) and exists (select 1 from visible_documents v where v.id = p_document)
$$;

-- All these documents that the caller sees and that are not without AI themselves.
create function app_closed_mails() returns uuid[]
language sql stable security definer set search_path = public, pg_temp as $$
  select coalesce(array_agg(distinct a.document_id), '{}') from documents d join document_mails b on b.document_id = d.id
    join document_mails a on a.archive = b.archive and a.mail = b.mail join documents x on x.id = a.document_id and x.ai_policy = 'standard' join visible_documents v on v.id = x.id
  where d.ai_policy <> 'standard'
$$;
create index documents_none on documents (id) where ai_policy <> 'standard';

-- Who stores a vector of a mail and who closes the mail wait for each other. The
-- lock comes after that on the document and before those on its passages.
create function app_lock_mails(p_document uuid, p_shared boolean) returns void
language plpgsql security definer set search_path = public, pg_temp as $$
declare k bigint;
begin
  for k in select hashtextextended('mail:' || archive || mail, 0) from document_mails where document_id = p_document order by archive, mail loop
    if p_shared then perform pg_advisory_xact_lock_shared(k); else perform pg_advisory_xact_lock(k); end if;
  end loop;
end $$;

-- Removes the vectors that were made of the mails of a document before.
create function app_forget_mails(p_document uuid) returns void
language sql security definer set search_path = public, pg_temp as $$
  update chunks c set embedding = null from documents d
  where d.id = c.document_id and c.embedding is not null and (c.owner_only or d.mime = 'message/rfc822')
    and d.id in (select b.document_id from document_mails a join document_mails b on b.archive = a.archive and b.mail = a.mail where a.document_id = p_document)
$$;

-- As in 0001, and with the mail. To take a vector away needs no lock on the
-- document, so that closing a mail does not wait for its other documents. A new
-- vector for a closed mail is an error: a worker that does not know about mails
-- goes on until none is missing, and would send the text again without end.
create or replace function app_chunk_sync() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
declare d record;
begin
  if tg_op = 'UPDATE' and new.embedding is null and new.text = old.text and new.tsv is not distinct from old.tsv then
    new.embed_model := null;
    return new;
  end if;
  select lang, ai_policy, mime into d from documents where id = new.document_id for share;
  if new.embedding is not null and d.ai_policy <> 'none' and (new.owner_only or d.mime = 'message/rfc822') then
    perform app_lock_mails(new.document_id, true);
    if app_mail_none(new.document_id) then
      if tg_op = 'UPDATE' and d.ai_policy <> 'none' and old.embedding is null then raise exception 'the mail of document % is without AI', new.document_id; end if;
      d.ai_policy := 'none';
    end if;
  end if;
  if d.ai_policy = 'none' then
    new.embedding := null;
    new.embed_model := null;
  end if;
  new.tsv := to_tsvector(app_regconfig(d.lang), new.text) || to_tsvector('simple', new.text);
  return new;
end $$;

create or replace function app_document_changed() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
begin
  if new.lang is distinct from old.lang then
    update chunks set tsv = '' where document_id = new.id; -- chunk_sync fills it
  end if;
  if new.ai_policy = 'none' and old.ai_policy <> 'none' then
    update chunks set embedding = null, embed_model = null where document_id = new.id and embedding is not null;
    perform app_lock_mails(new.id, false);
    perform app_forget_mails(new.id);
  end if;
  return null;
end $$;

-- A document without AI has come with a mail that others have come with, too.
create function app_mail_joined() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
begin
  perform pg_advisory_xact_lock(hashtextextended('mail:' || new.archive || new.mail, 0));
  if app_mail_none(new.document_id) then perform app_forget_mails(new.document_id); end if;
  return null;
end $$;
create trigger mail_joined after insert on document_mails for each row execute function app_mail_joined();

-- What was made before this migration.
update chunks c set embedding = null from documents d
  where d.id = c.document_id and c.embedding is not null and (c.owner_only or d.mime = 'message/rfc822') and app_mail_none(d.id);

create function app_names_open(d documents) returns boolean language sql stable set search_path = public, pg_temp as $$
  select d.ai_policy <> 'none' and d.status <> 'trashed' and case when d.mime = 'message/rfc822' then not app_mail_none(d.id) else true end
$$;

-- As in 0026, but names that only such a mail has are left out, too.
create or replace function app_vocabulary(p_tenant uuid) returns table (kind text, id uuid, name text, key text, uses bigint)
language sql stable security definer set search_path = public, pg_temp as $$
  with used as (
    select dt.tag_id as id, d.id as doc, app_names_open(d) as ok from document_tags dt join documents d on d.id = dt.document_id where dt.tenant_id = p_tenant
    union select d.correspondent_id, d.id, app_names_open(d) from documents d where d.tenant_id = p_tenant and d.correspondent_id is not null
    union select d.category_id, d.id, app_names_open(d) from documents d where d.tenant_id = p_tenant and d.category_id is not null
    union select dc.category_id, d.id, app_names_open(d) from document_categories dc join documents d on d.id = dc.document_id where dc.tenant_id = p_tenant),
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

---------------------------------------------------------------------------
-- Permission and own accounts
---------------------------------------------------------------------------

-- As in 0025. Whoever is blocked spends nothing any more, also not through the
-- documents that still arrive for them.
create or replace function app_ai_current(u users) returns boolean
language sql stable set search_path = public, pg_temp as $$
  select u.ai_allowed and u.disabled_at is null and (u.is_admin or coalesce(least(u.access_until, u.ai_until) > now(), true))
$$;

alter table ai_accounts
  add column revision    bigint not null default 1, -- another one after each change: requests made for an older one do not go out
  add column rests_until timestamptz;               -- it did not answer, so no document tries it before

-- Who has decided last where the documents go. The other admins are told.
alter table ai_tenants
  add column set_by uuid references users on delete set null,
  add column set_at timestamptz;

-- As in 0026, for the note of app_ai_note.
drop trigger only_reads_note on ai_accounts;
create trigger only_reads_note before update on ai_accounts for each row
  when (current_setting('app.only_reads', true) = 'on'
    and to_jsonb(new) - '{problem,problem_at,rests_until}'::text[] is distinct from to_jsonb(old) - '{problem,problem_at,rests_until}'::text[]) execute function app_refuse_change();

-- Whose request a reservation is for. Nobody else can settle or release it.
delete from ai_reservations;
alter table ai_reservations
  add column user_id   uuid,
  add column tenant_id uuid,
  add check (eur >= 0 and eur < 'Infinity');
-- The programs write only through app_ai_settle.
drop policy app_insert on ai_usage;
revoke insert on ai_usage from aktenfuchs_app;
alter table ai_usage add constraint ai_usage_amounts check (tokens_in >= 0 and tokens_cached >= 0 and tokens_out >= 0 and pages >= 0
  and cost >= 0 and cost < 'Infinity' and cost_eur >= 0 and cost_eur < 'Infinity') not valid;

-- As in 0022. To read an archive is not enough to use its account.
create or replace function app_ai_decider(p_tenant uuid, p_purpose text) returns uuid
language plpgsql stable security definer set search_path = public, pg_temp as $$
begin
  if p_purpose is null or p_purpose not in ('chat', 'document', 'search') then
    raise exception 'unknown purpose' using errcode = 'invalid_parameter_value';
  end if;
  if p_tenant is not null and not coalesce(p_tenant = any (case when p_purpose = 'document' then app_edit_tenants() else app_read_tenants() end), false) then
    raise exception 'not a tenant of the caller' using errcode = 'insufficient_privilege';
  end if;
  if p_purpose = 'document' and p_tenant is not null then return p_tenant; end if;
  if app_user() is null then raise exception 'nobody asks' using errcode = 'insufficient_privilege'; end if;
  return (select t.id from tenants t where t.user_id = app_user());
end $$;

drop function app_ai_route(uuid, text);
create function app_ai_route(p_tenant uuid, p_purpose text) returns table (own boolean, account uuid, kind text, base_url text, secret bytea,
  has_scan_key boolean, model_chat text, model_extract text, model_embed text, traits jsonb, problem text, revision bigint, rests boolean)
language sql stable security definer set search_path = public, pg_temp as $$
  select app_ai_is_own(d.id), a.id, a.kind, a.base_url, a.secret, a.has_scan_key, a.model_chat, a.model_extract, a.model_embed, a.traits, a.problem,
    a.revision, coalesce(a.rests_until > now(), false)
  from (select app_ai_decider(p_tenant, p_purpose) as id offset 0) d left join ai_accounts a on a.id = app_ai_account(d.id)
$$;

-- As in 0022. p_revision is that of the account the request was made for.
drop function app_ai_reserve(uuid, text, numeric, uuid, integer, uuid);
create function app_ai_reserve(p_tenant uuid, p_purpose text, p_eur numeric, p_answer uuid, p_seconds integer, p_account uuid, p_revision bigint,
  out reservation uuid, out refused text)
language plpgsql security definer set search_path = public, pg_temp as $$
declare
  decider uuid := app_ai_decider(p_tenant, p_purpose);
  who uuid := app_user();
  s record;
  mine record;
  may_user boolean := false;
  may_total boolean := false;
begin
  if p_eur is null or not (p_eur >= 0 and p_eur < 'Infinity') or p_seconds is null or p_seconds not between 1 and 3600 then
    raise exception 'not an amount to reserve' using errcode = 'invalid_parameter_value';
  end if;
  -- The vector of a search costs next to nothing and must not wait.
  if p_purpose <> 'search' then
    perform pg_advisory_xact_lock(hashtextextended('aktenfuchs.ai', 0));
  end if;
  if app_ai_is_own(decider) then
    refused := app_ai_own_refusal(decider);
    if refused in ('own_off', 'own_stopped') then return; end if;
    refused := null; -- the cap is looked at below, an answer may end
    if app_ai_account(decider) is distinct from p_account or (select a.revision from ai_accounts a where a.id = p_account) is distinct from p_revision then
      refused := 'changed';
      return;
    end if;
    select true as allowed, a.user_id, a.cap,
        (select coalesce(sum(u.cost_eur), 0) from ai_usage u where u.at >= date_trunc('month', now()) and u.account_id = a.id) as spent,
        (select coalesce(sum(x.eur), 0) from ai_reservations x where x.expires_at > clock_timestamp() and x.account_id = a.id) as held,
        null::numeric as total_cap, 0::numeric as total_spent, 0::numeric as total_held
      into s from ai_accounts a where a.id = p_account;
    who := s.user_id;
  else
    if p_account is not null then
      refused := 'changed';
      return;
    end if;
    if p_purpose = 'document' and p_tenant is not null then who := app_ai_payer(p_tenant); end if;
    select * into s from app_ai_state(who);
  end if;
  if not s.allowed then
    refused := 'not_allowed';
    return;
  end if;
  if p_answer is not null then
    select coalesce(bool_or(r.crossed_user), false) as u, coalesce(bool_or(r.crossed_total), false) as t into mine
      from ai_reservations r where r.answer_id = p_answer and r.payer_id = who and r.account_id is not distinct from p_account and r.expires_at > clock_timestamp();
    may_user := mine.u;
    may_total := mine.t;
  end if;
  if s.spent >= s.cap and not may_user then
    refused := case when p_account is null then 'cap' else 'own_cap' end;
  elsif s.total_spent >= s.total_cap and not may_total then
    refused := 'cap_total';
  elsif p_purpose <> 'search' and (s.spent + s.held >= s.cap and not may_user or s.total_spent + s.total_held >= s.total_cap and not may_total) then
    refused := 'busy';
  end if;
  if refused is not null then return; end if;
  delete from ai_reservations r where r.expires_at < clock_timestamp();
  insert into ai_reservations (payer_id, purpose, eur, answer_id, expires_at, account_id, user_id, tenant_id)
    values (who, p_purpose, p_eur, p_answer, clock_timestamp() + make_interval(secs => p_seconds), p_account, app_user(), p_tenant) returning id into reservation;
end $$;

-- Takes a reservation away if it is one of the caller. The ones that say that an
-- answer may end are nobody's.
create function app_ai_take(p_reservation uuid) returns ai_reservations
language sql security definer set search_path = public, pg_temp as $$
  delete from ai_reservations x where x.id = p_reservation and not x.crossed_user and not x.crossed_total
    and x.user_id is not distinct from app_user() and (x.user_id is not null or x.tenant_id = any (app_edit_tenants())) returning *
$$;

-- Books what the request of a reservation has cost. Who pays, for what and with
-- which account was decided when it went out.
drop function app_ai_settle(uuid, uuid, uuid, text, text, text, text, bigint, bigint, bigint, integer, numeric, text, numeric, boolean, uuid);
create function app_ai_settle(p_reservation uuid, p_document uuid, p_provider text, p_model text, p_operation text,
  p_in bigint, p_cached bigint, p_out bigint, p_pages integer, p_cost numeric, p_currency text, p_eur numeric, p_priced boolean) returns void
language plpgsql security definer set search_path = public, pg_temp as $$
declare
  r ai_reservations;
  s record;
begin
  perform pg_advisory_xact_lock(hashtextextended('aktenfuchs.ai', 0));
  r := app_ai_take(p_reservation);
  if r.id is null then raise exception 'no such reservation of the caller' using errcode = 'insufficient_privilege'; end if;
  if r.account_id is null then
    select x.cap, x.spent, x.total_cap, x.total_spent into s from app_ai_state(r.payer_id) x;
  else
    select (select a.cap from ai_accounts a where a.id = r.account_id) as cap, null::numeric as total_cap, 0::numeric as total_spent,
        (select coalesce(sum(u.cost_eur), 0) from ai_usage u where u.at >= date_trunc('month', now()) and u.account_id = r.account_id) as spent into s;
  end if;
  insert into ai_usage (tenant_id, document_id, user_id, provider, model, operation, tokens_in, tokens_cached, tokens_out, pages, cost, currency,
      payer_id, purpose, cost_eur, priced, account_id)
    values (coalesce(r.tenant_id, (select t.id from tenants t where t.user_id = app_user())), (select v.id from visible_documents v where v.id = p_document), app_user(),
      p_provider, p_model, p_operation, p_in, p_cached, p_out, p_pages, p_cost, p_currency, r.payer_id, r.purpose, p_eur, p_priced, r.account_id);
  if r.answer_id is not null and (s.spent < s.cap and s.spent + p_eur >= s.cap or s.total_spent < s.total_cap and s.total_spent + p_eur >= s.total_cap) then
    insert into ai_reservations (payer_id, purpose, eur, answer_id, crossed_user, crossed_total, expires_at, account_id)
      values (r.payer_id, r.purpose, 0, r.answer_id, coalesce(s.spent + p_eur >= s.cap, false), coalesce(s.total_spent + p_eur >= s.total_cap, false),
        clock_timestamp() + interval '1 hour', r.account_id);
  end if;
end $$;

create or replace function app_ai_release(p_reservation uuid) returns void
language sql security definer set search_path = public, pg_temp as $$ select app_ai_take(p_reservation) $$;

-- As in 0022. p_rests: documents wait some minutes before the next try. Notes
-- about an older revision come too late.
drop function app_ai_note(uuid, text, uuid, text);
create function app_ai_note(p_tenant uuid, p_purpose text, p_account uuid, p_revision bigint, p_problem text, p_rests boolean) returns void
language sql security definer set search_path = public, pg_temp as $$
  update ai_accounts a set problem = p_problem,
    problem_at = case when p_problem is null then null when a.problem is distinct from p_problem then now() else a.problem_at end,
    rests_until = case when p_rests then now() + interval '10 minutes' when p_problem is null then null else a.rests_until end
  where a.id = p_account and a.revision = p_revision and app_ai_account(app_ai_decider(p_tenant, p_purpose)) = a.id
    and (a.problem is distinct from p_problem or p_rests or p_problem is null and a.rests_until is not null)
$$;

create or replace function app_ai_own_save(p jsonb, p_secret bytea) returns void
language plpgsql security definer set search_path = public, pg_temp as $$
declare acc uuid;
begin
  if app_user() is null then raise exception 'no user' using errcode = 'insufficient_privilege'; end if;
  insert into ai_accounts as a (user_id, kind, base_url, secret, has_scan_key, model_chat, model_extract, model_embed, traits)
    values (app_user(), p ->> 'kind', p ->> 'baseUrl', p_secret, (p ->> 'hasScanKey')::boolean, p ->> 'modelChat', p ->> 'modelExtract', p ->> 'modelEmbed', p -> 'traits')
    on conflict (user_id) do update set kind = excluded.kind, base_url = excluded.base_url, secret = excluded.secret, has_scan_key = excluded.has_scan_key,
      model_chat = excluded.model_chat, model_extract = excluded.model_extract, model_embed = excluded.model_embed, traits = excluded.traits,
      problem = null, problem_at = null, rests_until = null, revision = a.revision + 1
    returning a.id into acc;
  insert into ai_tenants as x (tenant_id, own, account_id, set_by, set_at) select t.id, true, acc, app_user(), now() from tenants t where t.user_id = app_user()
    on conflict (tenant_id) do update set own = true, account_id = acc, set_by = excluded.set_by, set_at = excluded.set_at;
end $$;

create or replace function app_ai_tenant_set(p_tenant uuid, p_goes text, p_others boolean) returns boolean
language plpgsql security definer set search_path = public, pg_temp as $$
declare
  acc uuid := (select a.id from ai_accounts a where a.user_id = app_user());
begin
  if not coalesce(p_tenant = any (app_admin_tenants()), false) or p_goes = 'mine' and acc is null
      or not exists (select 1 from tenants t where t.id = p_tenant and t.kind <> 'virtual' and (t.user_id is null or t.user_id = app_user())) then
    return false;
  end if;
  insert into ai_tenants (tenant_id) values (p_tenant) on conflict do nothing;
  if p_others is not null then update ai_tenants set others = p_others where tenant_id = p_tenant; end if;
  if p_goes = 'mine' then
    update ai_tenants set own = true, account_id = acc, set_by = app_user(), set_at = now() where tenant_id = p_tenant and account_id is distinct from acc;
  elsif p_goes = 'installation' then
    update ai_tenants set own = false, account_id = null, set_by = app_user(), set_at = now() where tenant_id = p_tenant and own;
  end if;
  return true;
end $$;

-- The archive of the person, and those that they manage alone, go to the
-- installation again, as the person was told. For all others an admin has to
-- decide, so their documents wait.
create or replace function app_ai_own_remove() returns void
language plpgsql security definer set search_path = public, pg_temp as $$
begin
  update ai_tenants x set account_id = null, set_by = app_user(), set_at = now(),
      own = not (t.user_id is not distinct from app_user() or t.id = any (app_admin_tenants()) and not exists (select 1 from memberships m join users u on u.id = m.user_id and u.disabled_at is null
        where m.tenant_id = t.id and m.role = 'admin' and m.state = 'active' and m.user_id <> app_user()))
    from tenants t where t.id = x.tenant_id
      and (x.account_id = (select a.id from ai_accounts a where a.user_id = app_user()) or x.own and t.user_id = app_user());
  delete from ai_accounts where user_id = app_user();
end $$;

-- As in 0022, with whom the documents go to and who has decided it.
drop function app_ai_my_tenants();
create function app_ai_my_tenants() returns table (id uuid, name text, person boolean, goes text, owner text, others boolean,
  kind text, base_url text, set_by text, set_by_me boolean, set_at timestamptz)
language sql stable security definer set search_path = public, pg_temp as $$
  select t.id, t.name, t.user_id is not null, case when not coalesce(x.own, false) then 'installation' when a.id is null then 'stopped' when a.user_id = app_user() then 'mine' else 'other' end,
    coalesce(u.name, ''), coalesce(x.others, false), coalesce(a.kind, ''), coalesce(a.base_url, ''), coalesce(w.name, ''), coalesce(x.set_by = app_user(), false), x.set_at
  from tenants t left join ai_tenants x on x.tenant_id = t.id left join ai_accounts a on a.id = app_ai_account(t.id) left join users u on u.id = a.user_id
    left join users w on w.id = x.set_by
  where t.kind <> 'virtual' and t.id = any (app_admin_tenants()) and (t.user_id is null or t.user_id = app_user())
  order by t.user_id is null, lower(t.name), t.id
$$;

-- What another admin has changed about that since the caller has dismissed the
-- tip about it, or has become an admin.
create function app_ai_moved() returns table (who text, names text)
language sql stable security definer set search_path = public, pg_temp as $$
  select string_agg(distinct w.name, ', '), string_agg(distinct t.name, ', ') from ai_tenants x join tenants t on t.id = x.tenant_id and t.user_id is null
    join memberships m on m.tenant_id = t.id and m.user_id = app_user() and m.role = 'admin' and m.state = 'active' join users w on w.id = x.set_by
  where t.id = any (app_admin_tenants()) and x.set_by <> app_user()
    and x.set_at > greatest(m.created_at, (select s.dismissed_at from dismissed_tips s where s.user_id = app_user() and s.key = 'ai_moved'))
$$;

-- For the job queue: archives with an own AI, which may be slow or silent.
create function app_ai_own_tenants() returns uuid[]
language sql stable security definer set search_path = public, pg_temp as $$ select coalesce(array_agg(tenant_id), '{}') from ai_tenants where own $$;

do $$
declare f regprocedure;
begin
  foreach f in array array['app_mail_of_origin()', 'app_join_mails(uuid, text[], uuid[])', 'app_mail_none(uuid)', 'app_names_open(documents)', 'app_closed_mails()', 'app_mail_closed(uuid)', 'app_lock_mails(uuid, boolean)', 'app_forget_mails(uuid)', 'app_mail_joined()',
    'app_ai_route(uuid, text)', 'app_ai_reserve(uuid, text, numeric, uuid, integer, uuid, bigint)', 'app_ai_take(uuid)',
    'app_ai_settle(uuid, uuid, text, text, text, bigint, bigint, bigint, integer, numeric, text, numeric, boolean)', 'app_ai_note(uuid, text, uuid, bigint, text, boolean)',
    'app_ai_my_tenants()', 'app_ai_moved()', 'app_ai_own_tenants()']::regprocedure[] loop
    execute format('revoke all on function %s from public', f);
    execute format('alter function %s owner to aktenfuchs_internal', f);
  end loop;
end $$;
grant execute on function app_closed_mails(), app_lock_mails(uuid, boolean), app_mail_closed(uuid), app_join_mails(uuid, text[], uuid[]), app_ai_route(uuid, text), app_ai_reserve(uuid, text, numeric, uuid, integer, uuid, bigint),
  app_ai_settle(uuid, uuid, text, text, text, bigint, bigint, bigint, integer, numeric, text, numeric, boolean), app_ai_note(uuid, text, uuid, bigint, text, boolean),
  app_ai_my_tenants(), app_ai_moved() to aktenfuchs_app;
grant execute on function app_ai_own_tenants() to aktenfuchs_jobs;
