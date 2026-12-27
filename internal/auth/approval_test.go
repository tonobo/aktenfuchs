package auth_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/auth"
	"aktenfuchs/internal/channels/feed"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
)

func withIssuer(t *testing.T, change func(*config.Config)) (*apptest.Server, *issuer) {
	t.Helper()
	i := newIssuer(t)
	return apptest.New(t, apptest.Options{Events: true, Config: func(c *config.Config) {
		c.BaseURL, c.OIDCIssuer, c.OIDCClientID, c.OIDCGroupsClaim = "http://docs.example.org", i.URL, "aktenfuchs", "groups"
		c.OIDCScopes = []string{"openid"}
		if change != nil {
			change(c)
		}
	}}), i
}

func person(sub, name string, groups ...string) map[string]any {
	return map[string]any{"sub": sub, "email": name + "@example.org", "email_verified": true, "name": name, "groups": groups}
}

// access says whether somebody is in, waits or is blocked, and may use AI.
func access(s *apptest.Server, name string) string {
	return dbtest.Get[string](s.Env, `select case when disabled_at is null then 'in' when waiting_since is null then 'blocked' else 'waits' end
		|| case when ai_allowed then ' ai' else '' end from users where email = $1`, name+"@example.org")
}

func admin(s *apptest.Server) (dbtest.Person, *apptest.Client) {
	p := s.User("Admin")
	s.Exec(`update users set is_admin = true where id = $1`, p.ID)
	return p, s.As(p)
}

func TestNewAccountsWait(t *testing.T) {
	t.Parallel()
	s, i := withIssuer(t, nil)
	boss, c := admin(s)
	told := func() int {
		return dbtest.Get[int](s.Env, `select count(*) from jobs where kind = 'push.send' and tenant_id = $1 and payload->>'text' = 'account_waiting'`, boss.Tenant)
	}

	i.as(person("1", "ben"))
	loc, session := loginOIDC(t, s, "/inbox", nil)
	if loc != "/inbox" || session == nil || access(s, "ben") != "waits" {
		t.Fatalf("%q %v %s", loc, session, access(s, "ben"))
	}
	if st, code := s.WithCookie(session).JSON("GET", "/me", nil, nil); st != 403 || code != "approval_pending" {
		t.Errorf("me: %d %s", st, code)
	}
	w := apptest.Get[model.Waiting](s.WithCookie(session), "/auth/waiting")
	if !w.Waiting || w.Name != "ben" || w.ByGroup || !slices.Equal(w.Admins, []string{"Admin"}) {
		t.Errorf("waiting: %+v", w)
	}

	// The admin sees it, and gets one message. Others learn nothing.
	users := apptest.Get[model.Page[model.AdminUser]](c, "/admin/users").Items
	ben := users[slices.IndexFunc(users, func(u model.AdminUser) bool { return u.Name == "ben" })]
	if ben.WaitingSince == nil || !ben.Disabled || ben.ByGroup {
		t.Errorf("ben = %+v", ben)
	}
	if n := apptest.Get[model.Me](c, "/me").WaitingAccounts; n != 1 || told() != 1 {
		t.Errorf("the admin sees %d and gets %d messages", n, told())
	}
	if n := apptest.Get[model.Me](s.As(s.User("Anna")), "/me").WaitingAccounts; n != 0 {
		t.Errorf("Anna sees %d", n)
	}

	// Refusing, undoing it, waiting again: no second message.
	change := func(body map[string]any) (u model.AdminUser) {
		t.Helper()
		if st, code := c.JSON("PATCH", "/admin/users/"+string(ben.ID), body, &u); st != 200 {
			t.Fatalf("%v: %d %s", body, st, code)
		}
		return u
	}
	if u := change(map[string]any{"disabled": true}); u.WaitingSince != nil || !u.Disabled {
		t.Errorf("refused: %+v", u)
	}
	if st, _ := s.WithCookie(session).JSON("GET", "/auth/waiting", nil, nil); st != 401 {
		t.Errorf("a refused session: %d", st)
	}
	if loc, _ := loginOIDC(t, s, "/", nil); loc != "/login?error=not_allowed" {
		t.Errorf("refused: %q", loc)
	}
	change(map[string]any{"waiting": true})
	if _, session = loginOIDC(t, s, "/", nil); session == nil || access(s, "ben") != "waits" || told() != 1 {
		t.Fatalf("waits again: %v %s, %d messages", session, access(s, "ben"), told())
	}

	// Let in, with the permission in the same step. The session goes on.
	if u := change(map[string]any{"disabled": false, "aiAllowed": true}); u.WaitingSince != nil || u.Disabled || access(s, "ben") != "in ai" {
		t.Errorf("approved: %+v %s", u, access(s, "ben"))
	}
	if apptest.Get[model.Waiting](s.WithCookie(session), "/auth/waiting").Waiting || get(t, s, session) != 200 {
		t.Error("approved, but still outside")
	}

	// Taken back: sessions, tokens and an open stream end at once.
	token, hash := auth.NewToken()
	s.Exec(`insert into api_tokens (user_id, name, token_hash) values ($1, 'x', $2)`, ben.ID, hash)
	r := httptest.NewRequest("POST", "/mcp", nil)
	r.Header.Set("Authorization", "Bearer "+token)
	if _, err := s.App.Auth.TokenActor(r); err != nil {
		t.Fatal(err)
	}
	stream := s.WithCookie(session).Request("GET", "/events", nil, nil)
	ended := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, stream.Body)
		close(ended)
	}()
	change(map[string]any{"disabled": true})
	if st := get(t, s, session); st != 401 {
		t.Errorf("taken back: %d", st)
	}
	if _, err := s.App.Auth.TokenActor(r); err == nil {
		t.Error("the token still works")
	}
	select {
	case <-ended:
	case <-time.After(8 * time.Second): // without the event it takes 15
		t.Error("the stream goes on")
	}
	_ = stream.Body.Close()

	// People may start at once if the admins want that.
	var a model.AccessSettings
	if st, _ := c.JSON("PATCH", "/admin/access", map[string]string{"newAccounts": "start"}, &a); st != 200 || a.NewAccounts != "start" {
		t.Errorf("setting: %d %+v", st, a)
	}
	if st, _ := c.JSON("PATCH", "/admin/access", map[string]string{"newAccounts": "x"}, nil); st != 422 {
		t.Errorf("setting: %d", st)
	}
	i.as(person("2", "cleo"))
	if _, session := loginOIDC(t, s, "/", nil); access(s, "cleo") != "in" || get(t, s, session) != 200 || told() != 1 {
		t.Errorf("cleo %s, %d messages", access(s, "cleo"), told())
	}
}

func TestInvitedAddressDoesNotWait(t *testing.T) {
	t.Parallel()
	for name, group := range map[string]string{"by hand": "", "with a group": "friends"} {
		s, i := withIssuer(t, func(c *config.Config) { c.OIDCApprovedGroup = group })
		_, c := admin(s)
		if st, code := c.JSON("POST", "/admin/users", map[string]any{"name": "Ben", "email": "ben@example.org"}, nil); st != 201 {
			t.Fatal(st, code)
		}
		i.as(person("1", "ben"))
		if _, session := loginOIDC(t, s, "/", nil); session == nil || get(t, s, session) != 200 {
			t.Errorf("%s: the invited person waits", name)
		}
	}
}

func TestGroupsDecideAtEachLogin(t *testing.T) {
	t.Parallel()
	s, i := withIssuer(t, func(c *config.Config) {
		c.OIDCApprovedGroup, c.OIDCAIGroup, c.OIDCAdminGroup = "friends", "ai", "admins"
	})
	i.as(person("0", "root", "admins"))
	_, root := loginOIDC(t, s, "/", nil)
	if get(t, s, root) != 200 {
		t.Fatal("an admin outside the group waits")
	}
	c := s.WithCookie(root)
	step := func(want string, groups ...string) *http.Cookie {
		t.Helper()
		i.as(person("1", "ben", groups...))
		_, session := loginOIDC(t, s, "/", nil)
		if got := access(s, "ben"); got != want {
			t.Errorf("groups %v: %s, want %s", groups, got, want)
		}
		return session
	}
	session := step("in ai", "friends", "ai")
	if n := dbtest.Get[int](s.Env, `select count(*) from jobs where payload->>'text' = 'account_waiting'`); n != 0 {
		t.Error("a message about somebody in the group")
	}
	step("in", "friends")
	waiting := step("waits ai", "ai")
	if st := get(t, s, session); st != 401 {
		t.Errorf("the older session: %d", st)
	}
	if w := apptest.Get[model.Waiting](s.WithCookie(waiting), "/auth/waiting"); !w.Waiting || !w.ByGroup {
		t.Errorf("%+v", w)
	}

	// The page cannot change what the group decides, except for blocking.
	id := dbtest.Get[model.ID](s.Env, `select id from users where email = 'ben@example.org'`)
	try := func(want int, body map[string]any) {
		t.Helper()
		if st, code := c.JSON("PATCH", "/admin/users/"+string(id), body, nil); st != want {
			t.Errorf("%v: %d %s, want %d", body, st, code, want)
		}
	}
	try(409, map[string]any{"disabled": false})
	try(409, map[string]any{"aiAllowed": true})
	if st, _ := c.JSON("PATCH", "/admin/access", map[string]string{"newAccounts": "start"}, nil); st != 409 {
		t.Errorf("setting: %d", st)
	}
	step("in", "friends")
	try(200, map[string]any{"disabled": true})
	if step("blocked", "friends") != nil {
		t.Error("the group lets a blocked person in")
	}
	try(200, map[string]any{"disabled": false})
	if got := access(s, "ben"); got != "waits" {
		t.Errorf("no longer blocked: %s, but the group has to decide", got)
	}
	step("in", "friends")

	// A former admin is treated like everybody else, once there is another one.
	admin(s)
	i.as(person("0", "root"))
	if _, session := loginOIDC(t, s, "/", nil); get(t, s, session) != 403 {
		t.Error("a former admin outside the group is in")
	}
}

func TestFirstAdminWithoutPassword(t *testing.T) {
	t.Parallel()
	s, i := withIssuer(t, func(c *config.Config) { c.AdminEmail = "root@example.org" })
	i.as(person("1", "root"))
	for range 2 {
		if _, session := loginOIDC(t, s, "/", nil); get(t, s, session) != 200 || access(s, "root") != "in ai" {
			t.Fatalf("the configured admin: %s", access(s, "root"))
		}
	}
	isAdmin := func() bool {
		return dbtest.Get[bool](s.Env, `select is_admin from users where email = 'root@example.org'`)
	}
	if !isAdmin() {
		t.Error("no admin")
	}
	// Once there is another one, the address is nothing special.
	other, _ := admin(s)
	s.Exec(`update users set is_admin = false where id <> $1`, other.ID)
	loginOIDC(t, s, "/", nil)
	if isAdmin() {
		t.Error("admin again")
	}
}

// The password of somebody who lost the approval leads to the same page.
func TestLocalLoginWaits(t *testing.T) {
	t.Parallel()
	s := apptest.New(t, apptest.Options{})
	createUser(t, s, auth.NewUser{Name: "Anna", Email: "anna@example.org", Password: password})
	s.Exec(`update users set disabled_at = now(), waiting_since = now()`)
	resp := login(t, s.Anonymous(), "anna@example.org", password)
	_ = resp.Body.Close()
	if resp.StatusCode != 403 || len(resp.Cookies()) != 2 {
		t.Fatalf("%d %v", resp.StatusCode, resp.Cookies())
	}
	if !apptest.Get[model.Waiting](s.WithCookie(resp.Cookies()[0]), "/auth/waiting").Waiting {
		t.Error("does not wait")
	}
}

// The version before this runs for a while beside the new schema. These are its
// statements.
func TestOlderVersionLetsNobodyIn(t *testing.T) {
	t.Parallel()
	s := apptest.New(t, apptest.Options{})
	const insert = `insert into users (id, name, email, locale, is_admin) values ($1, $2, $3, 'de', $4)`
	const change = `update users set name = coalesce($2::text, name), is_admin = coalesce($3::boolean, is_admin),
		disabled_at = case when $4::boolean then coalesce(disabled_at, now()) when not $4::boolean then null else disabled_at end where id = $1`
	in := func(id model.ID) bool {
		return dbtest.Get[int](s.Env, `select count(*) from users where id = $1 and disabled_at is null`, id) == 1
	}
	ben, root := model.NewID(), model.NewID()
	s.Exec(insert, ben, "Ben", "ben@example.org", false)
	s.Exec(insert, root, "Root", "root@example.org", true)
	if in(ben) || !in(root) {
		t.Errorf("ben %v, admin %v", in(ben), in(root))
	}
	s.Exec(change, ben, nil, nil, false)
	if got := access(s, "ben"); got != "in" {
		t.Errorf("switched on by the older version: %s", got)
	}
	cleo := s.Waiting("Cleo")
	s.Exec(change, cleo.ID, nil, true, nil)
	if !in(cleo.ID) {
		t.Error("an admin waits")
	}
}

// Mail addresses, mailboxes, scanners and folders rest while nobody who may use
// aktenfuchs answers for them.
func TestChannelsOfWaitingPeopleRest(t *testing.T) {
	t.Parallel()
	s := apptest.New(t, apptest.Options{})
	ben, anna := s.User("Ben"), s.User("Anna")
	shop := s.Tenant("business", "Laden")
	s.Member(shop, ben.ID, "admin", "active")
	const his, shops = "ben-abc234@in.example.org", "laden-abc234@in.example.org"
	for address, tenant := range map[string]model.ID{his: ben.Tenant, shops: shop} {
		s.Exec(`insert into channels (tenant_id, kind, name, address) values ($1, 'smtp', 'Mail', $2)`, tenant, address)
	}
	reaches := func(address string) bool {
		_, err := feed.ByAddress(t.Context(), s.App, address)
		return err == nil
	}
	if !reaches(his) || !reaches(shops) {
		t.Fatal("mail does not arrive")
	}
	s.Exec(`update users set disabled_at = now(), waiting_since = now() where id = $1`, ben.ID)
	if reaches(his) || reaches(shops) {
		t.Error("mail for somebody without approval arrives")
	}
	s.Member(shop, anna.ID, "viewer", "active")
	if !reaches(shops) {
		t.Error("the mail of the others does not arrive")
	}
}
