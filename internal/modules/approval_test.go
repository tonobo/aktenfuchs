package modules_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/auth"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/modules"
)

// openRoutes are for everybody. A new public route must be added here, after a
// look at what it lets somebody do who has not been let in.
var openRoutes = map[string]string{
	"GET /api/v1/auth/config":                             "nothing personal",
	"GET /api/v1/auth/login":                              "signing in",
	"GET /api/v1/auth/callback":                           "signing in",
	"POST /api/v1/auth/local":                             "signing in",
	"POST /api/v1/auth/logout":                            "signing out",
	"GET /api/v1/auth/waiting":                            "the page of those who wait",
	"POST /share-target":                                  "only a redirect",
	"GET /calendar/{token}":                               "has a token of its own, tested below",
	"GET /api/v1/mailboxes/callback":                      "asks for the session itself, tested below",
	"GET /api/v1/mailboxes/client":                        "who this instance is, for mail servers",
	"GET /.well-known/oauth-protected-resource":           "nothing personal, the same for everybody",
	"OPTIONS /.well-known/oauth-protected-resource":       "nothing personal, the same for everybody",
	"GET /.well-known/oauth-protected-resource/mcp":       "nothing personal, the same for everybody",
	"OPTIONS /.well-known/oauth-protected-resource/mcp":   "nothing personal, the same for everybody",
	"GET /.well-known/oauth-authorization-server":         "nothing personal, the same for everybody",
	"OPTIONS /.well-known/oauth-authorization-server":     "nothing personal, the same for everybody",
	"GET /.well-known/oauth-authorization-server/mcp":     "nothing personal, the same for everybody",
	"OPTIONS /.well-known/oauth-authorization-server/mcp": "nothing personal, the same for everybody",
	"GET /.well-known/openid-configuration":               "nothing personal, the same for everybody",
	"OPTIONS /.well-known/openid-configuration":           "nothing personal, the same for everybody",
	"GET /.well-known/openid-configuration/mcp":           "nothing personal, the same for everybody",
	"OPTIONS /.well-known/openid-configuration/mcp":       "nothing personal, the same for everybody",
	"GET /mcp/authorize":                                  "only a redirect to the page that asks, which needs a session",
	"POST /mcp/token":                                     "needs a code or a refresh token, tested in internal/mcp/oauth",
	"OPTIONS /mcp/token":                                  "nothing personal, the same for everybody",
	"POST /mcp/register":                                  "an app introduces itself, which gives no access",
	"OPTIONS /mcp/register":                               "nothing personal, the same for everybody",
	"POST /mcp/revoke":                                    "only ends access",
	"OPTIONS /mcp/revoke":                                 "nothing personal, the same for everybody",
}

var parameter = regexp.MustCompile(`\{[^}]+\}`)

// Whoever waits for approval, was refused or lost it can use no route, whatever
// key they still have.
func TestNoWayAroundTheApproval(t *testing.T) {
	t.Parallel()
	s := apptest.New(t, apptest.Options{Modules: []func(*app.App) error{modules.Register}})
	people := map[string]dbtest.Person{"never": s.Waiting("Never"), "before": s.User("Before"), "blocked": s.User("Blocked"), "stale": s.User("Stale"), "fine": s.User("Fine")}
	outside := []string{"never", "before", "blocked", "stale"}
	cookies, tokens := map[string]*http.Cookie{}, map[string]string{}
	for name, p := range people {
		token, hash := auth.NewToken()
		s.Exec(`insert into api_tokens (user_id, name, token_hash) values ($1, 'x', $2)`, p.ID, hash)
		s.Exec(`insert into calendar_tokens (user_id, token_hash, secret) values ($1, $2, '')`, p.ID, hash)
		w := httptest.NewRecorder()
		if err := s.App.Auth.StartSession(t.Context(), w, p.ID); err != nil {
			t.Fatal(err)
		}
		tokens[name], cookies[name] = token, w.Result().Cookies()[0]
	}
	s.Exec(`update users set disabled_at = now(), waiting_since = now() where id = $1`, people["before"].ID)
	s.Exec(`update users set disabled_at = now() where id = $1`, people["blocked"].ID)
	s.Exec(`update users set access_until = now() where id = $1`, people["stale"].ID) // the last login is too long ago

	ask := func(method, path, name string) (status int, body, location string) {
		t.Helper()
		resp := s.WithCookie(cookies[name]).Raw(method, path, strings.NewReader(`{}`),
			http.Header{"Content-Type": {"application/json"}, "Authorization": {"Bearer " + tokens[name]}})
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b), resp.Header.Get("Location")
	}

	routes := s.App.Routes()
	if len(routes) < 100 {
		t.Fatalf("only %d routes", len(routes))
	}
	for _, r := range routes {
		if r.Public {
			if openRoutes[r.Pattern] == "" {
				t.Errorf("%s is open to everybody. Is that right also for people who wait for approval? Then add it to openRoutes", r.Pattern)
			}
			continue
		}
		method, path, _ := strings.Cut(r.Pattern, " ")
		path = parameter.ReplaceAllString(path, string(people["fine"].Tenant))
		for _, name := range outside {
			want, code := http.StatusForbidden, "approval_pending"
			if r.Token || name == "blocked" || name == "stale" {
				want, code = http.StatusUnauthorized, "unauthorized"
			}
			if r.Token && name == "stale" {
				code = "sign_in_again"
			}
			if status, body, _ := ask(method, path, name); status != want || !strings.Contains(body, `"`+code+`"`) {
				t.Errorf("%s as %s: %d %s", r.Pattern, name, status, body)
			}
		}
	}
	for open := range openRoutes {
		if !slices.ContainsFunc(routes, func(r app.Route) bool { return r.Pattern == open && r.Public }) {
			t.Errorf("%s is no public route any more", open)
		}
	}

	if st, _, _ := ask("GET", "/calendar/"+tokens["fine"]+".ics", "fine"); st != 200 {
		t.Errorf("a calendar that is allowed: %d", st)
	}
	for _, name := range outside {
		if st, _, _ := ask("GET", "/calendar/"+tokens[name]+".ics", name); st != 404 {
			t.Errorf("calendar of %s: %d", name, st)
		}
		if _, _, to := ask("GET", "/api/v1/mailboxes/callback?code=x&state=y", name); !strings.Contains(to, "signin=") {
			t.Errorf("mailbox of %s: %q", name, to)
		}
	}
	if st, _, _ := ask("GET", "/api/v1/me", "fine"); st != 200 {
		t.Errorf("somebody who is in: %d", st)
	}
	if n := dbtest.Get[int](s.Env, `select count(*) from users where disabled_at is null and access_until is null`); n != 1 {
		t.Errorf("%d people are in", n)
	}
}
