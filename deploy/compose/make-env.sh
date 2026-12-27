#!/bin/sh
# Writes .env for compose.yaml from the example, with fresh random secrets.
# Never overwrites an existing file.
set -eu

root=$(cd "$(dirname "$0")/../.." && pwd)
target="$root/.env"
if [ -e "$target" ]; then
  echo "$target already exists, nothing changed"
  exit 0
fi
umask 077
sed \
  -e "s|^POSTGRES_PASSWORD=$|&$(openssl rand -hex 24)|" \
  -e "s|^DB_OWNER_PASSWORD=$|&$(openssl rand -hex 24)|" \
  -e "s|^DB_LOGIN_PASSWORD=$|&$(openssl rand -hex 24)|" \
  -e "s|^AKTENFUCHS_SECRET_KEY=$|&$(openssl rand -base64 32)|" \
  -e "s|^AKTENFUCHS_ADMIN_PASSWORD=$|&$(openssl rand -hex 12)|" \
  "$root/deploy/compose/env.example" > "$target.tmp"
mv "$target.tmp" "$target"
echo "wrote $target; the first login is in AKTENFUCHS_ADMIN_EMAIL and AKTENFUCHS_ADMIN_PASSWORD"
