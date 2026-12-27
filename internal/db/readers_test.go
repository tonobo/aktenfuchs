package db_test

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/tenancy"
)

// What programs that somebody has connected may read, because their tools need
// it. Every other table is closed. Before you add one: no secrets, nothing
// that says more than the documents do.
var openToReaders = []string{"categories", "chunks", "correspondents", "document_categories", "document_grants", "document_tags", "documents",
	"facts", "pages", "search_usage", "tags", "tenants"}

// Where a search of theirs is counted. ai_accounts, ai_usage and
// ai_reservations have triggers of their own, for what a search writes there.
var writtenByReaders = []string{"search_usage"}

func TestProgramsOnlyReadDocuments(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna, _ := seedEverything(e)
	e.Exec(`insert into oauth_grants (user_id, client_id, app_name, app_host, resource, redirect_uri, code_hash, code_challenge, code_expires_at)
		values ($1, 'x', 'x', 'x', 'x', 'x', 'x', 'x', now())`, anna.ID)
	e.Exec(`insert into ai_accounts (user_id, kind, secret) values ($1, 'hetzner', '\x00')`, anna.ID)
	e.Exec(`insert into ai_tenants (tenant_id, own, account_id) select $1, true, id from ai_accounts`, anna.Tenant)
	person := e.As(anna.ID)
	a, _ := tenancy.For(person)
	program := tenancy.With(person, a.Reader())

	names := func(sql string) []string {
		rows, err := e.Super.Query(t.Context(), sql)
		if err != nil {
			t.Fatal(err)
		}
		out, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	const tables = ` from pg_class c where relnamespace = 'public'::regnamespace and relkind in ('r', 'p') and relname <> 'schema_migrations' `
	seen := 0
	for _, table := range names(`select relname::text` + tables + `and has_any_column_privilege('aktenfuchs_app', oid, 'select') order by 1`) {
		var n int
		count := `select count(*) from ` + table
		if table == "oauth_grants" {
			count = `select count(id) from ` + table
		}
		read := func(ctx context.Context, tx pgx.Tx) error { return tx.QueryRow(ctx, count).Scan(&n) }
		if err := e.DB.Tx(person, read); err != nil {
			t.Fatal(table, err)
		}
		mine := n
		if err := e.DB.Tx(program, read); err != nil {
			t.Fatal(table, err)
		}
		if mine > 0 {
			seen++
		}
		if open := slices.Contains(openToReaders, table); !open && n != 0 || open && n != mine {
			t.Errorf("%s: a program reads %d of %d rows; see openToReaders", table, n, mine)
		}
	}
	if seen < 20 {
		t.Errorf("only %d tables have rows", seen)
	}
	// Also for tables without rows here.
	if open := names(`select relname::text` + tables + `and not exists (select 1 from pg_policy where polrelid = c.oid and polname = 'only_reads' and not polpermissive) order by 1`); !slices.Equal(open, openToReaders) {
		t.Errorf("readable: %v", open)
	}
	if open := names(`select relname::text` + tables + `and not exists (select 1 from pg_trigger where tgrelid = c.oid and tgname = 'only_reads' and tgenabled = 'O') order by 1`); !slices.Equal(open, writtenByReaders) {
		t.Errorf("writable: %v", open)
	}

	for _, sql := range []string{
		`insert into api_tokens (user_id, name, token_hash) values (app_user(), 'made by a program', 'h2')`,
		`delete from api_tokens`, `delete from oauth_grants where user_id = app_user()`, `update users set name = 'x' where id = app_user()`,
		`insert into chats (user_id, title) values (app_user(), 'x')`, `delete from chats`, `update documents set title = 'x'`, `delete from memberships where user_id = app_user()`,
		`insert into ai_usage (tenant_id, provider, model, operation) select id, 'p', 'm', 'chat' from tenants where user_id = app_user()`,
		// These run with the rights of the database itself.
		`select app_register_push('https://push.example/x', 'k', 'a', 'ua')`, `select app_create_tenant('business', 'x', '')`,
		`select app_ai_own_cap(1)`, `select app_ai_own_remove()`, `select app_ai_own_save('{"kind":"hetzner","baseUrl":"","hasScanKey":false,"modelChat":"x","modelExtract":"","modelEmbed":"","traits":{}}', '\x01')`,
	} {
		_, err := inTx(e.DB, program, sql)
		if err == nil {
			t.Errorf("a program may: %s", sql)
			continue
		}
		wantCode(t, err, "42501")
	}
	if _, err := e.Super.Exec(t.Context(), `select set_config('app.only_reads', 'on', false)`); err != nil {
		t.Fatal(err)
	}
	for sql, ok := range map[string]bool{`update ai_accounts set problem = 'key', problem_at = now()`: true, `update ai_accounts set model_chat = 'x'`: false, `update ai_accounts set traits = '{"a":1}'`: false} {
		if _, err := e.Super.Exec(t.Context(), sql); (err == nil) != ok {
			t.Errorf("%s: %v", sql, err)
		}
	}
	if _, err := e.Super.Exec(t.Context(), `select set_config('app.only_reads', '', false)`); err != nil {
		t.Fatal(err)
	}
	// The next one on the same connection is a person again.
	if n, err := inTx(e.DB, person, `update users set name = 'Anna F.' where id = app_user()`); err != nil || n != 1 {
		t.Error(n, err)
	}
	if n, err := inTx(e.DB, program, `insert into search_usage (user_id, at) values (app_user(), array[now()]) on conflict (user_id) do update set at = excluded.at`); err != nil || n != 1 {
		t.Error(n, err)
	}
}
