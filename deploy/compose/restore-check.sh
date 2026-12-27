#!/bin/sh
# Proves that a dump can be restored, next to the running installation and
# without touching it:
#   deploy/compose/restore-check.sh <file.dump>
# It starts a second copy with its own empty volumes, restores into it, waits
# until the application is ready, compares every file with its checksum, prints
# some numbers and removes the copy again.
set -eu

if [ $# -ne 1 ] || [ ! -r "$1" ]; then
  echo "usage: $0 <file.dump>" >&2
  exit 2
fi
dump=$(cd "$(dirname "$1")" && pwd)/$(basename "$1")
cd "$(dirname "$0")/../.."

export COMPOSE_PROJECT_NAME="aktenfuchs-restore-check-$$"
export COMPOSE_PROFILES=
# Any free port. No AI, no mail: a copy must not act for the real one.
export WEB_BIND=127.0.0.1 WEB_PORT=0 SMTP_BIND=127.0.0.1 SMTP_PORT=0
export AKTENFUCHS_HETZNER_API_KEY= AKTENFUCHS_OCR_PROVIDER=tesseract AKTENFUCHS_SMTP_LISTEN=
trap 'docker compose down --volumes --timeout 5 >/dev/null 2>&1' EXIT
trap 'exit 130' INT TERM

# web only: channels are not fetched and jobs do not run in the copy.
override=$(mktemp)
trap 'docker compose down --volumes --timeout 5 >/dev/null 2>&1; rm -f "$override"' EXIT
printf 'services:\n  app:\n    command: [serve, --roles, web]\n    restart: "no"\n' > "$override"
export COMPOSE_FILE="compose.yaml:$override"

deploy/compose/restore.sh --yes "$dump"

broken=$(docker compose exec -T db psql -qAt -v ON_ERROR_STOP=1 -U postgres -d aktenfuchs <<'SQL'
select count(*) from blobs b where b.sha256 is distinct from (
  select encode(sha256(coalesce(string_agg(c.data, ''::bytea order by c.idx), ''::bytea)), 'hex')
  from blob_chunks c where c.tenant_id = b.tenant_id and c.sha256 = b.sha256);
SQL
)
docker compose exec -T db psql -v ON_ERROR_STOP=1 -U postgres -d aktenfuchs <<'SQL'
select (select count(*) from users) as users, (select count(*) from tenants) as tenants,
       (select count(*) from documents) as documents, (select max(added_at) from documents) as newest_document,
       (select count(*) from blobs) as files, (select pg_size_pretty(coalesce(sum(size), 0)) from blobs) as size;
SQL
if [ "$broken" != 0 ]; then
  echo "FAILED: $broken files do not match their checksum" >&2
  exit 1
fi
echo "OK: the dump restores, the application is ready and all files match their checksum"
