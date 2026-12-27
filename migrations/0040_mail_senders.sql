-- What the AI thinks of the senders of mails that show no sign of a paper. Most
-- of them only advertise or notify. The mails of the others are judged one by one.

set local lock_timeout = '5s';

create table mailbox_senders (
  tenant_id  uuid not null references tenants on delete cascade,
  channel_id uuid not null,
  sender     text not null,
  kind       text not null check (kind in ('mass', 'private', 'mixed', 'unknown')),
  asked_at   timestamptz not null default now(),
  primary key (channel_id, sender),
  foreign key (tenant_id, channel_id) references channels (tenant_id, id) on delete cascade
);
create index mailbox_senders_tenant on mailbox_senders (tenant_id, channel_id);
select app_protect('mailbox_senders');
grant select, insert, update, delete on mailbox_senders to aktenfuchs_app;
create policy app_own on mailbox_senders to aktenfuchs_app using (channel_id = any ((select app_my_mailboxes())::uuid[])) with check (channel_id = any ((select app_my_mailboxes())::uuid[]));

-- Newsletters and notifications say in their head that they are from a list. Null: nobody has looked.
drop view mailbox_list;
alter table mailbox_mails add column bulk boolean;
create index mailbox_mails_heads on mailbox_mails (channel_id, uid desc) where sign = 'nothing' and bulk is null;
create view mailbox_list with (security_invoker = true) as
  select m.*, case when m.company_key <> '' then m.company_key else m.sender end as who, x.rule, y.held,
    case when y.held then 'unsure' else app_mail_choice(m, x.rule) end as choice,
    case when y.held then 'held' else app_mail_reason(m, x.rule) end as reason
  from mailbox_mails m left join mailbox_rules a on a.channel_id = m.channel_id and a.sender = m.sender and a.company = ''
    left join mailbox_rules r on m.company_key <> '' and r.channel_id = m.channel_id and r.sender = m.sender and r.company = m.company_key
    left join (select distinct channel_id, company from mailbox_rules where company <> '' and action = 'never') n on n.channel_id = m.channel_id and n.company = m.company_key
    left join (select channel_id, sender, bool_or(action = 'never') as never, bool_or(action = 'content') as content from mailbox_rules where company <> '' group by channel_id, sender) h on m.company is null and h.channel_id = m.channel_id and h.sender = m.sender
    cross join lateral (select case when n.company is not null then 'never' when r.action = 'content' then null else coalesce(r.action, a.action) end as rule) x
    cross join lateral (select coalesce(h.never or h.content and a.action = 'always', false) and m.decision is null and m.batch is null and m.taken_at is null and app_mail_choice(m, x.rule) = 'take' as held) y
  where not (m.away and m.taken_at is null and not m.restoring);
grant select on mailbox_list to aktenfuchs_app;

-- A person allowed that as well. It ends with judging_since, whoever ends that.
alter table channels add column sifting_since timestamptz;
create function app_sifting_ends() returns trigger language plpgsql set search_path = public, pg_temp as $$
begin
  new.sifting_since := null;
  return new;
end $$;
-- Triggers run by name, so this one sees what the others have changed.
create trigger zz_sifting_ends before update on channels for each row when (new.judging_since is null and new.sifting_since is not null) execute function app_sifting_ends();

create function app_senders_changed_hands() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
begin
  delete from mailbox_senders where channel_id = new.id;
  return null;
end $$;
create trigger senders_changed_hands after update of connected_by on channels for each row
  when (old.connected_by is not null and old.connected_by is distinct from new.connected_by) execute function app_senders_changed_hands();
revoke all on function app_sifting_ends(), app_senders_changed_hands() from public;
alter function app_senders_changed_hands() owner to aktenfuchs_internal;

-- The question is a better one now: about mails with a file that were nothing,
-- and about bills that are only in the text.
update mailbox_mails set verdict = null, asked = 0 where decision is null and taken_at is null and batch is null
  and (verdict in ('nothing', 'unsure') and exists (select 1 from unnest(files) f where f ~* '\.(pdf|docx?|odt|rtf|xlsx?|ods|zip|p7m|eml)$')
    or verdict = 'bill' and files = '{}');
