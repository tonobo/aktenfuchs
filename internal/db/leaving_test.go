package db_test

import (
	"slices"
	"testing"

	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
)

// What becomes of a row when a person leaves an archive, or is blocked.
const (
	ends  = "ends"  // it no longer works, and does not begin again by itself
	rests = "rests" // it does not work as long as the person may not come in
	stays = "stays"
)

type parting struct {
	leaves, blocked string
	on              string // for ends: the condition of a row that works; $1 is the person, $2 their own archive
	why             string // for stays of what lets somebody in or sends something out
}

var (
	content = parting{leaves: stays, blocked: stays} // of the archive, which others go on with
	private = parting{leaves: stays, blocked: rests, why: "reaches only what the person may see at that moment"}
	author  = parting{leaves: stays, blocked: stays, why: "only says who it was"}
)

// partings has every column with a key to people or archives. Before you add one:
// does it let that person in, send something out in their name, or show their
// things to those they have left? Then it has to end, in app_admin_lost,
// app_group_left or app_user_disabled, or whoever stays has to hear of it.
var partings = map[string]parting{
	"webhooks.created_by":           {leaves: ends, blocked: ends, on: `created_by = $1 and enabled`},
	"integrations.created_by":       {leaves: ends, blocked: ends, on: `created_by = $1 and (secret is not null or config->>'enabled' = 'true')`},
	"channels.connected_by":         {leaves: ends, blocked: ends, on: `connected_by = $1 and (secret is not null or signin_id is not null)`},
	"memberships.user_id":           {leaves: ends, blocked: rests, on: `user_id = $1 and tenant_id <> $2 and state = 'active'`},
	"shares.owner_tenant":           {leaves: ends, blocked: stays, on: `owner_tenant = $2 and revoked_at is null`, why: "somebody who is blocked for a while finds everything as it was; an admin can end it"},
	"shares.target_tenant":          {leaves: stays, blocked: rests, why: "with an archive, whoever belongs to it"},
	"document_grants.target_tenant": {leaves: ends, blocked: stays, on: `document_id in (select id from documents where tenant_id = $2) and target_tenant <> $2`, why: "follows shares"},

	"sessions.user_id": private, "api_tokens.user_id": private, "calendar_tokens.user_id": private, "oauth_grants.user_id": private,
	"push_subscriptions.user_id": private, "mailbox_logins.user_id": private, "mail_signins.user_id": private, "ai_accounts.user_id": private, "chats.user_id": private,
	"user_identities.user_id": private, "user_passwords.user_id": private, "tenants.user_id": private,
	"chat_turns.user_id": private, "dismissed_tips.user_id": private, "search_usage.user_id": private, "sent.user_id": private, "ai_user_caps.user_id": private,

	"ai_tenants.set_by": author, "deadlines.created_by": author, "documents.created_by": author, "exports.created_by": author, "handovers.created_by": author,
	"shares.created_by": author,

	"chats.tenant_scope":    {leaves: stays, blocked: rests, why: "of the person; every question looks only at what they may see then"},
	"handovers.from_tenant": content, "handovers.to_tenant": content,
	"ai_tenants.tenant_id": content, "ai_usage.tenant_id": content, "audit_log.tenant_id": content, "blobs.tenant_id": content, "categories.tenant_id": content,
	"channels.tenant_id": content, "correspondents.tenant_id": content, "deadlines.tenant_id": content, "document_suggestions.target_tenant": content, "duplicate_proposals.tenant_id": content,
	"documents.tenant_id": content, "export_volumes.tenant_id": content, "exports.tenant_id": content, "firefly_suggestions.tenant_id": content,
	"import_items.tenant_id": content, "integrations.tenant_id": content, "jobs.tenant_id": content, "left_mails.tenant_id": content, "mail_seen.tenant_id": content,
	"mailbox_mails.tenant_id": content, "mailbox_rules.tenant_id": content, "mailbox_senders.tenant_id": content, "memberships.tenant_id": content, "pdf_passwords.tenant_id": content,
	"stack_proposals.tenant_id": content, "tags.tenant_id": content, "webhooks.tenant_id": content,
}

// Every key has a decision, and what ends has ended.
func TestWhatEndsWhenSomebodyLeaves(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	keys := column(t, e.Super, `select c.conrelid::regclass || '.' || a.attname from pg_constraint c join pg_attribute a on a.attrelid = c.conrelid and a.attnum = any (c.conkey)
		where c.contype = 'f' and c.confrelid in ('users'::regclass, 'tenants'::regclass) order by 1`)
	for _, key := range keys {
		if _, ok := partings[key]; !ok {
			t.Errorf("%s: nobody has decided what becomes of it when that person leaves the archive or is blocked; see partings", key)
		}
	}
	for key, p := range partings {
		if !slices.Contains(keys, key) {
			t.Errorf("%s does not exist any more", key)
		}
		if (p.leaves == ends || p.blocked == ends) != (p.on != "") {
			t.Errorf("%s: what ends needs the condition of a row that works, and only that", key)
		}
	}

	ben := e.User("Ben")
	prepare := func(name string) (dbtest.Person, []model.ID) {
		p, firm, group := e.User(name), e.Tenant("business", "Firma "+name), e.Tenant("virtual", "Gruppe "+name)
		for _, at := range []model.ID{firm, group} {
			e.Member(at, ben.ID, "admin", "active")
			e.Member(at, p.ID, "admin", "active")
		}
		e.ShareDocument(p.Tenant, e.Document(p.Tenant, "Miete"), group, "read")
		e.Exec(`insert into webhooks (tenant_id, url, secret, created_by) values ($1, 'https://example.org', '\x00', $2)`, firm, p.ID)
		e.Exec(`insert into integrations (tenant_id, kind, config, secret, created_by) values ($1, 'firefly', '{"enabled": true}', '\x00', $2)`, firm, p.ID)
		e.Exec(`insert into channels (tenant_id, kind, name, config, secret, connected_by) values ($1, 'imap', 'Post', '{}', '\x00', $2)`, firm, p.ID)
		return p, []model.ID{firm, group}
	}
	check := func(p dbtest.Person, when string, what func(parting) string) {
		t.Helper()
		for key, x := range partings {
			if x.on == "" {
				continue
			}
			table := key[:slices.Index([]byte(key), '.')]
			n := dbtest.Get[int](e, `select count(*) from `+table+` where $1::uuid is not null and $2::uuid is not null and `+x.on, p.ID, p.Tenant)
			if want := what(x); (n == 0) != (want == ends) {
				t.Errorf("%s: %s, %d rows work, but it %s", key, when, n, want)
			}
		}
	}
	works := func(parting) string { return stays }

	anna, places := prepare("Anna")
	check(anna, "before leaving", works)
	for _, at := range places {
		e.Exec(`delete from memberships where tenant_id = $1 and user_id = $2`, at, anna.ID)
	}
	check(anna, "after leaving", func(x parting) string { return x.leaves })

	clara, _ := prepare("Clara")
	check(clara, "before being blocked", works)
	e.Exec(`update users set disabled_at = now() where id = $1`, clara.ID)
	check(clara, "blocked", func(x parting) string { return x.blocked })
}
