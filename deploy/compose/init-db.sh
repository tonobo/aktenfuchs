#!/bin/sh
# Prepares an empty Postgres server: the owner role runs the migrations, the
# login role is what the application uses. The login owns nothing and may only
# switch to the application roles that the migrations create.
# Postgres runs this once, when its data directory is empty.
set -eu

psql -v ON_ERROR_STOP=1 -v owner_password="$DB_OWNER_PASSWORD" -v login_password="$DB_LOGIN_PASSWORD" \
  --username "$POSTGRES_USER" --dbname postgres <<'SQL'
create role aktenfuchs_owner login inherit createrole nosuperuser nobypassrls password :'owner_password';
create role aktenfuchs_login login noinherit nosuperuser nobypassrls password :'login_password';
create database aktenfuchs owner aktenfuchs_owner;
revoke connect, temporary on database aktenfuchs from public;
grant connect on database aktenfuchs to aktenfuchs_login;
\connect aktenfuchs
create extension vector;
create extension pg_trgm;
SQL
