package backup

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

// What a restore does with a table.
const (
	back = "back" // as it was when the backup was made
	off  = "off"  // comes back switched off, see ended
	ends = "ends" // empty afterwards: it must not come back
	own  = "own"  // of the place that makes backups, not in a backup
)

type decision struct {
	what string
	why  string // needed for tables that let somebody in or send something out, see letsIn
	on   string // for off: the condition of a row that still works, of which none may be left
}

// restored has every table. Before you add one: if a person ends something in
// it (a token, a share, a membership) and an older backup is restored, may that
// come back? Does a row of it send something out?
var restored = map[string]decision{
	"schema_migrations": {what: own}, "restore_state": {what: own}, "backup_lease": {what: own}, "backup_objects": {what: own}, "backup_pairs": {what: own},
	"backup_recovery_keys": {what: own}, "backup_slots": {what: own}, "backup_snapshots": {what: own}, "backup_targets": {what: own},

	"sessions": {what: ends}, "login_attempts": {what: ends}, "mailbox_logins": {what: ends}, "periodic": {what: ends}, "events": {what: ends},
	"exports": {what: ends}, "export_volumes": {what: ends}, "oauth_clients": {what: ends}, "oauth_grants": {what: ends}, "oauth_tokens": {what: ends},
	"push_subscriptions": {what: ends},

	"api_tokens":      {what: off, on: `not off`},
	"calendar_tokens": {what: off, on: `not off`},
	"webhooks":        {what: off, on: `enabled`},
	"handovers":       {what: off, on: `state = 'open'`}, // whoever accepts one owns the document
	"integrations":    {what: off, on: `config->>'enabled' = 'true'`},

	"shares":          {what: back, why: "nobody else knows what is shared; on the list for the admin, see review"},
	"memberships":     {what: back, why: "nobody else knows who belongs where; on the list for the admin"},
	"users":           {what: back, why: "disabled_at is on the list for the admin"},
	"user_passwords":  {what: back, why: "nobody could log in"},
	"user_identities": {what: back, why: "nobody could log in"},
	"channels":        {what: back, why: "paused until resume"},
	"pdf_passwords":   {what: back, why: "content"},
	"ai_accounts":     {what: back, why: "the person's own key"},
	"ai_reservations": {what: back, why: "expire by themselves"},
	"mail_signins":    {what: back, why: "with the channel, paused until resume"},
	"mail_clients":    {what: back, why: "only tells mail servers who asks"},

	"access_settings": {what: back}, "ai_settings": {what: back}, "ai_tenants": {what: back}, "ai_usage": {what: back, why: "only counts tokens of a model"}, "ai_user_caps": {what: back},
	"audit_log": {what: back}, "blob_checks": {what: back}, "blob_chunks": {what: back}, "blobs": {what: back}, "categories": {what: back},
	"channel_addresses": {what: back, why: "with the channel, paused until resume"}, "channel_polls": {what: back}, "chat_actions": {what: back}, "chat_messages": {what: back}, "chat_turns": {what: back, why: "expire by themselves"},
	"chats": {what: back}, "chunks": {what: back}, "correspondents": {what: back}, "deadlines": {what: back}, "dismissed_tips": {what: back},
	"document_categories": {what: back}, "document_changes": {what: back}, "document_files": {what: back}, "document_grants": {what: back},
	"document_ingest": {what: back}, "document_origins": {what: back}, "document_suggestions": {what: back}, "document_tags": {what: back},
	"documents": {what: back}, "facts": {what: back}, "firefly_suggestions": {what: back}, "import_items": {what: back},
	"ingest_mails": {what: back}, "jobs": {what: back}, "left_mails": {what: back}, "links": {what: back}, "mail_seen": {what: back},
	"mailbox_mails": {what: back, why: "with the channel, paused until resume"}, "mailbox_rules": {what: back}, "mailbox_senders": {what: back}, "document_mails": {what: back}, "pages": {what: back},
	"search_usage": {what: back}, "sent": {what: back}, "stack_proposals": {what: back}, "stack_refusals": {what: back}, "document_prints": {what: back}, "duplicate_gifts": {what: back}, "duplicate_proposals": {what: back}, "duplicate_refusals": {what: back}, "tags": {what: back}, "tenants": {what: back},
}

// letsIn finds the tables that need a reason to come back: somebody gets in with
// them, or they can be ended.
const letsIn = `select distinct c.relname::text from pg_class c join pg_attribute a on a.attrelid = c.oid
	where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p') and a.attnum > 0 and not a.attisdropped
	and (a.attname ~ '(token|secret|password|hash$|revoked|disabled|expires|endpoint)' and a.attname <> 'sha256' or c.relname = 'memberships') order by 1`

func column(t *testing.T, q querier, sql string) []string {
	t.Helper()
	rows, err := q.Query(t.Context(), sql)
	if err != nil {
		t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return out
}

const allTables = `select relname::text from pg_class where relnamespace = 'public'::regnamespace and relkind in ('r', 'p') order by 1`

func rowsOf(t *testing.T, q querier, table string) string {
	t.Helper()
	return column(t, q, `select count(*)::text from `+pgx.Identifier{table}.Sanitize())[0]
}

// Every table has a decision, and a real restore does what the decision says.
func TestEveryTableHasADecisionForTheRestore(t *testing.T) {
	t.Parallel()
	w := newReady(t).small()
	w.fillRest()
	tables := column(t, w.Super, allTables)
	for _, table := range tables {
		if _, ok := restored[table]; !ok {
			t.Errorf("table %s: nobody has decided what a restore does with it; see restored", table)
		}
	}
	for table := range restored {
		if !slices.Contains(tables, table) {
			t.Errorf("table %s does not exist any more", table)
		}
	}
	for _, table := range column(t, w.Super, letsIn) {
		if d := restored[table]; d.what == back && d.why == "" {
			t.Errorf("table %s lets somebody in or can be ended; say why it may come back", table)
		}
	}
	if t.Failed() {
		return
	}

	before := map[string]string{}
	for _, table := range tables {
		before[table] = rowsOf(t, w.Super, table)
	}
	w.must(w.run())
	w.filled()
	d := w.emptyDatabase()
	_, err := w.restore(w.newest(w.keys[0].Text), d)
	w.must(err)
	for _, table := range tables {
		after := rowsOf(t, d.conn, table)
		switch restored[table].what {
		case ends:
			if after != "0" {
				t.Errorf("table %s has %s rows after the restore, it must be empty", table, after)
			}
		case off:
			on := `select count(*)::text from ` + table + ` where ` + restored[table].on
			if n := column(t, w.Super, on)[0]; n == "0" {
				t.Errorf("table %s has nothing that is on, so nobody knows whether a restore switches it off", table)
			}
			if n := column(t, d.conn, on)[0]; n != "0" || after == "0" {
				t.Errorf("table %s has %s rows after the restore, %s of them on", table, after, n)
			}
		case back:
			if after == "0" {
				t.Errorf("table %s had %s rows and has none after the restore", table, before[table])
			}
		}
	}
}
