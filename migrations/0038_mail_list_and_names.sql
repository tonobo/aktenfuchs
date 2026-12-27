-- What was ordered from the list is still fetched, whatever the rule below says.
update mailbox_mails m set decision = 'take' from channels c
where c.id = m.channel_id and m.batch is not null and m.taken_at is null and m.problem is null and not m.undoing and m.decision is null;

-- What people have sent themselves is on the list as well, for example in the
-- folder "All mail" of Gmail. It is left out unless they say otherwise. New
-- mailboxes get this rule when their list begins.
insert into mailbox_rules (tenant_id, channel_id, sender, action)
select c.tenant_id, c.id, s.sender, 'never' from channels c
  cross join lateral (select lower(btrim(c.config ->> 'username')) as login) l
  cross join lateral (select l.login as sender
    union select regexp_replace(l.login, '@(gmail|googlemail)\.com$', '@gmail.com')
    union select regexp_replace(l.login, '@(gmail|googlemail)\.com$', '@googlemail.com')) s
where c.kind = 'imap' and c.config ->> 'choose' = 'true' and l.login like '%_@_%'
on conflict do nothing;

-- Newsletters are full of words such as "contract". Only a subject or a file
-- makes one of them worth a look. The same as bulkSender in internal/mail/sign.go.
update mailbox_mails set sign = 'nothing' where sign = 'unclear' and verdict is null and problem is null and not unsearched and files = '{}'
  and sender ~ '(^|[@._+-])(news|newsletters?|mailrobot|promotions?[0-9]*|promo|marketing|campaigns?|mailings?|werbung|angebote|offers?|deals|gutschein|friendupdates|pageupdates|mailer-daemon|postmaster)([@._+-]|$)'
  and lower(subject) !~ '(rechnung|quittung|zahlungsbeleg|kaufbeleg|gutschrift|mahnung|zahlungserinnerung|invoice|receipt|vertrag|verträge|versicherungsschein|kündigung|contract|agreement)';

-- The question to the model is another one now, so its old answers do not count.
update stack_proposals set verdict = null, asked = 0, tried_at = null where state = 'open' and (verdict is not null or asked > 0);

-- The names of all who have to do with an archive, also of those without AI:
-- to tell whether a letter is for somebody else. They never go to a provider.
create function app_household_names(p_tenant uuid) returns text[] language sql stable security definer set search_path = public, pg_temp as $$
  with crew as (select m.user_id from memberships m where m.tenant_id = p_tenant and m.state = 'active'),
  circle as (select p_tenant as id union select m.tenant_id from memberships m join crew using (user_id) where m.state = 'active'),
  near as (select user_id from memberships m join circle c on c.id = m.tenant_id where m.state = 'active' union select user_id from crew),
  tenancy as (select id from circle union select t.id from tenants t join near using (user_id))
  select coalesce(array_agg(distinct x.name), '{}') from (
    select t.name from tenants t join tenancy using (id) where t.kind <> 'virtual'
    union select u.name from users u join near on near.user_id = u.id) x
  where p_tenant = any (app_edit_tenants()) and x.name <> ''
$$;
revoke all on function app_household_names(uuid) from public;
alter function app_household_names(uuid) owner to aktenfuchs_internal;
grant execute on function app_household_names(uuid) to aktenfuchs_app;
