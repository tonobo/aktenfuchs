-- The list of a mailbox by company, as the AI reads it from sender and subjects:
-- the addresses of a company change over the years.

set local lock_timeout = '5s';

-- What tells two companies apart. "1&1" and "1 & 1" are the same.
create function app_company_key(company text) returns text language sql immutable parallel safe set search_path = pg_catalog, pg_temp as $$
  select coalesce(lower(regexp_replace(company, '[^[:alnum:]]', '', 'g')), '')
$$;

drop view mailbox_list;
alter table mailbox_mails add column company text, -- null: not asked yet, empty: none
  add column company_key text not null generated always as (app_company_key(company)) stored;
create index mailbox_mails_company on mailbox_mails (channel_id, company_key) where company_key <> '';

-- A rule is for an address (company empty) or for a company, which comes first.
-- That for a company is kept for each address that it had when a person made the
-- rule: nobody gets "always" by calling themselves like it. "Never" holds for its
-- new addresses too. "content" is no rule, although there is one for the address.
alter table mailbox_rules add column company text not null default '', -- its key
  drop constraint mailbox_rules_pkey, add primary key (channel_id, sender, company),
  drop constraint mailbox_rules_action_check, add constraint mailbox_rules_action_check check (action in ('always', 'never') or action = 'content' and company <> '');

-- Many companies can write from one address, for example that of a payment
-- service. If a person does not want one of them, a new mail from there is held
-- until the AI has read whose it is.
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

-- A report to the police or a notice of a tax office is worth keeping as well.
create or replace function app_mail_choice(m mailbox_mails, rule text) returns text language sql immutable as $$
  select case
    when m.decision is not null then m.decision
    when rule = 'always' then 'take'
    when rule = 'never' then 'leave'
    when m.sign = 'likely' or m.verdict in ('bill', 'contract', 'document') then 'take'
    when m.sign = 'nothing' or m.verdict = 'nothing' then 'leave'
    else 'unsure' end
$$;

-- People also send their own papers. So instead of the rule of 0038, their mails
-- with a file are looked at like others. As signOfOwn in internal/mail/sign.go.
create temporary table own_mails on commit drop as
  select c.id, s.sender from channels c
    cross join lateral (select lower(btrim(c.config ->> 'username')) as login) l
    cross join lateral (select l.login as sender
      union select regexp_replace(l.login, '@(gmail|googlemail)\.com$', '@gmail.com')
      union select regexp_replace(l.login, '@(gmail|googlemail)\.com$', '@googlemail.com')) s
  where c.kind = 'imap' and c.config ->> 'choose' = 'true' and l.login like '%_@_%';
delete from mailbox_rules r using own_mails o where r.channel_id = o.id and r.sender = o.sender and r.action = 'never';
update mailbox_mails m set unsearched = false, sign = case when files <> '{}' or sign = 'likely'
    or lower(subject) ~ '(rechnung|quittung|zahlungsbeleg|kaufbeleg|gutschrift|mahnung|zahlungserinnerung|invoice|receipt|vertrag|verträge|versicherungsschein|kündigung|contract|agreement)' then 'unclear' else 'nothing' end
from own_mails o where m.channel_id = o.id and m.sender = o.sender;
drop table own_mails;

-- The AI gets more than whoever has allowed it before has read.
update channels set judging_since = null where judging_since is not null;

analyze mailbox_mails, mailbox_rules;
