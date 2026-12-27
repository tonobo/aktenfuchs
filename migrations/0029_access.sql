-- Logins of the sign-on service that belong together, and what stays off after
-- a restore.

set local lock_timeout = '5s';

-- An account has one login of an issuer. A second one with the same address is
-- another person, who has got the address there. Who has several since before
-- this migration keeps them: only an admin can tell whether that is right.
--
--   select u.email, i.subject, i.created_at, i.further from user_identities i join users u on u.id = i.user_id
--     where i.user_id in (select user_id from user_identities group by issuer, user_id having count(*) > 1) order by 1, 3;
--
-- "aktenfuchs relink" sets further, too: then the next login may be a new one.
alter table user_identities add column further boolean not null default false;
update user_identities i set further = true where exists (select 1 from user_identities o
  where o.issuer = i.issuer and o.user_id = i.user_id and (o.created_at, o.subject) < (i.created_at, i.subject));
create unique index user_identities_one on user_identities (issuer, user_id) where not further;

-- After a restore nobody knows what was ended since the snapshot. So all tokens
-- and calendar addresses are off until their owner switches them on again.
alter table api_tokens add column off boolean not null default false;
alter table calendar_tokens add column off boolean not null default false;

-- An admin has said that there shall be no backups. Without a target and without
-- this the web app reminds them.
alter table backup_lease add column ended_at timestamptz;

-- The moment to which the database went back, until the person has seen it. The
-- name of a snapshot begins with its time.
create function app_restored_to() returns timestamptz
language sql stable security definer set search_path = public, pg_temp as $$
  select to_timestamp(split_part(r.snapshot, 'Z', 1) || '+00', 'YYYYMMDD"T"HH24MISSTZH') from restore_state r join users u on u.id = app_user()
  where r.snapshot ~ '^\d{8}T\d{6}Z' and u.created_at < r.restored_at
    and not exists (select 1 from dismissed_tips d where d.user_id = u.id and d.key = 'restored' and d.dismissed_at > r.restored_at)
$$;
revoke all on function app_restored_to() from public;
alter function app_restored_to() owner to aktenfuchs_internal;
grant execute on function app_restored_to() to aktenfuchs_app;
