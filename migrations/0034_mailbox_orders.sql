-- Orders of mails survive a stop of the program, and are told apart exactly.

set local lock_timeout = '5s';

-- Ordered again, and its documents are on their way back from the trash.
alter table mailbox_mails add column restoring boolean not null default false,
  add column undone_at timestamptz, -- when an undo has last put its documents into the trash
  add column unsearched boolean not null default false; -- the server would not look into its text yet
create index mailbox_mails_unsearched on mailbox_mails (channel_id, uid desc) where unsearched;
create index mailbox_mails_moving on mailbox_mails (channel_id, mail_key) where undoing or restoring;

drop view mailbox_list;
create view mailbox_list with (security_invoker = true) as
  select m.*, r.action as rule, app_mail_choice(m, r.action) as choice, app_mail_reason(m, r.action) as reason
  from mailbox_mails m left join mailbox_rules r on r.channel_id = m.channel_id and r.sender = m.sender
  where not (m.away and m.taken_at is null and not m.restoring);
grant select on mailbox_list to aktenfuchs_app;

-- As before, but by the mail itself: a Message-ID can be missing, and anybody
-- can send one twice.
create or replace function app_ordered(p_document uuid) returns text language sql stable set search_path = public, pg_temp as $$
  select case when x.later then 'later' else 'old' end from (
    select m.later from documents d join mailbox_mails m on m.channel_id = d.channel_id and m.batch is not null and m.documents @> array[d.id] where d.id = p_document
    union all
    select m.later from documents d join mailbox_mails m on m.channel_id = d.channel_id and m.mail_key = d.source ->> 'mailKey'
      and m.batch is not null and m.taken_at is null and m.problem is null where d.id = p_document) x
  order by x.later limit 1
$$;

-- As in 0028, and the mail that a document came with is nobody's business either.
create or replace function app_leave_mail(p_document uuid, p_tenant uuid) returns void
language plpgsql security definer set search_path = public, pg_temp as $$
declare d documents;
begin
  select * into d from documents where id = p_document;
  if d.mime = 'message/rfc822' then return; end if;
  insert into left_mails (document_id, tenant_id, content)
    select p_document, p_tenant, x.content from (select jsonb_strip_nulls(jsonb_build_object(
      'text', (select string_agg(text, E'\n\n' order by n) from pages where document_id = p_document and owner_only),
      'chunks', (select jsonb_agg(text order by idx) from chunks where document_id = p_document and owner_only),
      'links', (select jsonb_agg(jsonb_build_object('target', target_id, 'title', title, 'url', url) order by id) from links where document_id = p_document and kind = 'mail'),
      'source', (select nullif(jsonb_object_agg(key, value), '{}') from jsonb_each(d.source) where key in ('from', 'subject', 'messageId', 'mailKey')),
      'origins', (select jsonb_object_agg(id, source) from document_origins where document_id = p_document and source ?| array['from', 'subject', 'messageId', 'mailKey']))) as content) x
    where x.content <> '{}'
    on conflict (document_id, tenant_id) do update set content = excluded.content;
  if not found then return; end if;
  delete from chunks where document_id = p_document and owner_only;
  delete from pages where document_id = p_document and owner_only;
  delete from links where document_id = p_document and kind = 'mail';
  update document_origins set source = source - array['from', 'subject', 'messageId', 'mailKey'] where document_id = p_document;
  update documents set source = source - array['from', 'subject', 'messageId', 'mailKey'] where id = p_document;
end $$;
