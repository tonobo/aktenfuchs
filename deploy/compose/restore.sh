#!/bin/sh
# Replaces the database of compose.yaml with a dump of backup.sh:
#   deploy/compose/restore.sh --yes <file.dump>
# Works on a new machine too. .env must hold the AKTENFUCHS_SECRET_KEY from the
# time of the backup, the database passwords may be new.
set -eu

if [ $# -ne 2 ] || [ "$1" != "--yes" ] || [ ! -r "$2" ]; then
  echo "usage: $0 --yes <file.dump>   (deletes the current database)" >&2
  exit 2
fi
dump=$(cd "$(dirname "$2")" && pwd)/$(basename "$2")
cd "$(dirname "$0")/../.."

docker compose up -d --wait db
docker compose stop app
# Roles belong to the server and are not in the dump. The migration makes them.
docker compose run --rm migrate
docker compose exec -T db psql -q -v ON_ERROR_STOP=1 -U postgres -d postgres <<'SQL'
drop database aktenfuchs with (force);
create database aktenfuchs owner aktenfuchs_owner;
revoke connect, temporary on database aktenfuchs from public;
grant connect on database aktenfuchs to aktenfuchs_login;
SQL
docker compose exec -T db pg_restore -U postgres -d aktenfuchs --exit-on-error < "$dump"
docker compose exec -T db psql -q -U postgres -d aktenfuchs -c 'analyze'
# The dump may come from an older version.
docker compose run --rm migrate
# What somebody has ended since the dump must not work again: this logs everybody
# out, switches tokens and webhooks off and pauses mail. It needs the time of the dump.
made=$(docker compose exec -T -e TZ=UTC db pg_restore --list < "$dump" | sed -n 's/^; *Archive created at \([0-9-]*\) \([0-9:]*\).*/\1T\2Z/p')
docker compose run --rm migrate backup restored --to "$made"
docker compose up -d --wait app
echo "Look through the list above, then run: docker compose exec app aktenfuchs backup resume"
