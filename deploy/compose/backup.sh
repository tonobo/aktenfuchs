#!/bin/sh
# Writes a consistent dump of the database of compose.yaml while it is in use:
#   deploy/compose/backup.sh [directory, default ./backups]
# Everything is in the database, files included. The secret key is not: keep
# .env in another safe place.
set -eu
umask 077

dir=$(mkdir -p "${1:-backups}" && cd "${1:-backups}" && pwd)
cd "$(dirname "$0")/../.."
target="$dir/aktenfuchs-$(date -u +%Y%m%dT%H%M%SZ).dump"
[ $# -gt 0 ] || echo '*' > "$dir/.gitignore" # never commit a dump
trap 'rm -f "$target.part"' EXIT
docker compose exec -T db pg_dump -U postgres -Fc aktenfuchs > "$target.part"
# A cut off file has no readable table of contents.
docker compose exec -T db pg_restore --list < "$target.part" > /dev/null
mv "$target.part" "$target"
echo "$target"
