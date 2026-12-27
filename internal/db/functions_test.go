package db_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/tenancy"
)

// answers are the functions that say something, or write something, although
// who calls has no right to what the ids belong to. Everything else has to stay
// silent. A new one needs a reason why that may be so.
var answers = map[string]string{
	"app_directory":       "names, open to everybody with a login",
	"app_directory_users": "names, open to everybody with a login",
	"app_managed_people":  "ids of archives that the directory has as well",
	"app_ai_closed":       "ids of archives that keep to another AI, for the filter of a request; no route gives them out",
	"app_ai_may_order":    "whether who asks may use AI, whatever the archive is",
	"app_ai_own_allowed":  "a setting of the installation",
	"app_ai_mine":         "only about who asks",
	"app_ai_my_tenants":   "only about who asks",
	"app_ai_moved":        "an empty row",
	"app_count_sent":      "counts for who asks",
	"app_register_push":   "a browser belongs to who is signed in there, and only it knows its address",
	"app_push_used":       "for jobs only, notes the time",
}

// Functions with the rights of their owner pass by row-level security, so each
// of them has to check by itself who asks. This calls every one that requests
// may use, with the ids of Anna in every place, as people without a right.
func TestDefinerFunctionsWithForeignIDs(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	anna, doc := seedEverything(e)
	ben, cleo := e.User("Ben"), e.User("Cleo")
	e.Exec(`update webhooks set created_by = $1`, anna.ID)
	e.Exec(`update integrations set created_by = $1`, anna.ID)
	e.ShareDocument(anna.Tenant, e.Document(anna.Tenant, "Geteilt"), cleo.Tenant, "read")
	ids := map[string]model.ID{"tenant": anna.Tenant, "document": doc, "user": anna.ID}
	for _, table := range []string{"tags", "shares", "handovers", "jobs", "chats", "chat_messages", "exports", "webhooks", "deadlines", "links", "oauth_grants", "mailbox_logins"} {
		ids[table] = dbtest.Get[model.ID](e, `select id from `+table+` limit 1`)
	}
	ids["channel"] = dbtest.Get[model.ID](e, `select id from channels where tenant_id = $1 limit 1`, anna.Tenant)
	var all []string
	for _, id := range ids {
		all = append(all, string(id))
	}
	value := func(typ, id string) string {
		switch typ {
		case "uuid":
			return "'" + id + "'::uuid"
		case "uuid[]":
			return "array['" + strings.Join(all, "','") + "']::uuid[]"
		case "text":
			return "'typ:rechnung'"
		case "text[]":
			return "array['89.90', 'https://push.example.org', '" + sha + "']"
		case "numeric[]":
			return "array[89.90]"
		case "tsquery":
			return "to_tsquery('simple', 'strom')"
		case "tsquery[]":
			return "array[to_tsquery('simple', 'strom')]"
		case "integer", "bigint", "numeric", "double precision":
			return "10::" + typ
		case "boolean":
			return "true"
		case "jsonb":
			return "'{}'::jsonb"
		case "interval":
			return "'0 seconds'::interval"
		case "timestamp with time zone":
			return "now()"
		}
		return "null::" + typ
	}

	type function struct {
		Name string
		Args []string
	}
	rows, err := e.Super.Query(t.Context(), `select proname::text, array(select format_type(a, null) from unnest(proargtypes::oid[]) a)::text[]
		from pg_proc where pronamespace = 'public'::regnamespace and prosecdef and has_function_privilege('aktenfuchs_app', oid, 'execute')
		and prorettype <> 'trigger'::regtype order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	functions, err := pgx.CollectRows(rows, pgx.RowToStructByPos[function])
	if err != nil || len(functions) < 50 {
		t.Fatal(len(functions), err)
	}
	people := map[string]context.Context{
		"a stranger":               e.As(ben.ID),
		"a reader of one document": e.As(cleo.ID),
		"a job of another tenant":  e.AsTenant(ben.Tenant),
		"somebody made up":         tenancy.With(t.Context(), tenancy.Actor{UserID: model.NewID(), Admin: []model.ID{model.NewID()}}),
	}
	undo := errors.New("undo")
	found := map[string]bool{}
	for _, f := range functions {
		for key, id := range ids {
			if key != "tenant" && !slices.Contains(f.Args, "uuid") {
				continue
			}
			args := make([]string, len(f.Args))
			for i, typ := range f.Args {
				args[i] = value(typ, string(id))
			}
			call := fmt.Sprintf(`select coalesce(string_agg(x::text, ' '), '') from %s(%s) x`, f.Name, strings.Join(args, ", "))
			for who, ctx := range people {
				var said, before, wrote string
				// Counts of the connection, also from transactions before this one.
				const written = `select coalesce(string_agg(relname || ' ' || n_tup_ins + n_tup_upd + n_tup_del, ', ' order by relname), '')
					from pg_stat_xact_user_tables where n_tup_ins + n_tup_upd + n_tup_del > 0`
				err := e.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
					if err := tx.QueryRow(ctx, written).Scan(&before); err != nil {
						return err
					}
					if err := tx.QueryRow(ctx, call).Scan(&said); err != nil {
						return err
					}
					if err := tx.QueryRow(ctx, written).Scan(&wrote); err != nil {
						return err
					}
					if wrote == before {
						wrote = ""
					}
					return undo
				})
				if !errors.Is(err, undo) {
					said, wrote = "", "" // refused, which also takes back what it wrote
				}
				if slices.Contains([]string{"", "f", "false", "0", "{}"}, said) && wrote == "" {
					continue
				}
				found[f.Name] = true
				if answers[f.Name] == "" {
					t.Errorf("%s with the id of the %s answers %s: %.200s, and writes to: %s", f.Name, key, who, said, wrote)
				}
			}
		}
	}
	for name := range answers {
		if !found[name] {
			t.Errorf("%s stays silent, take it out of answers", name)
		}
	}
}
