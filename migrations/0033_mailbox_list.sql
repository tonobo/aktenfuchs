-- A mailbox in two steps: first a list of what is there, then a person chooses.

set local lock_timeout = '5s';

-- Who signed in to the mailbox. Only this person sees the list.
alter table channels add column connected_by uuid references users on delete set null,
  add column judging_since timestamptz, -- a person allowed the AI to judge what the free signs leave open
  add column choosing_since timestamptz; -- the first time something was taken; from then on new mails come by themselves
create index channels_connected_by on channels (connected_by) where connected_by is not null;

-- What the list knows of a mail. Never its text.
create table mailbox_mails (
  tenant_id   uuid not null references tenants on delete cascade,
  channel_id  uuid not null,
  mail_key    text not null, -- as in mail_seen
  uid         bigint not null,
  sender      text not null default '', -- address, lower case
  sender_name text not null default '',
  subject     text not null default '',
  sent_at     timestamptz not null,
  files       text[] not null default '{}',
  size        bigint not null default 0,
  later       boolean not null default false, -- arrived after the mailbox was connected
  -- What subject, attachments and words say without AI, and what the model said.
  sign        text not null check (sign in ('likely', 'unclear', 'nothing')),
  verdict     text check (verdict in ('bill', 'contract', 'document', 'nothing', 'unsure')),
  asked       smallint not null default 0,
  decision    text check (decision in ('take', 'leave')), -- of the person
  batch       uuid,        -- taken together, for undo
  undoing     boolean not null default false, -- taken, and its documents are on their way to the trash
  taken_at    timestamptz,
  documents   uuid[] not null default '{}', -- made of it, without those that were there already
  known       uuid[] not null default '{}', -- those that were there already
  problem     text,        -- why it could not be taken
  message_id  text not null default '',
  away        boolean not null default false, -- in another folder, or under a number that no longer holds
  primary key (channel_id, mail_key),
  foreign key (tenant_id, channel_id) references channels (tenant_id, id) on delete cascade
);
create index mailbox_mails_tenant on mailbox_mails (tenant_id, channel_id);
create index mailbox_mails_sender on mailbox_mails (channel_id, sender, sent_at desc);
create index mailbox_mails_batch on mailbox_mails (batch) where batch is not null;
create index mailbox_mails_documents on mailbox_mails using gin (documents) where batch is not null;

create index mailbox_mails_away on mailbox_mails (channel_id, message_id) where away;

create table mailbox_rules (
  tenant_id  uuid not null references tenants on delete cascade,
  channel_id uuid not null,
  sender     text not null check (sender <> '' and sender = lower(sender)),
  action     text not null check (action in ('always', 'never')),
  primary key (channel_id, sender),
  foreign key (tenant_id, channel_id) references channels (tenant_id, id) on delete cascade
);
create index mailbox_rules_tenant on mailbox_rules (tenant_id, channel_id);

-- The worker acts for a tenant without a user.
create function app_mailbox_mine(p_channel uuid, p_tenant uuid) returns boolean language sql stable set search_path = public, pg_temp as $$
  select case when app_user() is null then p_tenant = any (app_edit_tenants())
    else exists (select 1 from channels c where c.id = p_channel and c.tenant_id = p_tenant and c.connected_by = app_user() and c.tenant_id = any (app_admin_tenants())) end
$$;
-- The same as a list, which the database works out once per query and not per mail.
create function app_my_mailboxes() returns uuid[] language sql stable set search_path = public, pg_temp as $$
  select coalesce(array_agg(c.id), '{}') from channels c where c.kind in ('imap', 'jmap')
    and case when app_user() is null then c.tenant_id = any (app_edit_tenants()) else c.connected_by = app_user() and c.tenant_id = any (app_admin_tenants()) end
$$;
do $$
declare t text;
begin
  foreach t in array array['mailbox_mails', 'mailbox_rules'] loop
    perform app_protect(t);
    execute format('grant select, insert, update, delete on %I to aktenfuchs_app', t);
    execute format('create policy app_own on %I to aktenfuchs_app using (channel_id = any ((select app_my_mailboxes())::uuid[])) with check (channel_id = any ((select app_my_mailboxes())::uuid[]))', t);
  end loop;
end $$;

-- The one place that says what becomes of a mail, and why.
create function app_mail_choice(m mailbox_mails, rule text) returns text language sql immutable as $$
  select case
    when m.decision is not null then m.decision
    when rule = 'always' then 'take'
    when rule = 'never' then 'leave'
    when m.sign = 'likely' or m.verdict in ('bill', 'contract') then 'take'
    when m.sign = 'nothing' or m.verdict = 'nothing' then 'leave'
    else 'unsure' end
$$;
create function app_mail_reason(m mailbox_mails, rule text) returns text language sql immutable as $$
  select case when m.decision is not null then 'you' when rule is not null then 'sender'
    when m.sign <> 'unclear' then 'sign' when m.verdict is not null then 'model' else 'open' end
$$;
create view mailbox_list with (security_invoker = true) as
  select m.*, r.action as rule, app_mail_choice(m, r.action) as choice, app_mail_reason(m, r.action) as reason
  from mailbox_mails m left join mailbox_rules r on r.channel_id = m.channel_id and r.sender = m.sender
  where not (m.away and m.taken_at is null);
grant select on mailbox_list to aktenfuchs_app;

-- Whether a document came with a mail that a person has ordered: 'old' if the mail
-- was there before the mailbox was connected, else 'later'. Until the worker has
-- noted the document, its Message-ID says so.
create function app_ordered(p_document uuid) returns text language sql stable set search_path = public, pg_temp as $$
  select case when m.later then 'later' else 'old' end from documents d join mailbox_mails m on m.channel_id = d.channel_id and m.batch is not null
    and (m.documents @> array[d.id] or m.taken_at is null and m.problem is null and m.message_id <> '' and m.message_id = d.source ->> 'messageId')
  where d.id = p_document order by m.later limit 1
$$;

-- Somebody waits for what they have ordered.
create function app_mailbox_due(p_channel uuid) returns void language sql security definer set search_path = public, pg_temp as $$
  update channel_polls p set next_at = clock_timestamp(), failures = 0 from channels c
  where p.channel_id = p_channel and c.id = p_channel and c.connected_by = app_user() and c.tenant_id = any (app_admin_tenants())
$$;
revoke all on function app_mailbox_due(uuid) from public;
alter function app_mailbox_due(uuid) owner to aktenfuchs_internal;
grant execute on function app_mailbox_due(uuid) to aktenfuchs_app;

-- A mailbox belongs to whoever signed in to it, not to the archive. Until now
-- nobody noted who that was. It is certain only where nobody else is an admin;
-- parents, for example, stay admins of the archive of their child. In all other
-- archives the mailbox goes on as it is until somebody signs in to it.
update channels c set connected_by = t.user_id from tenants t where t.id = c.tenant_id and c.kind in ('imap', 'jmap') and t.user_id is not null
  and exists (select 1 from memberships m where m.tenant_id = t.id and m.user_id = t.user_id and m.role = 'admin' and m.state = 'active')
  and not exists (select 1 from memberships m where m.tenant_id = t.id and m.user_id <> t.user_id and m.role = 'admin' and m.state = 'active');

-- The list is of the person, so another one starts anew.
create function app_mailbox_changed_hands() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
begin
  if new.config ->> 'choose' = 'true' then -- what was not taken is on the list of the next person as well
    delete from mail_seen s using mailbox_mails m where s.channel_id = new.id and m.channel_id = new.id and m.mail_key = s.mail_key and m.taken_at is null;
  end if;
  delete from mailbox_mails where channel_id = new.id;
  delete from mailbox_rules where channel_id = new.id;
  new.judging_since := null;
  new.choosing_since := null;
  if new.config ->> 'choose' = 'true' then
    new.state := '{}';
  end if;
  return new;
end $$;
create trigger mailbox_changed_hands before update of connected_by on channels for each row
  when (old.connected_by is not null and old.connected_by is distinct from new.connected_by) execute function app_mailbox_changed_hands();

-- Whoever forbids the AI also ends that it judges mails. To allow it again is up
-- to the person whose mails they are.
create function app_judging_ends() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
begin
  if tg_table_name = 'channels' then
    new.judging_since := null;
  else
    update channels set judging_since = null where tenant_id = new.id and judging_since is not null;
  end if;
  return new;
end $$;
create trigger judging_ends before update of ai_policy on channels for each row when (new.ai_policy = 'none') execute function app_judging_ends();
create trigger judging_ends after update of ai_policy_default on tenants for each row when (new.ai_policy_default = 'none') execute function app_judging_ends();

-- Forgets the login of who is no admin of the archive any more, as
-- app_check_hooks does for webhooks. The way in stays and says that it needs a
-- new login, so the others see it. Of a blocked person only where others could
-- use it: an archive that nobody may enter rests, and all is there again when the
-- person is let in. Who only waits for approval is not gone.
create function app_check_mailboxes(p_tenant uuid) returns void language sql volatile security definer set search_path = public, pg_temp as $$
  update channels c set secret = null, token = null, connected_by = null, last_error = 'The person who connected this mailbox has left.',
    last_problem = case when c.config ->> 'auth' <> '' then 'login_expired' else 'login_refused' end
  where c.tenant_id = p_tenant and c.connected_by is not null and exists (select 1 from tenants t where t.id = p_tenant)
    and not exists (select 1 from memberships m join users u on u.id = m.user_id
      where m.tenant_id = p_tenant and m.user_id = c.connected_by and m.role = 'admin' and m.state = 'active'
        and (u.disabled_at is null or u.waiting_since is not null
          or not exists (select 1 from memberships o join users x on x.id = o.user_id and x.disabled_at is null
            where o.tenant_id = p_tenant and o.user_id <> u.id and o.role = 'admin' and o.state = 'active')))
$$;
create or replace function app_admin_lost() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
begin
  perform app_check_hooks(old.tenant_id);
  perform app_check_mailboxes(old.tenant_id);
  return null;
end $$;
create or replace function app_user_disabled() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
begin
  perform app_check_hooks(m.tenant_id), app_check_mailboxes(m.tenant_id) from memberships m where m.user_id = new.id and m.role = 'admin' and m.state = 'active';
  return null;
end $$;
drop trigger user_disabled on users;
create trigger user_disabled after update of disabled_at, waiting_since on users for each row
  when (new.disabled_at is not null and (old.disabled_at is null or old.waiting_since is not null and new.waiting_since is null)) execute function app_user_disabled();
-- Before the references to the person are gone.
create function app_user_mailboxes() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
begin
  update channels set secret = null, token = null, connected_by = null, last_error = 'The person who connected this mailbox has left.',
    last_problem = case when config ->> 'auth' <> '' then 'login_expired' else 'login_refused' end where connected_by = old.id;
  return old;
end $$;
create trigger user_mailboxes before delete on users for each row execute function app_user_mailboxes();
revoke all on function app_mailbox_changed_hands(), app_check_mailboxes(uuid), app_user_mailboxes(), app_judging_ends() from public;
alter function app_judging_ends() owner to aktenfuchs_internal;
alter function app_mailbox_changed_hands() owner to aktenfuchs_internal;
alter function app_check_mailboxes(uuid) owner to aktenfuchs_internal;
alter function app_user_mailboxes() owner to aktenfuchs_internal;
