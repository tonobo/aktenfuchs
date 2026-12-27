-- Sign-in at the mail server itself. Everything about it is discovered there,
-- see package signin.

set local lock_timeout = '5s';

-- What a mail server knows this instance as. Only for new sign-ins: each keeps
-- the client it was made with.
create table mail_clients (
  issuer       text primary key,
  redirect_uri text not null,
  client       bytea not null, -- sealed
  open_since   timestamptz,    -- people were sent there and nobody has come back since
  created_at   timestamptz not null default now()
);
select app_protect('mail_clients');
-- Which servers there are says something about people, so aktenfuchs_app sees none.
grant select, insert, update, delete on mail_clients to aktenfuchs_ingress;
create policy ingress on mail_clients to aktenfuchs_ingress using (true) with check (true);

-- One sign-in can open several mailboxes, also of several archives. They share
-- the tokens, because a server may end the old refresh token with each new one.
create table mail_signins (
  id             uuid primary key default uuidv7(),
  user_id        uuid not null references users on delete cascade,
  token          bytea not null, -- sealed
  renewing_until timestamptz,    -- one process at a time
  created_at     timestamptz not null default now(),
  unique (id, user_id)
);
create index mail_signins_user on mail_signins (user_id);

alter table channels add column signin_id uuid;
alter table channels add constraint channels_signin foreign key (signin_id, connected_by) references mail_signins (id, user_id) on delete set null (signin_id);
create index channels_signin on channels (signin_id) where signin_id is not null;

create function app_signin_serves(p_signin uuid) returns boolean language sql stable security definer set search_path = public, pg_temp as $$
  select exists (select 1 from channels where signin_id = p_signin and tenant_id = any (app_edit_tenants()))
$$;
revoke all on function app_signin_serves(uuid) from public;
alter function app_signin_serves(uuid) owner to aktenfuchs_internal;
grant execute on function app_signin_serves(uuid) to aktenfuchs_app;

-- New tokens for the old ones. The channel that renewed them may have gone while
-- the server was asked, and another one still needs them. Who has the old ones
-- needs no other right.
create function app_signin_renewed(p_signin uuid, p_old bytea, p_new bytea) returns boolean language sql security definer set search_path = public, pg_temp as $$
  with done as (update mail_signins set token = p_new, renewing_until = null where id = p_signin and token = p_old returning 1)
  select exists (select 1 from done)
$$;
revoke all on function app_signin_renewed(uuid, bytea, bytea) from public;
alter function app_signin_renewed(uuid, bytea, bytea) owner to aktenfuchs_internal;
grant execute on function app_signin_renewed(uuid, bytea, bytea) to aktenfuchs_app;

select app_protect('mail_signins');
grant select, insert, delete, update (token, renewing_until) on mail_signins to aktenfuchs_app;
-- The worker acts for a tenant without a user.
create policy app_own on mail_signins to aktenfuchs_app
  using (case when app_user() is null then app_signin_serves(id) else user_id = app_user() end)
  with check (case when app_user() is null then app_signin_serves(id) else user_id = app_user() end);

-- Where the login is forgotten, see app_check_mailboxes, the sign-in goes too.
create function app_signin_forgotten() returns trigger language plpgsql set search_path = public, pg_temp as $$
begin
  new.signin_id := null;
  return new;
end $$;
create trigger signin_forgotten before update of connected_by on channels for each row
  when (new.connected_by is null and new.signin_id is not null) execute function app_signin_forgotten();

-- Tokens that no channel uses are not kept.
create function app_signin_unused() returns trigger language plpgsql security definer set search_path = public, pg_temp as $$
begin
  -- Of two channels that go at once, the second one waits here and sees that it was the last.
  perform 1 from mail_signins where id = old.signin_id for update;
  delete from mail_signins s where s.id = old.signin_id and not exists (select 1 from channels c where c.signin_id = s.id);
  return null;
end $$;
create trigger signin_unused after delete on channels for each row when (old.signin_id is not null) execute function app_signin_unused();
-- Not "update of": another trigger may have changed it.
create trigger signin_left after update on channels for each row
  when (old.signin_id is not null and old.signin_id is distinct from new.signin_id) execute function app_signin_unused();
revoke all on function app_signin_forgotten(), app_signin_unused() from public;
alter function app_signin_unused() owner to aktenfuchs_internal;
