package auth_test

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/auth"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
)

const password = "correct horse"

func createUser(t *testing.T, s *apptest.Server, n auth.NewUser) (user, tenant model.ID) {
	t.Helper()
	user, tenant, err := s.App.Auth.CreateUser(t.Context(), n)
	if err != nil {
		t.Fatal(err)
	}
	return user, tenant
}

func login(t *testing.T, c *apptest.Client, email, pw string) *http.Response {
	t.Helper()
	b, err := json.Marshal(map[string]string{"email": email, "password": pw})
	if err != nil {
		t.Fatal(err)
	}
	return c.Request("POST", "/auth/local", strings.NewReader(string(b)), nil)
}

// get returns the status of GET /me with the cookie.
func get(t *testing.T, s *apptest.Server, cookie *http.Cookie) int {
	t.Helper()
	resp := s.Anonymous().Request("GET", "/me", nil, http.Header{"Cookie": {cookie.Name + "=" + cookie.Value}})
	_ = resp.Body.Close()
	return resp.StatusCode
}

func TestLoginAndLogout(t *testing.T) {
	t.Parallel()
	s := apptest.New(t, apptest.Options{Config: func(c *config.Config) { c.BaseURL = "https://docs.example.org" }})
	_, tenant := createUser(t, s, auth.NewUser{Name: "Anna", Email: "Anna@example.org", Password: password})

	resp := login(t, s.Anonymous(), " ANNA@example.org ", password)
	defer func() { _ = resp.Body.Close() }()
	var me model.Me
	if err := json.NewDecoder(resp.Body).Decode(&me); err != nil || resp.StatusCode != 200 {
		t.Fatalf("status %d, err %v", resp.StatusCode, err)
	}
	if me.User.Email != "anna@example.org" || me.User.PersonalTenantID != tenant || len(me.Tenants) != 1 || *me.Tenants[0].Role != model.RoleAdmin {
		t.Errorf("me = %+v", me)
	}
	cookie := resp.Cookies()[0]
	if cookie.Name != "af_session" || !cookie.HttpOnly || !cookie.Secure || cookie.SameSite != http.SameSiteLaxMode {
		t.Errorf("cookie = %v", cookie)
	}
	if n := dbtest.Get[int](s.Env, `select count(*) from sessions where token_hash = $1`, cookie.Value); n != 0 {
		t.Error("the token itself is in the database")
	}
	if code := get(t, s, cookie); code != 200 {
		t.Fatalf("with session: %d", code)
	}
	out := s.Anonymous().Request("POST", "/auth/logout", nil, http.Header{"Cookie": {cookie.Name + "=" + cookie.Value}})
	_ = out.Body.Close()
	if out.StatusCode != 204 || len(out.Cookies()) != 1 || out.Cookies()[0].MaxAge >= 0 {
		t.Errorf("logout: %d %v", out.StatusCode, out.Cookies())
	}
	if code := get(t, s, cookie); code != 401 {
		t.Errorf("after logout: %d", code)
	}
}

func TestExpiredSessionAndDisabledUser(t *testing.T) {
	t.Parallel()
	s := apptest.New(t, apptest.Options{Config: func(c *config.Config) { c.SessionMax = 24 * time.Hour }})
	anna, ben := s.User("Anna"), s.User("Ben")
	ca, cb := s.As(anna), s.As(ben)
	if st, _ := ca.JSON("GET", "/me", nil, nil); st != 200 {
		t.Fatal(st)
	}
	s.Exec(`update sessions set expires_at = now() - interval '1 second' where user_id = $1`, anna.ID)
	if st, code := ca.JSON("GET", "/me", nil, nil); st != 401 || code != "unauthorized" {
		t.Errorf("expired: %d %s", st, code)
	}
	// Use extends the session, at most once an hour.
	s.Exec(`update sessions set last_seen_at = now() - interval '2 hours', expires_at = now() + interval '1 minute' where user_id = $1`, ben.ID)
	if st, _ := cb.JSON("GET", "/me", nil, nil); st != 200 {
		t.Fatal(st)
	}
	if !dbtest.Get[bool](s.Env, `select expires_at > now() + interval '50 minutes' from sessions where user_id = $1`, ben.ID) {
		t.Error("the session was not extended")
	}
	// But never beyond the absolute end.
	s.Exec(`update sessions set last_seen_at = now() - interval '2 hours', created_at = now() - interval '23 hours 50 minutes' where user_id = $1`, ben.ID)
	if st, _ := cb.JSON("GET", "/me", nil, nil); st != 200 {
		t.Fatal(st)
	}
	if !dbtest.Get[bool](s.Env, `select expires_at < now() + interval '11 minutes' from sessions where user_id = $1`, ben.ID) {
		t.Error("the session outlives SESSION_MAX")
	}
	s.Exec(`update users set disabled_at = now() where id = $1`, ben.ID)
	if st, _ := cb.JSON("GET", "/me", nil, nil); st != 401 {
		t.Errorf("disabled: %d", st)
	}
}

func TestWrongPasswordsAreLimited(t *testing.T) {
	t.Parallel()
	s := apptest.New(t, apptest.Options{})
	createUser(t, s, auth.NewUser{Name: "Anna", Email: "anna@example.org", Password: password})
	createUser(t, s, auth.NewUser{Name: "Ben", Email: "ben@example.org", Password: password})
	c := s.Anonymous()
	status := func(email, pw string) int {
		resp := login(t, c, email, pw)
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	for i := range 5 {
		if st := status("anna@example.org", "wrong"); st != 401 {
			t.Fatalf("attempt %d: %d", i, st)
		}
	}
	if st := status("anna@example.org", password); st != 429 {
		t.Errorf("sixth attempt: %d", st)
	}
	if st := status("ben@example.org", password); st != 200 {
		t.Errorf("another user: %d", st)
	}
	s.Exec(`update login_attempts set attempted_at = now() - interval '16 minutes'`)
	if st := status("anna@example.org", password); st != 200 {
		t.Errorf("after the pause: %d", st)
	}
	if st := status("nobody@example.org", password); st != 401 {
		t.Errorf("unknown user: %d", st)
	}
}

func TestCreateUserForChildTenant(t *testing.T) {
	t.Parallel()
	s := apptest.New(t, apptest.Options{})
	anna := s.User("Anna")
	child := s.Tenant("person", "Carl")
	s.Member(child, anna.ID, "admin", "active")
	s.Member(child, s.User("Ben").ID, "admin", "pending")
	carl, tenant := createUser(t, s, auth.NewUser{Name: "Carl", Email: "carl@example.org", Tenant: child})
	if tenant != child {
		t.Errorf("tenant %s, want %s", tenant, child)
	}
	for _, u := range []model.ID{carl, anna.ID} { // managers from before stay
		if a, err := s.DB.Actor(t.Context(), u); err != nil || !a.CanAdmin(child) {
			t.Errorf("%s: %+v %v", u, a, err)
		}
	}
	if n := dbtest.Get[int](s.Env, `select count(*) from memberships where tenant_id = $1 and state = 'pending'`, child); n != 0 {
		t.Error("an invitation survived the login")
	}
	for _, n := range []auth.NewUser{
		{Name: "X", Email: "x@example.org", Tenant: child}, // has a login now
		{Name: "", Email: "x@example.org"},
		{Name: "X", Email: "no address"},
		{Name: "X", Email: "x@example.org", Password: "short"},
	} {
		if _, _, err := s.App.Auth.CreateUser(t.Context(), n); httpx.FromError(err).Code != "unprocessable" {
			t.Errorf("%+v: %v", n, err)
		}
	}
	if _, _, err := s.App.Auth.CreateUser(t.Context(), auth.NewUser{Name: "Carl", Email: "carl@example.org"}); httpx.FromError(err).Code != "conflict" {
		t.Errorf("same email: %v", err)
	}
}

func TestCreateTenantWithoutUser(t *testing.T) {
	t.Parallel()
	s := apptest.New(t, apptest.Options{})
	anna := s.User("Anna")
	shop, err := s.App.Auth.CreateTenant(t.Context(), auth.NewTenant{Kind: "business", Name: "Laden", Invite: []model.ID{anna.ID, anna.ID}})
	if err != nil {
		t.Fatal(err)
	}
	if got := dbtest.Get[string](s.Env, `select concat_ws(' ', m.role, m.state, m.source, (select count(*) > 1 from categories where tenant_id = $1))
		from memberships m where tenant_id = $1`, shop); got != "admin pending import t" {
		t.Errorf("tenant = %s", got)
	}
	s.Exec(`update memberships set state = 'active' where tenant_id = $1`, shop)
	if a, err := s.DB.Actor(t.Context(), anna.ID); err != nil || !a.CanAdmin(shop) {
		t.Errorf("after accepting: %+v %v", a, err)
	}
	if _, err := s.App.Auth.CreateTenant(t.Context(), auth.NewTenant{Kind: "business"}); httpx.FromError(err).Code != "unprocessable" {
		t.Errorf("without a name: %v", err)
	}
}

func TestEnsureAdminOnlyOnce(t *testing.T) {
	t.Parallel()
	s := apptest.New(t, apptest.Options{Config: func(c *config.Config) { c.AdminEmail, c.AdminPassword = "root@example.org", password }})
	for range 2 {
		if err := s.App.Auth.EnsureAdmin(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if n := dbtest.Get[int](s.Env, `select count(*) from users where is_admin`); n != 1 {
		t.Errorf("%d admins", n)
	}
	id := dbtest.Get[model.ID](s.Env, `select id from users`)
	off := false
	if err := s.App.Auth.ChangeUser(t.Context(), id, auth.UserChange{IsAdmin: &off}); httpx.FromError(err).Code != "conflict" {
		t.Errorf("the last admin went away: %v", err)
	}
}

func TestTokens(t *testing.T) {
	t.Parallel()
	s := apptest.New(t, apptest.Options{})
	anna := s.User("Anna")
	token, hash := auth.NewToken()
	s.Exec(`insert into api_tokens (user_id, name, token_hash) values ($1, 'agent', $2)`, anna.ID, hash)
	s.Exec(`insert into calendar_tokens (user_id, token_hash, secret) values ($1, $2, '')`, anna.ID, hash)
	r := httptest.NewRequest("POST", "/mcp", nil)
	r.Header.Set("Authorization", "Bearer "+token)
	if a, err := s.App.Auth.TokenActor(r); err != nil || a.UserID != anna.ID || !a.CanRead(anna.Tenant) {
		t.Errorf("actor %+v, err %v", a, err)
	}
	if a, err := s.App.Auth.CalendarActor(t.Context(), token); err != nil || a.UserID != anna.ID {
		t.Errorf("calendar actor %+v, err %v", a, err)
	}
	s.Exec(`update api_tokens set expires_at = now()`)
	if _, err := s.App.Auth.TokenActor(r); httpx.FromError(err).Code != "unauthorized" {
		t.Errorf("expired token: %v", err)
	}
}

func TestClientIP(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		proxies      int
		header, want string
	}{
		{0, "1.1.1.1", "192.0.2.1"},
		{1, "6.6.6.6, 1.1.1.1", "1.1.1.1"},
		{2, "6.6.6.6, 1.1.1.1, 10.0.0.1", "1.1.1.1"},
		{2, "1.1.1.1", "192.0.2.1"},
		{1, "nonsense", "192.0.2.1"},
	} {
		a := auth.New(nil, &config.Config{TrustedProxies: tc.proxies}, slog.New(slog.DiscardHandler), nil)
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set("X-Forwarded-For", tc.header)
		if got := a.ClientIP(r); got != tc.want {
			t.Errorf("%d proxies, %q: %s, want %s", tc.proxies, tc.header, got, tc.want)
		}
	}
}

func TestRightPasswordsDoNotUseUpTheAddress(t *testing.T) {
	t.Parallel()
	s := apptest.New(t, apptest.Options{})
	createUser(t, s, auth.NewUser{Name: "Anna", Email: "anna@example.org", Password: password})
	for i := range 35 { // more than one address may fail
		resp := login(t, s.Anonymous(), "anna@example.org", password)
		_ = resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("login %d: %d", i, resp.StatusCode)
		}
	}
}
