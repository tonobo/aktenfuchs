-- Mailboxes: sign-in at Google and Microsoft, and what is wrong with a channel
-- as a word that the pages can explain.

-- token is sealed and holds the tokens of a sign-in. It is no part of secret,
-- because a change of that makes the channel due at once, and the tokens
-- change by themselves.
alter table channels
  add column token bytea,
  add column last_problem text check (last_problem in ('login_expired', 'login_refused', 'mailbox_refused', 'operator', 'folder'));
grant update (last_problem) on channels to aktenfuchs_ingress;

-- A mailbox that somebody has signed in to and not set up yet. It belongs to
-- the person, not to a tenant, and nobody else sees it.
create table mailbox_logins (
  id         uuid primary key default uuidv7(),
  user_id    uuid not null references users on delete cascade,
  kind       text not null check (kind in ('imap', 'jmap')),
  config     jsonb not null,
  secret     bytea, -- sealed password
  token      bytea, -- sealed tokens
  expires_at timestamptz not null,
  check ((secret is null) <> (token is null))
);
create index mailbox_logins_user on mailbox_logins (user_id);
create index mailbox_logins_expires on mailbox_logins (expires_at);
select app_protect('mailbox_logins');
grant select, insert, delete on mailbox_logins to aktenfuchs_app;
create policy app_own on mailbox_logins to aktenfuchs_app using (user_id = app_user()) with check (user_id = app_user());
-- Only to clear away what nobody has finished.
grant select (id, expires_at), delete on mailbox_logins to aktenfuchs_ingress;
create policy ingress on mailbox_logins to aktenfuchs_ingress using (expires_at < now()) with check (false);
