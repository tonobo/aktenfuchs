package dbtest

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/model"
	"aktenfuchs/internal/tenancy"
)

// CheckSchema fails the test if a table, view or function of any migration
// gets around row-level security.
func CheckSchema(e *Env) {
	e.t.Helper()
	for _, name := range strs(e, `select relname from pg_class where relnamespace = 'public'::regnamespace
		and relkind in ('r', 'p') and relname <> 'schema_migrations' and not (relrowsecurity and relforcerowsecurity)`) {
		e.t.Errorf("table %s does not force row-level security; call app_protect_tenant_table or app_protect_document_table", name)
	}
	for _, name := range strs(e, `select c.relname from pg_class c where relnamespace = 'public'::regnamespace and relkind in ('v', 'm')
		and pg_get_userbyid(relowner) <> 'aktenfuchs_internal' and coalesce(not 'security_invoker=true' = any (reloptions), true)
		and (has_table_privilege('aktenfuchs_app', oid, 'select') or has_table_privilege('aktenfuchs_metrics', oid, 'select'))`) {
		e.t.Errorf("view %s must be security_invoker or belong to aktenfuchs_internal", name)
	}
	for _, name := range strs(e, `select oid::regprocedure::text from pg_proc where pronamespace = 'public'::regnamespace and prosecdef
		and (has_function_privilege('public', oid, 'execute') or pg_get_userbyid(proowner) <> 'aktenfuchs_internal'
			or coalesce(not proconfig::text like '%search_path%', true))`) {
		e.t.Errorf("function %s is security definer: revoke it from public, give it to aktenfuchs_internal and set its search_path", name)
	}
	for _, name := range strs(e, `select rolname from pg_roles where rolname like 'aktenfuchs%' and (rolsuper or rolbypassrls)`) {
		e.t.Errorf("role %s bypasses row-level security", name)
	}
}

// CheckIsolation fails the test if somebody without access sees a row in any
// table. It can only check tables that have rows, so fill yours first. It
// returns those that are empty.
func CheckIsolation(e *Env) (empty []string) {
	e.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	// Somebody with full rights in another tenant ...
	stranger := tenancy.With(ctx, tenancy.Actor{UserID: model.NewID(), Admin: []model.ID{model.NewID()}})
	// ... and the bare role on a connection that had a context before.
	conn, err := pgx.Connect(ctx, e.DSN)
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	noContext := func(sql string) (n int, err error) {
		if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `select set_config('role', 'aktenfuchs_app', true), set_config('app.user_id', id::text, true),
				set_config('app.read_tenants', id::text, true) from (select gen_random_uuid() as id) x`)
			return err
		}); err != nil {
			return 0, err
		}
		err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `set local role aktenfuchs_app`); err != nil {
				return err
			}
			return tx.QueryRow(ctx, sql).Scan(&n)
		})
		return n, err
	}

	// The directory is open to everybody with a login.
	for _, from := range []string{"app_directory_users()", "app_directory()"} {
		if n, err := noContext(`select count(*) from ` + from); err != nil || n != 0 {
			e.t.Errorf("without context: %d rows of %s, err %v", n, from, err)
		}
	}
	// Of some tables only single columns may be read, and count(*) needs one.
	for _, from := range strs(e, `select format('(select %I from %I) x', (select attname from pg_attribute where attrelid = c.oid and attnum > 0 and not attisdropped
			and has_column_privilege('aktenfuchs_app', attrelid, attnum, 'select') order by attnum limit 1), relname)
		from pg_class c where relnamespace = 'public'::regnamespace and relkind in ('r', 'p') and has_any_column_privilege('aktenfuchs_app', oid, 'select') order by relname`) {
		sql := `select count(*) from ` + from
		if Get[int](e, sql) == 0 {
			empty = append(empty, from)
			continue
		}
		var n int
		if err := e.DB.Tx(stranger, func(ctx context.Context, tx pgx.Tx) error { return tx.QueryRow(ctx, sql).Scan(&n) }); err != nil || n != 0 {
			e.t.Errorf("a stranger sees %d rows of %s, err %v", n, from, err)
		}
		if n, err := noContext(sql); err != nil || n != 0 {
			e.t.Errorf("without context: %d rows of %s, err %v", n, from, err)
		}
	}
	return empty
}

func strs(e *Env, sql string) []string {
	e.t.Helper()
	rows, err := e.Super.Query(context.Background(), sql)
	if err != nil {
		e.t.Fatal(err)
	}
	s, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		e.t.Fatal(err)
	}
	return s
}
