package auth_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/auth"
	"aktenfuchs/internal/channels/feed"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
)

// limits says what somebody has a limit for, and in how many days it ends.
func limits(s *apptest.Server, name string) string {
	return dbtest.Get[string](s.Env, `select concat_ws(' ', 'access ' || round(extract(epoch from access_until - now()) / 86400)::int,
		'ai ' || round(extract(epoch from ai_until - now()) / 86400)::int) from users where email = $1`, name+"@example.org")
}

func TestWhatAGroupGivesNeedsARecentLogin(t *testing.T) {
	t.Parallel()
	s, i := withIssuer(t, func(c *config.Config) { c.OIDCApprovedGroup, c.OIDCAIGroup = "friends", "ai" })
	login := func() *http.Cookie {
		i.as(person("1", "ben", "friends", "ai"))
		_, session := loginOIDC(t, s, "/", nil)
		return session
	}
	session := login()
	if got := limits(s, "ben"); got != "access 30 ai 30" {
		t.Fatal(got)
	}
	id := dbtest.Get[model.ID](s.Env, `select id from users where email = 'ben@example.org'`)
	tenant := dbtest.Get[model.ID](s.Env, `select id from tenants where user_id = $1`, id)
	token, hash := auth.NewToken()
	s.Exec(`insert into api_tokens (user_id, name, token_hash) values ($1, 'x', $2)`, id, hash)
	s.Exec(`insert into calendar_tokens (user_id, token_hash, secret) values ($1, $2, '')`, id, hash)
	const address = "ben-abc234@in.example.org"
	s.Exec(`insert into channels (tenant_id, kind, name, address) values ($1, 'smtp', 'Mail', $2)`, tenant, address)
	s.Exec(`insert into webhooks (tenant_id, url, secret, created_by) values ($1, 'https://example.org', 'x', $2)`, tenant, id)
	state := func() string {
		var out []string
		r, _ := http.NewRequest("GET", "/", nil)
		r.Header.Set("Authorization", "Bearer "+token)
		_, err := s.App.Auth.TokenActor(r)
		out = append(out, "token:"+errCode(err))
		_, err = s.App.Auth.CalendarActor(t.Context(), token)
		out = append(out, "calendar:"+errCode(err))
		_, err = feed.ByAddress(t.Context(), s.App, address)
		out = append(out, "mail:"+errCode(err))
		if !dbtest.Get[bool](s.Env, `select allowed from app_ai_state($1)`, id) {
			out = append(out, "no ai")
		}
		if !dbtest.Get[bool](s.Env, `select enabled from webhooks`) {
			out = append(out, "webhook off")
		}
		return strings.Join(out, " ")
	}
	const fine, rests = "token:ok calendar:ok mail:ok", "token:sign_in_again calendar:unknown mail:ok no ai"
	if got := state(); got != fine {
		t.Fatal(got)
	}
	me := apptest.Get[model.Me](s.WithCookie(session), "/me")
	if me.SignIn == nil || me.SignIn.Soon || !me.SignIn.Access {
		t.Errorf("me: %+v", me.SignIn)
	}
	s.Exec(`update users set access_until = now() + interval '6 days', ai_until = now() + interval '6 days' where id = $1`, id)
	if me := apptest.Get[model.Me](s.WithCookie(session), "/me"); !me.SignIn.Soon || time.Until(me.SignIn.By) > 6*24*time.Hour {
		t.Errorf("me: %+v", me.SignIn)
	}

	// Too long ago. Mail still arrives, and nothing is switched off for good.
	s.Exec(`update users set access_until = now(), ai_until = now() where id = $1`, id)
	if got := state(); got != rests {
		t.Errorf("rests: %s", got)
	}
	if st, code := s.WithCookie(session).JSON("GET", "/me", nil, nil); st != 401 || code != "unauthorized" {
		t.Errorf("the session: %d %s, but it has to lead to the login", st, code)
	}
	if err := s.App.Auth.Cleanup(t.Context()); err != nil { // what runs all the time does not help
		t.Fatal(err)
	}
	if got := state(); got != rests {
		t.Errorf("still rests: %s", got)
	}
	session = login()
	if got := state() + " " + limits(s, "ben"); got != fine+" access 30 ai 30" || get(t, s, session) != 200 {
		t.Errorf("after the login: %s", got)
	}

	// Whoever has left the group is out with the login, whatever the time says.
	s.Exec(`update users set access_until = now() where id = $1`, id)
	i.as(person("1", "ben"))
	loginOIDC(t, s, "/", nil)
	if got := access(s, "ben"); got != "waits" {
		t.Error(got)
	}
}

// A password does not say whether somebody is still in the group.
func TestAPasswordIsNoRecentLogin(t *testing.T) {
	t.Parallel()
	s, i := withIssuer(t, func(c *config.Config) { c.OIDCApprovedGroup, c.OIDCAdminGroup = "friends", "admins" })
	i.as(person("0", "root", "admins"))
	_, root := loginOIDC(t, s, "/", nil)
	i.as(person("1", "ben", "friends"))
	loginOIDC(t, s, "/", nil)
	id := dbtest.Get[string](s.Env, `select id::text from users where email = 'ben@example.org'`)
	if st, code := s.WithCookie(root).JSON("PATCH", "/admin/users/"+id, map[string]string{"password": "long enough 1"}, nil); st != 200 {
		t.Fatal(st, code)
	}
	in := map[string]string{"email": "ben@example.org", "password": "long enough 1"}
	if st, code := s.Anonymous().JSON("POST", "/auth/local", in, nil); st != 200 {
		t.Fatal(st, code)
	}
	s.Exec(`update users set access_until = now() where email = 'ben@example.org'`)
	before := dbtest.Get[int](s.Env, `select count(*) from sessions`)
	if st, code := s.Anonymous().JSON("POST", "/auth/local", in, nil); st != 401 || code != "sign_in_again" {
		t.Errorf("%d %s", st, code)
	}
	if n := dbtest.Get[int](s.Env, `select count(*) from sessions`); n != before {
		t.Error("it began a session")
	}
}

func errCode(err error) string {
	switch {
	case err == nil:
		return "ok"
	case strings.HasPrefix(err.Error(), "sign_in_again"):
		return "sign_in_again"
	}
	return "unknown"
}

func TestWhoNeedsNoRecentLogin(t *testing.T) {
	t.Parallel()
	s, i := withIssuer(t, func(c *config.Config) {
		c.OIDCApprovedGroup, c.OIDCAIGroup, c.OIDCAdminGroup = "friends", "ai", "admins"
	})
	cleanup := func() {
		t.Helper()
		if err := s.App.Auth.Cleanup(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	want := func(name, want string) {
		t.Helper()
		if got := limits(s, name); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
	i.as(person("0", "root", "admins"))
	_, root := loginOIDC(t, s, "/", nil)
	for _, name := range []string{"invited", "password"} {
		if st, code := s.WithCookie(root).JSON("POST", "/admin/users", map[string]string{"name": name, "email": name + "@example.org", "password": "long enough 1"}, nil); st != 201 {
			t.Fatal(st, code)
		}
	}
	i.as(person("2", "invited", "ai"))
	loginOIDC(t, s, "/", nil)
	i.as(person("3", "ben", "friends"))
	loginOIDC(t, s, "/", nil)
	cleanup()
	want("root", "")
	want("password", "")
	want("invited", "ai 30") // let in by hand, but the group gives the AI
	want("ben", "access 30") // without AI there is nothing to confirm for it
	i.as(person("3", "ben", "friends", "ai"))
	loginOIDC(t, s, "/", nil)
	want("ben", "access 30 ai 30")
	i.as(person("4", "carl", "friends"))
	_, carl := loginOIDC(t, s, "/", nil)

	// Accounts from before begin their time with the first look, and one that is
	// longer than the setting is cut.
	s.Exec(`update users set access_until = null, ai_until = now() + interval '90 days' where email = 'ben@example.org'`)
	cleanup()
	want("ben", "access 30 ai 30")
	// Admins are never kept out, even before somebody has cleaned up.
	s.Exec(`update users set access_until = now(), ai_until = now() where email = 'root@example.org'`)
	if get(t, s, root) != 200 {
		t.Error("the admin is out")
	}
	// Without the groups the limits end.
	s.App.Config.OIDCApprovedGroup = ""
	cleanup()
	want("ben", "ai 30")
	want("carl", "")
	if me := apptest.Get[model.Me](s.WithCookie(carl), "/me"); me.SignIn != nil {
		t.Errorf("Carl has no AI and is asked to sign in for it: %+v", me.SignIn)
	}
	s.App.Config.OIDCAIGroup = ""
	cleanup()
	want("ben", "")
	want("invited", "")
}
