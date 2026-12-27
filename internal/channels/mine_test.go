package channels_test

import (
	"net/http"
	"testing"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/channels"
	"aktenfuchs/internal/channels/feed/feedtest"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/tenants"
)

// A mailbox in an archive with two admins stays that of the person who signed in.
func TestMailboxOfAnotherAdmin(t *testing.T) {
	t.Parallel()
	p := feedtest.NewProvider(t, false, annaMail)
	s := apptest.New(t, apptest.Options{Modules: []func(*app.App) error{channels.Register, tenants.Register}, Config: func(c *config.Config) { c.Google = p.Client }})
	anna, ben := s.User("Anna"), s.User("Ben")
	firm := s.Tenant("business", "Laden")
	s.Member(firm, anna.ID, "admin", "active")
	s.Member(firm, ben.ID, "admin", "active")
	a, b := s.As(anna), s.As(ben)
	login := func(c *apptest.Client, body object) string {
		return browser(t, c, body, nil).Query().Get("login")
	}
	var c model.Channel
	if status, code := a.JSON("POST", "/channels", object{"tenantId": firm, "kind": "imap", "name": "Laden", "login": login(a, object{"auth": "google", "address": annaMail}), "config": object{"folder": "Belege", "sinceDays": 30}}, &c); status != http.StatusCreated || !c.Mine {
		t.Fatalf("create: %d %s, mine %v", status, code, c.Mine)
	}
	path := "/channels/" + string(c.ID)
	want := func(who *apptest.Client, method, sub string, body any, status int) {
		t.Helper()
		if got, code := who.JSON(method, path+sub, body, nil); got != status {
			t.Errorf("%s %s %v: %d %s, want %d", method, sub, body, got, code, status)
		}
	}
	seen := apptest.Get[model.Channel](b, path)
	if seen.Mine {
		t.Error("ben's, says the server")
	}
	with := func(k string, v any) object {
		conf := object{k: v}
		for key, x := range seen.Config {
			if _, ok := conf[key]; !ok && key != "hasPassword" && key != "provider" {
				conf[key] = x
			}
		}
		return object{"config": conf, "name": "Neu"}
	}
	want(b, "GET", "/folders", nil, http.StatusForbidden)
	want(b, "POST", "/folders", object{"name": "VonBen"}, http.StatusForbidden)
	for k, v := range map[string]any{"folder": "INBOX", "sinceDays": 0, "moveTo": "VonBen", "keyword": "x", "choose": true} {
		want(b, "PATCH", "", with(k, v), http.StatusForbidden)
	}
	want(b, "PATCH", "", with("folder", "Belege"), http.StatusOK) // only the name
	want(b, "PATCH", "", object{"enabled": false}, http.StatusOK)
	want(b, "PATCH", "", object{"enabled": true}, http.StatusOK)
	want(a, "GET", "/folders", nil, http.StatusOK)
	want(a, "PATCH", "", with("folder", "INBOX"), http.StatusOK)

	// Whoever can sign in to the mailbox may change it. The list starts anew.
	s.Exec(`insert into mailbox_mails (tenant_id, channel_id, mail_key, uid, sent_at, sign) values ($1, $2, 'k', 1, now(), 'likely')`, firm, c.ID)
	want(b, "PATCH", "", object{"login": login(b, object{"auth": "google", "channelId": c.ID})}, http.StatusOK)
	want(b, "PATCH", "", with("folder", "Belege"), http.StatusOK)
	want(a, "PATCH", "", with("folder", "INBOX"), http.StatusForbidden)
	if n := dbtest.Get[int](s.Env, `select count(*) from mailbox_mails`); n != 0 {
		t.Errorf("ben got the list of anna: %d", n)
	}

	// Who leaves, is blocked or deleted takes the login along.
	for name, leave := range map[string]func(){
		"removed": func() {
			if status, code := b.JSON("DELETE", "/tenants/"+string(firm)+"/members/"+string(anna.ID), nil, nil); status >= 300 {
				t.Fatalf("remove: %d %s", status, code)
			}
		},
		"no admin": func() {
			s.Exec(`update memberships set role = 'viewer' where user_id = $1 and tenant_id = $2`, anna.ID, firm)
		},
		"blocked": func() { s.Exec(`update users set disabled_at = now() where id = $1`, anna.ID) },
	} {
		s.Exec(`update users set disabled_at = null where id = $1`, anna.ID)
		s.Exec(`insert into memberships (tenant_id, user_id, role, state) values ($1, $2, 'admin', 'active') on conflict (tenant_id, user_id) do update set role = 'admin', state = 'active'`, firm, anna.ID)
		s.Exec(`update channels set connected_by = $2, token = '\x01', last_problem = null where id = $1`, c.ID, anna.ID)
		leave()
		if !dbtest.Get[bool](s.Env, `select secret is null and token is null and connected_by is null and enabled and last_problem = 'login_expired' from channels where id = $1`, c.ID) {
			t.Errorf("%s: the login is still there", name)
		}
	}
	// Who waits for approval is not gone, and an archive that nobody may enter only rests.
	kept := func(what string) {
		t.Helper()
		if !dbtest.Get[bool](s.Env, `select token is not null and connected_by is not null from channels where id = $1`, c.ID) {
			t.Errorf("%s: the login is gone", what)
		}
	}
	again := func() {
		s.Exec(`update users set disabled_at = null`)
		s.Exec(`update memberships set role = 'admin', state = 'active' where tenant_id = $1`, firm)
		s.Exec(`insert into memberships (tenant_id, user_id, role, state) values ($1, $2, 'admin', 'active') on conflict do nothing`, firm, anna.ID)
		s.Exec(`update channels set connected_by = $2, token = '\x01', last_problem = null where id = $1`, c.ID, anna.ID)
	}
	again()
	s.Exec(`update users set disabled_at = now(), waiting_since = now() where id = $1`, anna.ID)
	kept("waiting")
	s.Exec(`update users set waiting_since = null where id = $1`, anna.ID) // the answer is no
	if dbtest.Get[bool](s.Env, `select token is not null from channels where id = $1`, c.ID) {
		t.Error("refused: the login is still there")
	}
	again()
	s.Exec(`update memberships set role = 'viewer' where user_id = $1 and tenant_id = $2`, ben.ID, firm)
	s.Exec(`update users set disabled_at = now() where id = $1`, anna.ID)
	kept("blocked, and nobody else is there")
	again()
	s.Exec(`update channels set connected_by = null, token = null where id = $1`, c.ID)

	var out struct {
		OK      bool
		Problem string
	}
	if b.JSON("POST", path+"/test", nil, &out); out.OK || out.Problem != "login_expired" {
		t.Errorf("a mailbox without a login: %+v", out)
	}
}
