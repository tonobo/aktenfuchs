package db

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/url"

	"github.com/jackc/pgx/v5"
)

// Provisioned says how to reach a database made by Provision.
type Provisioned struct {
	DSN        string // for Open, a login without any rights of its own
	MigrateDSN string // for Migrate, the owner
}

// ProvisionOptions names the two login roles. They belong to the whole server
// and are kept.
type ProvisionOptions struct {
	Owner    string
	Login    string
	Password string // of both roles
}

// Provision creates an empty database with extensions, owner and application
// login, and migrates it. adminDSN needs a superuser. It is meant for tests and
// the demo: they then run with the same rights as production.
func Provision(ctx context.Context, adminDSN, database string, files fs.FS, o ProvisionOptions) (p Provisioned, err error) {
	u, err := url.Parse(adminDSN)
	if err != nil {
		return p, fmt.Errorf("parse database URL: %w", err)
	}
	at := func(user *url.Userinfo, name string) string {
		c := *u
		if user != nil {
			c.User = user
		}
		c.Path = "/" + name
		return c.String()
	}
	p.DSN = at(url.UserPassword(o.Login, o.Password), database)
	p.MigrateDSN = at(url.UserPassword(o.Owner, o.Password), database)

	admin, err := pgx.Connect(ctx, adminDSN)
	if err != nil {
		return p, err
	}
	defer func() { err = errors.Join(err, admin.Close(context.WithoutCancel(ctx))) }()
	// Roles are global: one Provision at a time.
	if _, err := admin.Exec(ctx, `select pg_advisory_lock($1)`, migrationLock); err != nil {
		return p, err
	}
	if err := provisionRoles(ctx, admin, o); err != nil {
		return p, fmt.Errorf("create roles: %w", err)
	}
	name, owner := pgx.Identifier{database}.Sanitize(), pgx.Identifier{o.Owner}.Sanitize()
	if _, err := admin.Exec(ctx, fmt.Sprintf(`create database %s owner %s`, name, owner)); err != nil {
		return p, fmt.Errorf("create database: %w", err)
	}
	inside, err := pgx.Connect(ctx, at(nil, database))
	if err != nil {
		return p, err
	}
	_, err = inside.Exec(ctx, `create extension if not exists vector; create extension if not exists pg_trgm`)
	if err = errors.Join(err, inside.Close(ctx)); err != nil {
		return p, fmt.Errorf("create extensions: %w", err)
	}
	_, err = Migrate(ctx, p.MigrateDSN, files, o.Login)
	return p, err
}

func provisionRoles(ctx context.Context, admin *pgx.Conn, o ProvisionOptions) error {
	for role, attrs := range map[string]string{
		o.Owner: "login inherit createrole nosuperuser nobypassrls",
		o.Login: "login noinherit nosuperuser nobypassrls",
	} {
		// CREATE ROLE takes no parameters, so Postgres quotes the password.
		var stmt string
		if err := admin.QueryRow(ctx, `select format(case when exists (select 1 from pg_roles where rolname = $1::text)
			then 'alter role %I %s password %L' else 'create role %I %s password %L' end, $1::text, $2::text, $3::text)`,
			role, attrs, o.Password).Scan(&stmt); err != nil {
			return err
		}
		if _, err := admin.Exec(ctx, stmt); err != nil {
			return err
		}
	}
	// Application roles made by another owner on this server: let this one
	// grant them too.
	rows, err := admin.Query(ctx, `select r.rolname from pg_roles r
		where r.rolname in ('aktenfuchs_internal', $2, $3, $4, $5, $6, $7, $8) and not exists (
			select 1 from pg_auth_members m where m.roleid = r.oid and m.admin_option and m.member = $1::regrole)`,
		pgx.Identifier{o.Owner}.Sanitize(), appRole, string(Jobs), string(Ingress), string(Auth), string(Events), string(Metrics), string(Backup))
	if err != nil {
		return err
	}
	roles, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, r := range roles {
		if _, err := admin.Exec(ctx, fmt.Sprintf(`grant %s to %s with admin option`,
			pgx.Identifier{r}.Sanitize(), pgx.Identifier{o.Owner}.Sanitize())); err != nil {
			return err
		}
	}
	return nil
}
