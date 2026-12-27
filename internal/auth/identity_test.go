package auth_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/auth"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
)

func idOf(s *apptest.Server, email string) model.ID {
	return dbtest.Get[model.ID](s.Env, `select id from users where email = $1`, email)
}

// Somebody else at the sign-on service who has got the address of an account
// must not get the account.
func TestAnotherLoginDoesNotGetTheAccount(t *testing.T) {
	t.Parallel()
	s, i := withIssuer(t, nil)
	s.Exec(`update access_settings set new_accounts = 'start'`)
	i.as(person("1", "anna"))
	loginOIDC(t, s, "/", nil)
	anna := idOf(s, "anna@example.org")
	i.as(person("666", "anna"))
	if loc, session := loginOIDC(t, s, "/", nil); loc != "/login?error=email_taken" || session != nil {
		t.Fatalf("another subject with Anna's address: %q, session %v", loc, session != nil)
	}
	if n := dbtest.Get[int](s.Env, `select count(*) from user_identities`); n != 1 {
		t.Errorf("%d logins", n)
	}

	// The address follows the sign-on service, so a given up one is free.
	moved := map[string]any{"sub": "1", "email": "anna.new@example.org", "email_verified": true, "name": "anna"}
	i.as(moved)
	if _, session := loginOIDC(t, s, "/", nil); session == nil || idOf(s, "anna.new@example.org") != anna {
		t.Fatal("the address does not follow")
	}
	i.as(person("2", "anna"))
	if _, session := loginOIDC(t, s, "/", nil); session == nil || idOf(s, "anna@example.org") == anna {
		t.Error("the new owner of the address needs an account of their own")
	}
	// Unless somebody has it here: then the login goes on with the old one.
	moved["email"] = "anna@example.org"
	if _, session := loginOIDC(t, s, "/", nil); session == nil || idOf(s, "anna.new@example.org") != anna {
		t.Error("an address that is taken stops the login, or was changed")
	}
	moved["email"], moved["email_verified"] = "free@example.org", false
	if _, session := loginOIDC(t, s, "/", nil); session == nil || idOf(s, "anna.new@example.org") != anna {
		t.Error("an address that is not verified was taken over")
	}
}

// EnsureAdmin looks for this address at every start.
func TestTheFirstAdminKeepsTheAddress(t *testing.T) {
	t.Parallel()
	s, i := withIssuer(t, func(c *config.Config) { c.AdminEmail, c.AdminPassword = "root@example.org", "correct horse battery" })
	if err := s.App.Auth.EnsureAdmin(t.Context()); err != nil {
		t.Fatal(err)
	}
	i.as(person("1", "root"))
	loginOIDC(t, s, "/", nil)
	i.as(person("1", "boss"))
	if _, session := loginOIDC(t, s, "/", nil); session == nil {
		t.Fatal("refused")
	}
	if err := s.App.Auth.EnsureAdmin(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := dbtest.Get[int](s.Env, `select count(*) from users`); n != 1 {
		t.Errorf("%d accounts", n)
	}
}

// Who has two logins since before the rule keeps both, and a sign-on service
// that was set up anew can be let in.
func TestLinkedPeopleStayIn(t *testing.T) {
	t.Parallel()
	s, i := withIssuer(t, nil)
	s.Exec(`update access_settings set new_accounts = 'start'`)
	login := func(sub, name string) bool {
		t.Helper()
		i.as(person(sub, name))
		_, session := loginOIDC(t, s, "/", nil)
		return session != nil
	}
	login("1", "anna")
	login("2", "ben")
	s.Exec(`insert into user_identities (issuer, subject, user_id, further) values ($1, '1b', $2, true)`, i.URL, idOf(s, "anna@example.org"))
	if !login("1", "anna") || !login("1b", "anna") {
		t.Error("an old login does not work any more")
	}
	if login("9", "anna") {
		t.Error("a new one does")
	}
	if n, err := s.App.Auth.Relink(t.Context(), " Anna@example.org"); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if login("8", "ben") {
		t.Error("Ben was not meant")
	}
	if first, again := login("9", "anna"), login("9", "anna"); !first || !again || login("10", "anna") {
		t.Error("relink lets in the next login, and only that")
	}
	if n, err := s.App.Auth.Relink(t.Context(), ""); err != nil || n != 2 || !login("8", "ben") {
		t.Errorf("all: %d %v", n, err)
	}
}

// Who has left the group that may log in is out at the next try, with
// everything that never logs in. Until then the time limit counts.
func TestLeavingTheAllowedGroup(t *testing.T) {
	t.Parallel()
	s, i := withIssuer(t, func(c *config.Config) { c.OIDCAllowedGroup, c.OIDCAdminGroup = "family", "admins" })
	s.Exec(`update access_settings set new_accounts = 'start'`)
	admin(s)
	in := func(groups ...string) *http.Cookie {
		i.as(person("1", "ben", groups...))
		_, session := loginOIDC(t, s, "/", nil)
		return session
	}
	session := in("family", "admins")
	ben := idOf(s, "ben@example.org")
	token, hash := auth.NewToken()
	s.Exec(`insert into api_tokens (user_id, name, token_hash) values ($1, 'agent', $2)`, ben, hash)
	s.Exec(`insert into calendar_tokens (user_id, token_hash, secret) values ($1, $2, '')`, ben, hash)
	works := func() string {
		r := httptest.NewRequest("POST", "/mcp", nil)
		r.Header.Set("Authorization", "Bearer "+token)
		_, bearer := s.App.Auth.TokenActor(r)
		_, calendar := s.App.Auth.CalendarActor(t.Context(), token)
		return errCode(bearer) + " " + errCode(calendar)
	}
	if got := works(); got != "ok ok" {
		t.Fatal(got)
	}
	if in() != nil {
		t.Fatal("let in without the group")
	}
	if got := works(); get(t, s, session) != 401 || got != "sign_in_again unknown" {
		t.Errorf("session %d, tokens %s", get(t, s, session), got)
	}
	if err := s.App.Auth.Cleanup(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := works(); got != "sign_in_again unknown" {
		t.Errorf("after the cleanup: %s", got)
	}
	session = in("family")
	if got := works() + " " + limits(s, "ben"); got != "ok ok access 30" || get(t, s, session) != 200 {
		t.Errorf("back in the group: %s", got)
	}
}

func TestTheLastAdminStays(t *testing.T) {
	t.Parallel()
	s, i := withIssuer(t, func(c *config.Config) { c.OIDCAdminGroup = "admins" })
	admin(s)
	admins := func() string {
		return dbtest.Get[string](s.Env, `select coalesce(string_agg(lower(name), ' ' order by lower(name)), '') from users where is_admin and disabled_at is null`)
	}
	i.as(person("1", "admin"))
	loginOIDC(t, s, "/", nil)
	if got := admins(); got != "admin" {
		t.Fatalf("admins: %q", got)
	}
	i.as(person("2", "root", "admins"))
	loginOIDC(t, s, "/", nil)
	i.as(person("1", "admin"))
	loginOIDC(t, s, "/", nil)
	if got := admins(); got != "root" {
		t.Errorf("admins: %q; the group decides again once there is another one", got)
	}
}

func TestGuessingDoesNotLockOut(t *testing.T) {
	t.Parallel()
	s, _ := withIssuer(t, func(c *config.Config) { c.LocalLogin = true })
	const password = "correct horse battery"
	if _, _, err := s.App.Auth.CreateUser(t.Context(), auth.NewUser{Name: "Anna", Email: "anna@example.org", Password: password}); err != nil {
		t.Fatal(err)
	}
	try := func(address, password string, cookies ...*http.Cookie) string {
		r := httptest.NewRequest("POST", "/api/v1/auth/local", nil)
		r.RemoteAddr = address
		for _, c := range cookies {
			r.AddCookie(c)
		}
		if _, err := s.App.Auth.LoginLocal(r, "Anna@example.org", password); err != nil {
			code, _, _ := strings.Cut(err.Error(), ":")
			return code
		}
		return "ok"
	}
	remember := func(email string) *http.Cookie {
		w := httptest.NewRecorder()
		if err := s.App.Auth.RememberBrowser(w, email); err != nil {
			t.Fatal(err)
		}
		return w.Result().Cookies()[0]
	}
	attack := func() {
		s.Exec(`insert into login_attempts (key) select 'mail:anna@example.org' from generate_series(1, 100)`)
	}
	attack()
	if got := try("203.0.113.7:1", password, remember("ben@example.org")); got != "rate_limited" {
		t.Errorf("a browser that Anna has not used: %s", got)
	}
	forged := remember("ben@example.org")
	forged.Name = remember("anna@example.org").Name
	if got := try("203.0.113.7:1", password, forged); got != "rate_limited" {
		t.Errorf("a cookie of somebody else: %s", got)
	}
	if got := try("203.0.113.7:1", password, remember("Anna@example.org ")); got != "ok" {
		t.Errorf("Anna's browser: %s", got)
	}
	// Guessing is limited there, too, and one network is one address.
	s.Exec(`delete from login_attempts`)
	known := remember("anna@example.org")
	for n := range 6 {
		want := "unauthorized"
		if n == 5 {
			want = "rate_limited"
		}
		if got := try("[2001:db8:1:2::"+string(rune('1'+n))+"]:1", "wrong password", known); got != want {
			t.Errorf("guess %d: %s", n, got)
		}
	}
	// The login itself sets the cookie.
	s.Exec(`delete from login_attempts`)
	resp := login(t, s.Anonymous(), "anna@example.org", password)
	_ = resp.Body.Close()
	found := false
	for _, c := range resp.Cookies() {
		found = found || c.Name == known.Name && c.HttpOnly && c.MaxAge > 0
	}
	if !found {
		t.Error("the browser is not remembered")
	}
}

// The time must not tell which addresses have an account.
func TestLongPasswordsAreRefusedAlike(t *testing.T) {
	t.Parallel()
	s, _ := withIssuer(t, func(c *config.Config) { c.LocalLogin = true })
	if _, _, err := s.App.Auth.CreateUser(t.Context(), auth.NewUser{Name: "Anna", Email: "anna@example.org", Password: "correct horse battery"}); err != nil {
		t.Fatal(err)
	}
	slow := auth.New(s.App.DB, s.App.Config, s.App.Log, s.App.Metrics, auth.WithIterations(200_000_000)) // a hash would take a minute
	for _, email := range []string{"anna@example.org", "nobody@example.org"} {
		r := httptest.NewRequest("POST", "/api/v1/auth/local", nil)
		start := time.Now()
		if _, err := slow.LoginLocal(r, email, strings.Repeat("x", 2000)); err == nil || !strings.HasPrefix(err.Error(), "unauthorized") {
			t.Errorf("%s: %v", email, err)
		}
		if took := time.Since(start); took > 5*time.Second {
			t.Errorf("%s: a hash was computed (%v)", email, took)
		}
	}
}
