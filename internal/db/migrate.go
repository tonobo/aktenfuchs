package db

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"path"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	migrationLock = 0x616b7466 // "aktf"

	// Whoever waits for a lock on a table holds up everybody who comes later. So
	// a migration lets go soon, and tries again when others have had a chance.
	lockTimeout = 5 * time.Second
	lockTries   = 60
	lockPause   = 2 * time.Second
)

// SQLSTATEs of a lock that was not free, and of a deadlock.
var lockCodes = []string{"55P03", "40P01"}

// Migrate applies all *.sql files of files in name order, each once and in its
// own transaction. dsn needs a role that owns the database and may create
// roles. logins are the roles the application connects with; they get the right
// to switch to the application roles. A table that is in use, such as by a
// backup, delays it for some minutes at most and then fails it; what was applied
// stays, and the next call goes on.
func Migrate(ctx context.Context, dsn string, files fs.FS, logins ...string) (applied []string, err error) {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse migration URL: %w", err)
	}
	cfg.DefaultQueryExecMode = pgx.QueryExecModeExec
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("connect for migration: %w", err)
	}
	defer func() { err = errors.Join(err, conn.Close(context.WithoutCancel(ctx))) }()

	names, err := fs.Glob(files, "*.sql")
	if err != nil {
		return nil, err
	}
	slices.Sort(names)
	for _, name := range names {
		sql, err := fs.ReadFile(files, name)
		if err != nil {
			return applied, err
		}
		done, err := applyMigration(ctx, conn, path.Base(name), sql)
		for try := 1; IsCode(err, lockCodes...) && try < lockTries; try++ {
			select {
			case <-ctx.Done():
				return applied, ctx.Err()
			case <-time.After(lockPause + rand.N(lockPause)): //nolint:gosec // jitter
			}
			done, err = applyMigration(ctx, conn, path.Base(name), sql)
		}
		if IsCode(err, lockCodes...) {
			err = fmt.Errorf("a table is in use for too long; end the query or the dump that holds it and migrate again: %w", err)
		}
		if err != nil {
			return applied, fmt.Errorf("migration %s: %w", name, err)
		}
		if done {
			applied = append(applied, name)
		}
	}
	for _, login := range logins {
		if err := grantRoles(ctx, conn, login); err != nil {
			return applied, fmt.Errorf("grant roles to %s: %w", login, err)
		}
	}
	return applied, nil
}

func applyMigration(ctx context.Context, conn *pgx.Conn, name string, sql []byte) (done bool, err error) {
	sum := sha256.Sum256(sql)
	checksum := hex.EncodeToString(sum[:])
	err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1)`, migrationLock); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `create table if not exists schema_migrations
			(name text primary key, checksum text not null, applied_at timestamptz not null default now())`); err != nil {
			return err
		}
		var have string
		err := tx.QueryRow(ctx, `select checksum from schema_migrations where name = $1`, name).Scan(&have)
		switch {
		case err == nil && have == checksum:
			return nil
		case err == nil:
			return errors.New("the file changed after it was applied; add a new migration instead")
		case !errors.Is(err, pgx.ErrNoRows):
			return err
		}
		// After the lock above, which waits for another migration as long as it takes.
		if _, err := tx.Exec(ctx, `select set_config('lock_timeout', $1, true)`, lockTimeout.String()); err != nil {
			return err
		}
		// The simple protocol allows several statements at once.
		if _, err := tx.Conn().PgConn().Exec(ctx, string(sql)).ReadAll(); err != nil {
			return err
		}
		done = true
		_, err = tx.Exec(ctx, `insert into schema_migrations (name, checksum) values ($1, $2)`, name, checksum)
		return err
	})
	return done && err == nil, err
}

// grantRoles lets login SET ROLE to the application roles without inheriting
// their rights, so a statement outside Tx and System fails.
func grantRoles(ctx context.Context, conn *pgx.Conn, login string) error {
	for _, role := range []string{appRole, string(Jobs), string(Ingress), string(Auth), string(Events), string(Metrics), string(Backup)} {
		var ok bool
		if err := conn.QueryRow(ctx, `select pg_has_role($1::name, $2::name, 'SET')`, login, role).Scan(&ok); err != nil {
			return err
		}
		if ok {
			continue
		}
		stmt := fmt.Sprintf(`grant %s to %s with inherit false, set true`, pgx.Identifier{role}.Sanitize(), pgx.Identifier{login}.Sanitize())
		if _, err := conn.Exec(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}

// Current reports whether all of these migrations are applied. More are fine:
// during an update the old version goes on.
func (d *DB) Current(ctx context.Context, files fs.FS) error {
	names, err := fs.Glob(files, "*.sql")
	if err != nil {
		return err
	}
	var missing []string
	if err := d.System(ctx, Jobs, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select coalesce(array_agg(n order by n), '{}') from unnest($1::text[]) n where n not in (select name from schema_migrations)`, names).Scan(&missing)
	}); err != nil {
		return err
	}
	if len(missing) > 0 {
		return fmt.Errorf("the migration %s is not applied", missing[0])
	}
	return nil
}
