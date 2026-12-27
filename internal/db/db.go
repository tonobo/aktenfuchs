// Package db opens Postgres and runs transactions with the right role and
// tenant context. There is no other way to reach the database.
//
// Statements use the "exec" protocol mode, which works behind PgBouncer in
// transaction mode. Postgres infers parameter types from the query, so cast
// parameters where the type is not obvious ($1::uuid), pass JSON through JSON
// and vectors through Vector.
package db

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"aktenfuchs/internal/model"
	"aktenfuchs/internal/tenancy"
)

// Narrow roles for flows that have no tenant yet. See the grants in
// migrations/0001_core.sql.
const (
	Jobs    SystemRole = "aktenfuchs_jobs"    // claim and finish jobs, list tenant ids
	Ingress SystemRole = "aktenfuchs_ingress" // read channels, note their health
	Auth    SystemRole = "aktenfuchs_auth"    // users, sessions, memberships, tokens
	Events  SystemRole = "aktenfuchs_events"  // read and clean up events
	Metrics SystemRole = "aktenfuchs_metrics" // the metrics_* views
	Backup  SystemRole = "aktenfuchs_backup"  // read everything, write the backup_* tables
)

const appRole = "aktenfuchs_app"

// ErrNoActor means that Tx was called with a context without tenancy.Actor.
var ErrNoActor = errors.New("db: context has no actor")

// ErrUnreachable means that there was no connection, or that it broke. Nothing
// is wrong with what was asked: the same works again later.
var ErrUnreachable = errors.New("db: cannot be reached")

// SystemRole names one of the narrow roles.
type SystemRole string

// DB is a connection pool.
type DB struct {
	pool  *pgxpool.Pool
	zone  string // for dates in SQL, see LocalZone
	watch *watch
}

// afterKey finds in a context what waits for the commit.
type afterKey struct{}

// Open creates the pool. It connects lazily; use Ping to check.
func Open(ctx context.Context, dsn string, maxConns int) (*DB, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse database URL: %w", err)
	}
	if maxConns > 0 {
		cfg.MaxConns = int32(maxConns)
	}
	cfg.MaxConnIdleTime = time.Minute
	cfg.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeExec
	cfg.ConnConfig.StatementCacheCapacity = 0
	cfg.ConnConfig.DescriptionCacheCapacity = 0
	cfg.AfterConnect = func(_ context.Context, c *pgx.Conn) error {
		RegisterTypes(c.TypeMap())
		return nil
	}
	w := &watch{}
	cfg.ConnConfig.Tracer = w
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	return &DB{pool: pool, zone: LocalZone(), watch: w}, nil
}

// InZone returns the same database with another time zone, for tests.
func (d *DB) InZone(name string) *DB { return &DB{pool: d.pool, zone: name, watch: d.watch} }

// RegisterTypes teaches pgx to encode model.ID and to return UTC times.
func RegisterTypes(m *pgtype.Map) {
	m.RegisterType(&pgtype.Type{Name: "timestamptz", OID: pgtype.TimestamptzOID, Codec: &pgtype.TimestamptzCodec{ScanLocation: time.UTC}})
	m.RegisterDefaultPgType(model.ID(""), "uuid")
	m.RegisterDefaultPgType([]model.ID(nil), "_uuid")
}

// Close waits for running transactions and closes all connections.
func (d *DB) Close() { d.pool.Close() }

// Ping checks that the database answers.
func (d *DB) Ping(ctx context.Context) error {
	if err := d.pool.Ping(ctx); err != nil {
		return fmt.Errorf("%w: %w", ErrUnreachable, err)
	}
	return nil
}

// Tx runs fn in a transaction that sees what the actor of ctx may see. Casts
// between times and dates use the time zone of the server, as time.Local. It
// commits when fn returns nil. Do not call Tx, or a service that does, inside
// fn: it takes a second connection and can exhaust the pool.
func (d *DB) Tx(ctx context.Context, fn func(ctx context.Context, tx pgx.Tx) error) error {
	a, ok := tenancy.For(ctx)
	if !ok {
		return ErrNoActor
	}
	onlyReads := "off"
	if a.OnlyReads {
		onlyReads = "on"
	}
	return d.run(ctx, pgx.TxOptions{}, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `select set_config('role', $1, true), set_config('app.user_id', $2, true),
			set_config('app.read_tenants', $3, true), set_config('app.edit_tenants', $4, true), set_config('app.admin_tenants', $5, true), set_config('TimeZone', $6, true),
			set_config('app.only_reads', $7, true)`,
			appRole, string(a.UserID), join(a.Readable()), join(a.Editable()), join(a.Admin), d.zone, onlyReads)
		if err != nil {
			return fmt.Errorf("set tenant context: %w", err)
		}
		return fn(ctx, tx)
	})
}

// System runs fn in a transaction with one of the narrow roles and without a
// tenant. Use it to find the tenant, then continue with Tx.
func (d *DB) System(ctx context.Context, role SystemRole, fn func(ctx context.Context, tx pgx.Tx) error) error {
	return d.run(ctx, pgx.TxOptions{}, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select set_config('role', $1, true), set_config('TimeZone', $2, true)`, string(role), d.zone); err != nil {
			return fmt.Errorf("set role %s: %w", role, err)
		}
		return fn(ctx, tx)
	})
}

// Snapshot runs fn in a read-only transaction that sees all rows of all tenants
// as they are at one moment. It holds back the cleanup of old rows in the whole
// database, so fn must not wait for the network. Values read as text look the
// same in every session.
func (d *DB) Snapshot(ctx context.Context, fn func(ctx context.Context, tx pgx.Tx) error) error {
	return d.run(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select set_config('role', $1, true), set_config('TimeZone', 'UTC', true), set_config('DateStyle', 'ISO, YMD', true),
			set_config('IntervalStyle', 'postgres', true), set_config('bytea_output', 'hex', true), set_config('extra_float_digits', '1', true),
			set_config('statement_timeout', '0', true), set_config('idle_in_transaction_session_timeout', '15min', true)`, string(Backup)); err != nil {
			return fmt.Errorf("set role %s: %w", Backup, err)
		}
		return fn(ctx, tx)
	})
}

// TenantIDs lists the real tenants, for work that goes tenant by tenant.
func (d *DB) TenantIDs(ctx context.Context) (ids []model.ID, err error) {
	err = d.System(ctx, Jobs, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select id from tenants where kind <> 'virtual' order by id`)
		if err != nil {
			return err
		}
		ids, err = pgx.CollectRows(rows, pgx.RowTo[model.ID])
		return err
	})
	return ids, err
}

func (d *DB) run(ctx context.Context, o pgx.TxOptions, fn func(ctx context.Context, tx pgx.Tx) error) error {
	module := caller()
	ctx = context.WithValue(ctx, moduleKey{}, module)
	var after []func()
	ctx = context.WithValue(ctx, afterKey{}, &after)
	var start time.Time
	lost := true // no connection yet
	err := pgx.BeginTxFunc(ctx, d.pool, o, func(tx pgx.Tx) error {
		start = time.Now()
		err := fn(ctx, tx)
		lost = err != nil && tx.Conn().IsClosed()
		return err
	})
	if err != nil && lost && ctx.Err() == nil {
		err = fmt.Errorf("%w: %w", ErrUnreachable, err)
	}
	if ob := d.watch.observer(); ob != nil && !start.IsZero() {
		ob.Tx(module, time.Since(start))
	}
	if err == nil {
		for _, fn := range after {
			fn()
		}
	}
	return err
}

// AfterCommit calls fn once the transaction of ctx is committed, and never if
// it is rolled back. ctx is the one that Tx or System gave to its function.
func AfterCommit(ctx context.Context, fn func()) {
	if after, ok := ctx.Value(afterKey{}).(*[]func()); ok {
		*after = append(*after, fn)
	}
}

func join(ids []model.ID) string {
	s := make([]string, len(ids))
	for i, id := range ids {
		s[i] = string(id)
	}
	return strings.Join(s, ",")
}

// JSON passes v as a JSON parameter.
func JSON(v any) pgtype.TextValuer { return jsonArg{v} }

type jsonArg struct{ v any }

// GoString keeps the content out of the errors of pgx, which print arguments.
func (jsonArg) GoString() string { return "JSON" }

func (j jsonArg) TextValue() (pgtype.Text, error) {
	b, err := model.MarshalJSON(j.v)
	return pgtype.Text{String: string(b), Valid: err == nil}, err
}

// Vector passes an embedding as a parameter; cast it with ::vector. Nil is NULL.
func Vector(v []float32) pgtype.TextValuer { return vectorArg(v) }

type vectorArg []float32

func (v vectorArg) TextValue() (pgtype.Text, error) {
	if v == nil {
		return pgtype.Text{}, nil
	}
	b := make([]byte, 0, len(v)*10+2)
	b = append(b, '[')
	for i, f := range v {
		if i > 0 {
			b = append(b, ',')
		}
		b = strconv.AppendFloat(b, float64(f), 'g', -1, 32)
	}
	return pgtype.Text{String: string(append(b, ']')), Valid: true}, nil
}

// IsCode reports whether err is a Postgres error with one of the SQLSTATE codes.
func IsCode(err error, codes ...string) bool {
	var pe *pgconn.PgError
	if !errors.As(err, &pe) {
		return false
	}
	for _, c := range codes {
		if pe.Code == c {
			return true
		}
	}
	return false
}
