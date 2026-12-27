package oauth_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/auth"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/documents"
	"aktenfuchs/internal/mcp"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/search"
	"aktenfuchs/internal/stats"
)

const (
	callback = "https://claude.example/api/mcp/auth_callback"
	resource = "http://localhost/mcp"
	issuer   = "http://localhost"
	verifier = "a-verifier-that-is-long-enough-for-the-rules-of-pkce"
	ping     = `{"jsonrpc":"2.0","id":1,"method":"ping"}`
)

func start(t *testing.T, change ...func(*config.Config)) *apptest.Server {
	t.Helper()
	return apptest.New(t, apptest.Options{Modules: []func(*app.App) error{documents.Register, search.Register, stats.Register, mcp.Register},
		Config: func(c *config.Config) {
			for _, f := range change {
				f(c)
			}
		}})
}

func challenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func do(t *testing.T, s *apptest.Server, method, path, contentType, body string, header http.Header) (*http.Response, string) {
	t.Helper()
	h := http.Header{"Content-Type": {contentType}}
	maps.Copy(h, header)
	resp := s.Anonymous().Raw(method, path, strings.NewReader(body), h)
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, string(b)
}

// tokens is the answer of the token endpoint.
type tokens struct {
	Access  string `json:"access_token"`
	Refresh string `json:"refresh_token"`
	Type    string `json:"token_type"`
	Expires int    `json:"expires_in"`
	Error   string `json:"error"`
	status  int
}

func post(t *testing.T, s *apptest.Server, path string, v url.Values) (out tokens) {
	t.Helper()
	// As a server of the provider, or a page in a browser, would do.
	resp, body := do(t, s, "POST", path, "application/x-www-form-urlencoded", v.Encode(), http.Header{"Origin": {"https://claude.example"}, "Sec-Fetch-Site": {"cross-site"}})
	if body != "" && json.Unmarshal([]byte(body), &out) != nil {
		t.Fatalf("%s: %d %s", path, resp.StatusCode, body)
	}
	if cc := resp.Header.Get("Cache-Control"); cc != "no-store" {
		t.Errorf("%s may be cached: %q", path, cc)
	}
	out.status = resp.StatusCode
	return out
}

func register(t *testing.T, s *apptest.Server, redirects ...string) string {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"client_name": "Claude", "redirect_uris": redirects, "application_type": "web",
		"grant_types": []string{"authorization_code", "refresh_token"}, "response_types": []string{"code"}, "token_endpoint_auth_method": "none"})
	resp, body := do(t, s, "POST", "/mcp/register", "application/json", string(b), http.Header{"Origin": {"https://claude.example"}})
	var out struct {
		ID     string `json:"client_id"`
		Secret string `json:"client_secret"`
	}
	if json.Unmarshal([]byte(body), &out) != nil || resp.StatusCode != http.StatusCreated || out.ID == "" || out.Secret != "" {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	return out.ID
}

// ask is the query a client opens the consent page with.
func ask(client, redirect string) url.Values {
	return url.Values{"response_type": {"code"}, "client_id": {client}, "redirect_uri": {redirect}, "state": {"st&te"}, "scope": {"read offline_access"},
		"code_challenge": {challenge(verifier)}, "code_challenge_method": {"S256"}, "resource": {resource}}
}

// word is what /mcp/authorize makes of a query.
func word(q url.Values) string { return "q" + base64.RawURLEncoding.EncodeToString([]byte(q.Encode())) }

// decide answers on the consent page and returns the address of the app.
func decide(t *testing.T, s *apptest.Server, p dbtest.Person, q url.Values, allow bool, tenants []model.ID) *url.URL {
	t.Helper()
	in := map[string]any{"request": word(q), "allow": allow, "tenants": nil}
	if tenants != nil {
		in["tenants"] = tenants
	}
	var out model.ConnectRequest
	if status, code := s.As(p).JSON("POST", "/oauth/consent", in, &out); status != http.StatusOK {
		t.Fatalf("consent: %d %s", status, code)
	}
	u, err := url.Parse(out.Redirect)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func exchange(client, redirect, code string) url.Values {
	return url.Values{"grant_type": {"authorization_code"}, "client_id": {client}, "redirect_uri": {redirect}, "code": {code},
		"code_verifier": {verifier}, "resource": {resource}}
}

func renew(client, refresh string) url.Values {
	return url.Values{"grant_type": {"refresh_token"}, "client_id": {client}, "refresh_token": {refresh}, "resource": {resource}}
}

// connect goes the whole way.
func connect(t *testing.T, s *apptest.Server, p dbtest.Person, tenants ...model.ID) (client string, out tokens) {
	t.Helper()
	client = register(t, s, callback)
	to := decide(t, s, p, ask(client, callback), true, tenants)
	out = post(t, s, "/mcp/token", exchange(client, callback, to.Query().Get("code")))
	if out.status != 200 || out.Access == "" || out.Refresh == "" || out.Type != "Bearer" || out.Expires < 600 {
		t.Fatalf("%+v", out)
	}
	return client, out
}

func ask401(t *testing.T, s *apptest.Server, token, body string) (int, string, string) {
	t.Helper()
	h := http.Header{"Origin": {"https://claude.example"}}
	if token != "" {
		h.Set("Authorization", "Bearer "+token)
	}
	resp, out := do(t, s, "POST", "/mcp", "application/json", body, h)
	return resp.StatusCode, out, resp.Header.Get("WWW-Authenticate")
}

func works(t *testing.T, s *apptest.Server, token string) bool {
	t.Helper()
	status, _, _ := ask401(t, s, token, ping)
	if status != 200 && status != 401 {
		t.Errorf("status %d", status)
	}
	return status == 200
}

// The way of a client that knows nothing but the address of /mcp.
func TestTheWholeWay(t *testing.T) {
	t.Parallel()
	s := start(t)
	anna := s.User("Anna")
	get := func(address string) (m map[string]any) {
		resp, body := do(t, s, "GET", strings.TrimPrefix(address, issuer), "", "", nil)
		if resp.StatusCode != 200 || json.Unmarshal([]byte(body), &m) != nil || resp.Header.Get("Access-Control-Allow-Origin") != "*" {
			t.Fatalf("%s: %d %s", address, resp.StatusCode, body)
		}
		return m
	}
	status, body, challenged := ask401(t, s, "", ping)
	_, rest, _ := strings.Cut(challenged, `resource_metadata="`)
	address, _, _ := strings.Cut(rest, `"`)
	if status != 401 || !strings.Contains(body, `"unauthorized"`) || address != issuer+"/.well-known/oauth-protected-resource/mcp" {
		t.Fatalf("%d %s %s", status, body, challenged)
	}
	of := get(address)
	if of["resource"] != resource || of["authorization_servers"].([]any)[0] != issuer {
		t.Fatalf("%v", of)
	}
	server := get(issuer + "/.well-known/oauth-authorization-server")
	if server["issuer"] != issuer || server["client_id_metadata_document_supported"] != true || server["authorization_endpoint"] != issuer+"/mcp/authorize" ||
		server["code_challenge_methods_supported"].([]any)[0] != "S256" || server["token_endpoint_auth_methods_supported"].([]any)[0] != "none" {
		t.Fatalf("%v", server)
	}

	client := register(t, s, callback)
	q := ask(client, callback)
	page, _ := do(t, s, "GET", "/mcp/authorize?"+q.Encode(), "", "", nil)
	if page.StatusCode != http.StatusFound || page.Header.Get("Location") != "/mcp/connect?request="+word(q) {
		t.Fatalf("%d %s", page.StatusCode, page.Header.Get("Location"))
	}
	if long, _ := do(t, s, "GET", "/mcp/authorize?x="+strings.Repeat("x", 3000), "", "", nil); long.Header.Get("Location") != "/mcp/connect" {
		t.Error(long.Header.Get("Location"))
	}
	seen := apptest.Get[model.ConnectRequest](s.As(anna), "/oauth/request?request="+word(q))
	if seen.Redirect != "" || seen.App == nil || seen.App.Name != "Claude" || seen.App.Host != "claude.example" || seen.App.Device || seen.App.DescribedAt != "" {
		t.Fatalf("%+v", seen)
	}
	to := decide(t, s, anna, q, true, nil)
	if !strings.HasPrefix(to.String(), callback+"?") || to.Query().Get("state") != "st&te" || to.Query().Get("iss") != issuer {
		t.Fatal(to)
	}
	if l := apptest.Get[model.Page[model.ConnectedApp]](s.As(anna), "/connected-apps"); len(l.Items) != 0 {
		t.Error("an app is connected before it has a token")
	}
	first := post(t, s, "/mcp/token", exchange(client, callback, to.Query().Get("code")))
	if !works(t, s, first.Access) {
		t.Fatal("the token does not work")
	}
	second := post(t, s, "/mcp/token", renew(client, first.Refresh))
	if second.status != 200 || second.Refresh == first.Refresh || second.Access == first.Access || !works(t, s, second.Access) {
		t.Fatalf("%+v", second)
	}
	l := apptest.Get[model.Page[model.ConnectedApp]](s.As(anna), "/connected-apps")
	if len(l.Items) != 1 || l.Items[0].Name != "Claude" || l.Items[0].Host != "claude.example" || l.Items[0].LastUsedAt == nil || l.Items[0].Tenants != nil {
		t.Errorf("%+v", l)
	}
	secrets := []string{to.Query().Get("code"), first.Access, first.Refresh, second.Access, second.Refresh}
	for _, table := range []string{"oauth_grants", "oauth_tokens", "oauth_clients"} {
		for _, secret := range secrets {
			if dbtest.Get[int](s.Env, `select count(*) from `+table+` x where strpos(x::text, $1) > 0`, secret) != 0 {
				t.Errorf("%s holds a secret in the clear", table)
			}
		}
	}

	to = decide(t, s, anna, ask(client, callback), false, nil)
	if to.Query().Get("error") != "access_denied" || to.Query().Get("state") != "st&te" || to.Query().Has("code") {
		t.Error(to)
	}
}

// No answer may take the browser to an address that is not the app's.
func TestRequestsThatEndHere(t *testing.T) {
	t.Parallel()
	s := start(t)
	anna := s.User("Anna")
	client := register(t, s, callback, "http://localhost:3118/callback", "cursor://anysphere.cursor-mcp/oauth/callback")
	with := func(name, value string) url.Values {
		q := ask(client, callback)
		if value == "" {
			q.Del(name)
		} else {
			q.Set(name, value)
		}
		return q
	}
	twice := ask(client, callback)
	twice.Add("redirect_uri", "https://evil.example")
	for name, q := range map[string]url.Values{
		"foreign address":  with("redirect_uri", "https://evil.example/api/mcp/auth_callback"),
		"longer path":      with("redirect_uri", callback+"/x"),
		"with a query":     with("redirect_uri", callback+"?next=https://evil.example"),
		"subdomain":        with("redirect_uri", "https://claude.example.evil.example/api/mcp/auth_callback"),
		"user info":        with("redirect_uri", "https://claude.example@evil.example/api/mcp/auth_callback"),
		"other port":       with("redirect_uri", "https://claude.example:8443/api/mcp/auth_callback"),
		"http":             with("redirect_uri", "http://claude.example/api/mcp/auth_callback"),
		"upper case":       with("redirect_uri", strings.ToUpper(callback)),
		"other local path": with("redirect_uri", "http://localhost:9/other"),
		"other local name": with("redirect_uri", "http://127.0.0.1:9/callback"),
		"script":           with("redirect_uri", "javascript://claude.example/%0aalert(1)"),
		"none":             with("redirect_uri", ""),
		"two":              twice,
		"unknown app":      with("client_id", "afc_nobody"),
		"no app":           with("client_id", ""),
		"app by http":      with("client_id", "http://claude.example/client.json"),
		"too long":         with("state", strings.Repeat("x", 3000)),
	} {
		var out model.ConnectRequest
		if status, _ := s.As(anna).JSON("GET", "/oauth/request?request="+word(q), nil, &out); status != 400 {
			t.Errorf("%s: %d %+v", name, status, out)
		}
		if status, _ := s.As(anna).JSON("POST", "/oauth/consent", map[string]any{"request": word(q), "allow": true, "tenants": nil}, &out); status != 400 {
			t.Errorf("%s: consent %d %+v", name, status, out)
		}
	}
	for name, c := range map[string]struct {
		q    url.Values
		want string
	}{
		"no challenge":      {with("code_challenge", ""), "invalid_request"},
		"short challenge":   {with("code_challenge", "abc"), "invalid_request"},
		"plain":             {with("code_challenge_method", "plain"), "invalid_request"},
		"no method":         {with("code_challenge_method", ""), "invalid_request"},
		"token in the url":  {with("response_type", "token"), "unsupported_response_type"},
		"another server":    {with("resource", "https://other.example/mcp"), "invalid_target"},
		"rest of this one":  {with("resource", issuer+"/api/v1"), "invalid_target"},
		"this one, spelled": {with("resource", "HTTP://LOCALHOST:80/mcp/"), ""},
		"without resource":  {with("resource", ""), ""},
	} {
		seen := apptest.Get[model.ConnectRequest](s.As(anna), "/oauth/request?request="+word(c.q))
		to := decide(t, s, anna, c.q, true, nil)
		if to.Query().Get("error") != c.want || to.Host != "claude.example" || (seen.Redirect == "") != (c.want == "") || to.Query().Get("iss") != issuer {
			t.Errorf("%s: %v %+v", name, to, seen)
		}
	}
	// A program on the device takes the port that is free.
	for redirect, host := range map[string]string{"http://localhost:51234/callback": "localhost", "http://localhost/callback": "localhost",
		"cursor://anysphere.cursor-mcp/oauth/callback": "cursor://"} {
		seen := apptest.Get[model.ConnectRequest](s.As(anna), "/oauth/request?request="+word(ask(client, redirect)))
		if seen.App == nil || !seen.App.Device || seen.App.Host != host {
			t.Errorf("%s: %+v", redirect, seen)
		}
		if to := decide(t, s, anna, ask(client, redirect), true, nil); !strings.HasPrefix(to.String(), redirect+"?") {
			t.Errorf("%s: %s", redirect, to)
		}
	}
}

func TestConsentNeedsThePerson(t *testing.T) {
	t.Parallel()
	s := start(t)
	anna := s.User("Anna")
	client := register(t, s, callback)
	b, _ := json.Marshal(map[string]any{"request": word(ask(client, callback)), "allow": true, "tenants": nil})
	for name, h := range map[string]http.Header{
		"foreign page":    {"Origin": {"https://evil.example"}},
		"by fetch data":   {"Sec-Fetch-Site": {"cross-site"}},
		"other subdomain": {"Sec-Fetch-Site": {"same-site"}},
	} {
		h.Set("Content-Type", "text/plain") // what a form can send
		resp := s.As(anna).Request("POST", "/oauth/consent", bytes.NewReader(b), h)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s: %d", name, resp.StatusCode)
		}
	}
	for _, kind := range []string{"text/plain", "application/x-www-form-urlencoded", ""} {
		resp := s.As(anna).Request("POST", "/oauth/consent", bytes.NewReader(b), http.Header{"Content-Type": {kind}})
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnsupportedMediaType {
			t.Errorf("%q: %d", kind, resp.StatusCode)
		}
	}
	for _, c := range []*apptest.Client{s.Anonymous()} {
		if status, _ := c.JSON("GET", "/oauth/request?request="+word(ask(client, callback)), nil, nil); status != 401 {
			t.Error(status)
		}
		if status, _ := c.JSON("POST", "/oauth/consent", json.RawMessage(b), nil); status != 401 {
			t.Error(status)
		}
	}
	if n := dbtest.Get[int](s.Env, `select count(*) from oauth_grants`); n != 0 {
		t.Errorf("%d grants", n)
	}
	ben := s.User("Ben")
	for _, tenants := range [][]model.ID{{}, {ben.Tenant}, {anna.Tenant, ben.Tenant}} {
		if status, _ := s.As(anna).JSON("POST", "/oauth/consent", map[string]any{"request": word(ask(client, callback)), "allow": true, "tenants": tenants}, nil); status != 422 {
			t.Errorf("%v: %d", tenants, status)
		}
	}
}

func TestCodes(t *testing.T) {
	t.Parallel()
	s := start(t)
	anna := s.User("Anna")
	client, other := register(t, s, callback, "http://localhost/callback"), register(t, s, callback)
	code := func() string { return decide(t, s, anna, ask(client, callback), true, nil).Query().Get("code") }
	for name, change := range map[string]func(url.Values){
		"no verifier":     func(v url.Values) { v.Del("code_verifier") },
		"wrong verifier":  func(v url.Values) { v.Set("code_verifier", verifier+"x") },
		"the challenge":   func(v url.Values) { v.Set("code_verifier", challenge(verifier)) },
		"another app":     func(v url.Values) { v.Set("client_id", other) },
		"another address": func(v url.Values) { v.Set("redirect_uri", "http://localhost/callback") },
	} {
		c := code()
		v := exchange(client, callback, c)
		change(v)
		if out := post(t, s, "/mcp/token", v); out.status != 400 || out.Error != "invalid_grant" || out.Access != "" {
			t.Errorf("%s: %+v", name, out)
		}
		if out := post(t, s, "/mcp/token", exchange(client, callback, c)); out.Error != "invalid_grant" {
			t.Errorf("%s: a second try: %+v", name, out)
		}
	}
	v := exchange(client, callback, code())
	v.Set("resource", "https://other.example/mcp")
	if out := post(t, s, "/mcp/token", v); out.Error != "invalid_target" {
		t.Errorf("%+v", out)
	}
	late := code()
	s.Exec(`update oauth_grants set code_expires_at = now() - interval '1 second'`)
	if out := post(t, s, "/mcp/token", exchange(client, callback, late)); out.Error != "invalid_grant" {
		t.Errorf("late: %+v", out)
	}

	// Somebody has copied the code: whoever comes second ends it for both.
	c := code()
	got := post(t, s, "/mcp/token", exchange(client, callback, c))
	if !works(t, s, got.Access) {
		t.Fatal("no access")
	}
	if out := post(t, s, "/mcp/token", exchange(client, callback, c)); out.Error != "invalid_grant" {
		t.Errorf("%+v", out)
	}
	if works(t, s, got.Access) || post(t, s, "/mcp/token", renew(client, got.Refresh)).Error != "invalid_grant" {
		t.Error("the connection lives on")
	}
	// The same at once.
	c = code()
	var wg sync.WaitGroup
	out := make([]tokens, 6)
	for i := range out {
		wg.Go(func() { out[i] = post(t, s, "/mcp/token", exchange(client, callback, c)) })
	}
	wg.Wait()
	for _, o := range out {
		if o.Access != "" && works(t, s, o.Access) {
			t.Error("a code gave access although it came several times")
		}
	}
	for want, v := range map[string]url.Values{
		"unsupported_grant_type": {"grant_type": {"password"}, "client_id": {client}},
		"invalid_request":        {"grant_type": {"authorization_code"}},
		"invalid_grant":          exchange(client, callback, "afx_nothing"),
	} {
		if out := post(t, s, "/mcp/token", v); out.Error != want || out.status != 400 {
			t.Errorf("%s: %+v", want, out)
		}
	}
}

func TestRefresh(t *testing.T) {
	t.Parallel()
	s := start(t)
	client, first := connect(t, s, s.User("Anna"))
	// The answer got lost, or two parts of the app ask at once.
	answers := make([]tokens, 5)
	var wg sync.WaitGroup
	for i := range answers {
		wg.Go(func() { answers[i] = post(t, s, "/mcp/token", renew(client, first.Refresh)) })
	}
	wg.Wait()
	for _, a := range answers {
		if a.status != 200 || a != answers[0] || !works(t, s, a.Access) {
			t.Fatalf("%+v", answers)
		}
	}
	for name, v := range map[string]url.Values{"another app": renew("afc_x", answers[0].Refresh), "access token": renew(client, answers[0].Access), "nothing": renew(client, "")} {
		if out := post(t, s, "/mcp/token", v); out.Error != "invalid_grant" {
			t.Errorf("%s: %+v", name, out)
		}
	}
	third := post(t, s, "/mcp/token", renew(client, answers[0].Refresh))
	if third.status != 200 {
		t.Fatalf("%+v", third)
	}
	// Later an old one can only be a copy.
	s.Exec(`update oauth_tokens set spent_at = spent_at - interval '2 minutes'`)
	if out := post(t, s, "/mcp/token", renew(client, first.Refresh)); out.Error != "invalid_grant" {
		t.Errorf("%+v", out)
	}
	if works(t, s, third.Access) || post(t, s, "/mcp/token", renew(client, third.Refresh)).Error != "invalid_grant" {
		t.Error("the connection lives on")
	}

	client, first = connect(t, s, s.User("Ben"))
	s.Exec(`update oauth_tokens set expires_at = now() where kind = 'access'`)
	if works(t, s, first.Access) {
		t.Error("an access token lives longer than it says")
	}
	if out := post(t, s, "/mcp/token", renew(client, first.Refresh)); out.status != 200 {
		t.Errorf("%+v", out)
	}
	s.Exec(`update oauth_tokens set expires_at = now(), spent_at = null`)
	if out := post(t, s, "/mcp/token", renew(client, first.Refresh)); out.Error != "invalid_grant" {
		t.Errorf("%+v", out)
	}
}

// A token of a connected app opens /mcp and nothing else, and a session or a
// token of another kind does not open what belongs to the app.
func TestTokensAreForOnePlace(t *testing.T) {
	t.Parallel()
	s := start(t)
	anna := s.User("Anna")
	_, got := connect(t, s, anna)
	for _, path := range []string{"/api/v1/me", "/api/v1/documents", "/api/v1/api-tokens", "/api/v1/connected-apps"} {
		if resp, _ := do(t, s, "GET", path, "", "", http.Header{"Authorization": {"Bearer " + got.Access}}); resp.StatusCode != 401 {
			t.Errorf("%s: %d", path, resp.StatusCode)
		}
	}
	for _, wrong := range []string{got.Refresh, got.Access + "x", strings.TrimPrefix(got.Access, "afo_"), "afo_"} {
		status, _, challenge := ask401(t, s, wrong, ping)
		if status != 401 || !strings.Contains(challenge, `error="invalid_token"`) || !strings.Contains(challenge, "resource_metadata") {
			t.Errorf("%d %s", status, challenge)
		}
	}
	// In the address a token would end up in logs.
	if resp, _ := do(t, s, "POST", "/mcp?access_token="+got.Access, "application/json", ping, nil); resp.StatusCode != 401 {
		t.Error(resp.StatusCode)
	}
	// The cookie of a person is worth nothing at /mcp.
	resp := s.As(anna).Raw("POST", "/mcp", strings.NewReader(ping), nil)
	_ = resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Error(resp.StatusCode)
	}
	s.Exec(`update oauth_grants set resource = 'https://other.example/mcp'`)
	if works(t, s, got.Access) {
		t.Error("a token of another server works here")
	}
}

func TestWhatEndsTheAccess(t *testing.T) {
	t.Parallel()
	s := start(t)
	for name, end := range map[string]func(p dbtest.Person, client string, got tokens){
		"blocked": func(p dbtest.Person, _ string, _ tokens) {
			s.Exec(`update users set disabled_at = now() where id = $1`, p.ID)
		},
		"not let in": func(p dbtest.Person, _ string, _ tokens) {
			s.Exec(`update users set disabled_at = now(), waiting_since = now() where id = $1`, p.ID)
		},
		"disconnects": func(p dbtest.Person, _ string, _ tokens) {
			l := apptest.Get[model.Page[model.ConnectedApp]](s.As(p), "/connected-apps")
			if status, _ := s.As(s.User("Ben")).JSON("DELETE", "/connected-apps/"+string(l.Items[0].ID), nil, nil); status != 404 {
				t.Errorf("Ben ends the connection of somebody else: %d", status)
			}
			if status, _ := s.As(p).JSON("DELETE", "/connected-apps/"+string(l.Items[0].ID), nil, nil); status != 204 {
				t.Error(status)
			}
		},
		"app gives back": func(_ dbtest.Person, client string, got tokens) {
			for range 2 {
				if out := post(t, s, "/mcp/revoke", url.Values{"token": {got.Refresh}, "client_id": {client}, "token_type_hint": {"refresh_token"}}); out.status != 200 {
					t.Errorf("%+v", out)
				}
			}
		},
	} {
		p := s.User(name)
		client, got := connect(t, s, p)
		if !works(t, s, got.Access) {
			t.Fatal(name)
		}
		if out := post(t, s, "/mcp/revoke", url.Values{"token": {got.Refresh}, "client_id": {"afc_other"}}); out.status != 200 || !works(t, s, got.Access) {
			t.Errorf("another app ends the connection: %+v", out)
		}
		end(p, client, got)
		if works(t, s, got.Access) {
			t.Errorf("%s: still has access", name)
		}
		if out := post(t, s, "/mcp/token", renew(client, got.Refresh)); out.Error != "invalid_grant" {
			t.Errorf("%s: %+v", name, out)
		}
	}
	// A token that the app gives back stays dead, also when the app then
	// repeats the request that made it.
	client, first := connect(t, s, s.User("Dora"))
	second := post(t, s, "/mcp/token", renew(client, first.Refresh))
	if out := post(t, s, "/mcp/revoke", url.Values{"token": {second.Access}, "client_id": {client}}); out.status != 200 || works(t, s, second.Access) {
		t.Errorf("%+v", out)
	}
	if out := post(t, s, "/mcp/token", renew(client, first.Refresh)); out.status != 200 || works(t, s, second.Access) {
		t.Errorf("the token is back: %+v", out)
	}
	if out := post(t, s, "/mcp/token", renew(client, second.Refresh)); out.status != 200 || !works(t, s, out.Access) {
		t.Errorf("the connection ended as well: %+v", out)
	}
	// Blocked between consent and code.
	p := s.User("Carl")
	client = register(t, s, callback)
	code := decide(t, s, p, ask(client, callback), true, nil).Query().Get("code")
	s.Exec(`update users set disabled_at = now(), waiting_since = now() where id = $1`, p.ID)
	if out := post(t, s, "/mcp/token", exchange(client, callback, code)); out.Error != "invalid_grant" {
		t.Errorf("%+v", out)
	}
}

// The approval came from a group of the sign-on service, and the last login is
// too long ago. Nothing ends, so a new login is enough.
func TestAStaleLoginOnlyPauses(t *testing.T) {
	t.Parallel()
	s := start(t)
	p := s.User("Anna")
	client, got := connect(t, s, p)
	s.Exec(`update users set access_until = now() where id = $1`, p.ID)
	const says = "Sign in to aktenfuchs again at " + issuer
	for range 2 {
		status, body, challenged := ask401(t, s, got.Access, ping)
		if status != 401 || !strings.Contains(body, `"sign_in_again"`) || !strings.Contains(body, says) ||
			!strings.Contains(challenged, `error="invalid_token", error_description="`+says+`", resource_metadata=`) {
			t.Errorf("%d %s %s", status, body, challenged)
		}
		if resp, body := do(t, s, "POST", "/mcp/token", "application/x-www-form-urlencoded", renew(client, got.Refresh).Encode(), nil); resp.StatusCode != 400 ||
			!strings.Contains(body, `"invalid_grant"`) || !strings.Contains(body, says) {
			t.Errorf("%d %s", resp.StatusCode, body)
		}
	}
	// Whoever is blocked gets no hint.
	s.Exec(`update users set disabled_at = now() where id = $1`, p.ID)
	if status, body, _ := ask401(t, s, got.Access, ping); status != 401 || strings.Contains(body, says) {
		t.Errorf("blocked: %d %s", status, body)
	}

	s.Exec(`update users set disabled_at = null, access_until = now() + interval '1 day' where id = $1`, p.ID)
	if !works(t, s, got.Access) {
		t.Error("the access token does not work after the login")
	}
	next := post(t, s, "/mcp/token", renew(client, got.Refresh))
	if next.status != 200 || !works(t, s, next.Access) {
		t.Fatalf("the refresh token does not work after the login: %+v", next)
	}
	// A copy that comes late ends the connection, also while it pauses.
	s.Exec(`update oauth_tokens set spent_at = now() - interval '1 hour' where spent_at is not null`)
	s.Exec(`update users set access_until = now() where id = $1`, p.ID)
	if out := post(t, s, "/mcp/token", renew(client, got.Refresh)); out.Error != "invalid_grant" {
		t.Errorf("%+v", out)
	}
	if n := dbtest.Get[int](s.Env, `select count(*) from oauth_grants where user_id = $1`, p.ID); n != 0 {
		t.Error("a used refresh token came back and the connection is still there")
	}
}

func TestTwoPeopleAndSomeTenants(t *testing.T) {
	t.Parallel()
	s := start(t)
	anna, ben := s.User("Anna"), s.User("Ben")
	firm := s.Tenant("business", "Fuchs GmbH")
	s.Member(firm, anna.ID, "admin", "active")
	s.Exec(`update documents set status = 'filed'`)
	for tenant, title := range map[model.ID]string{anna.Tenant: "Zahnarzt", firm: "Büromiete", ben.Tenant: "Tagebuch"} {
		s.Document(tenant, title)
	}
	secret := s.Document(anna.Tenant, "Geheimnis")
	s.Exec(`update documents set ai_policy = 'none' where id = $1`, secret)
	titles := func(token string) (found []string) {
		status, body, _ := ask401(t, s, token, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_documents","arguments":{}}}`)
		if status != 200 {
			t.Fatal(status, body)
		}
		for _, title := range []string{"Zahnarzt", "Büromiete", "Tagebuch", "Geheimnis"} {
			if strings.Contains(body, title) {
				found = append(found, title)
			}
		}
		return found
	}
	_, all := connect(t, s, anna)
	_, some := connect(t, s, anna, firm)
	_, bens := connect(t, s, ben)
	for want, token := range map[string]string{"Zahnarzt Büromiete": all.Access, "Büromiete": some.Access, "Tagebuch": bens.Access} {
		if got := strings.Join(titles(token), " "); got != want {
			t.Errorf("%q instead of %q", got, want)
		}
	}
	s.Member(firm, ben.ID, "admin", "active")
	s.Exec(`delete from memberships where user_id = $1 and tenant_id = $2`, anna.ID, firm)
	if got := titles(some.Access); got != nil {
		t.Errorf("no member any more: %q", got)
	}
	l := apptest.Get[model.Page[model.ConnectedApp]](s.As(anna), "/connected-apps")
	if len(l.Items) != 2 || l.Items[0].Tenants == nil || len(*l.Items[0].Tenants) != 1 || (*l.Items[0].Tenants)[0] != firm {
		t.Errorf("%+v", l)
	}
}

// The consent page offers groups next to persons and businesses: a group stands
// for what is shared in it.
func TestGroupsAreChosenToo(t *testing.T) {
	t.Parallel()
	s := start(t)
	anna, ben := s.User("Anna"), s.User("Ben")
	group := s.Tenant("virtual", "Eltern")
	s.Member(group, anna.ID, "viewer", "active")
	s.Member(group, ben.ID, "admin", "active")
	for title, share := range map[string]bool{"Zahnarzt": false, "Impfpass": true} {
		if doc := s.Document(anna.Tenant, title); share {
			s.Exec(`insert into shares (owner_tenant, document_id, target_tenant) values ($1, $2, $3)`, anna.Tenant, doc, group)
		}
	}
	s.Exec(`insert into shares (owner_tenant, document_id, target_tenant) values ($1, $2, $3)`, ben.Tenant, s.Document(ben.Tenant, "Elternabend"), group)
	s.Document(ben.Tenant, "Tagebuch")
	for _, c := range []struct {
		tenants []model.ID
		want    string
	}{
		{nil, "Zahnarzt Impfpass Elternabend"},
		{[]model.ID{group}, "Impfpass Elternabend"},
		{[]model.ID{anna.Tenant}, "Zahnarzt Impfpass"},
		{[]model.ID{anna.Tenant, group}, "Zahnarzt Impfpass Elternabend"},
	} {
		_, token := connect(t, s, anna, c.tenants...)
		_, body, _ := ask401(t, s, token.Access, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_documents","arguments":{}}}`)
		var found []string
		for _, title := range []string{"Zahnarzt", "Impfpass", "Elternabend", "Tagebuch"} {
			if strings.Contains(body, title) {
				found = append(found, title)
			}
		}
		if got := strings.Join(found, " "); got != c.want {
			t.Errorf("%v: %q instead of %q", c.tenants, got, c.want)
		}
	}
}

func TestRegistration(t *testing.T) {
	t.Parallel()
	s := start(t)
	for name, body := range map[string]string{
		"nothing": ``, "no address": `{"client_name":"x"}`, "script": `{"redirect_uris":["javascript:alert(1)"]}`, "data": `{"redirect_uris":["data://x/,y"]}`,
		"file": `{"redirect_uris":["file:///etc/passwd"]}`, "http elsewhere": `{"redirect_uris":["http://app.example/cb"]}`, "fragment": `{"redirect_uris":["https://app.example/#x"]}`,
		"user": `{"redirect_uris":["https://a@app.example/"]}`, "one of two": `{"redirect_uris":["https://app.example/","javascript://x"]}`,
		"space": `{"redirect_uris":["https://app.example/ x"]}`, "umlaut": `{"redirect_uris":["https://äpp.example/"]}`,
	} {
		if resp, out := do(t, s, "POST", "/mcp/register", "application/json", body, nil); resp.StatusCode != 400 || !strings.Contains(out, `"error":"invalid_`) {
			t.Errorf("%s: %d %s", name, resp.StatusCode, out)
		}
	}
	// A name cannot pretend to be a part of our page.
	_, out := do(t, s, "POST", "/mcp/register", "application/json", `{"client_name":" Claude\n\u202e\u200b  `+strings.Repeat("x", 200)+`","redirect_uris":["https://app.example/cb"]}`, nil)
	var c struct {
		Name string `json:"client_name"`
	}
	if json.Unmarshal([]byte(out), &c) != nil || !strings.HasPrefix(c.Name, "Claude xxx") || len([]rune(c.Name)) > 61 {
		t.Errorf("%q", c.Name)
	}
	last := 0
	for range 25 {
		resp, _ := do(t, s, "POST", "/mcp/register", "application/json", `{"redirect_uris":["https://app.example/cb"]}`, nil)
		last = resp.StatusCode
	}
	if last != http.StatusTooManyRequests {
		t.Errorf("a flood goes through: %d", last)
	}
	s.Exec(`delete from login_attempts`)
	s.Exec(`insert into oauth_clients (client_id, document, name, redirect_uris, created_at) select 'afc_' || n, false, 'x', array['https://x.example'], now() - interval '1 hour' from generate_series(1, 1000) n`)
	register(t, s, callback)
	if n := dbtest.Get[int](s.Env, `select count(*) from oauth_clients`); n > 1000 {
		t.Errorf("%d apps are kept", n)
	}
	if resp, _ := do(t, s, "POST", "/mcp/register", "application/json", `{"x":"`+strings.Repeat("x", 70<<10)+`"}`, nil); resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Errorf("a large body: %d", resp.StatusCode)
	}
}

// Somebody with whole networks of addresses gets no more than others, and
// nobody can fill the place that others need.
func TestFloodOfRegistrations(t *testing.T) {
	t.Parallel()
	s := start(t, func(c *config.Config) { c.TrustedProxies = 1 })
	from := func(address string) (id string, status int) {
		resp, out := do(t, s, "POST", "/mcp/register", "application/json", `{"redirect_uris":["https://app.example/cb"]}`, http.Header{"X-Forwarded-For": {address}})
		var c struct {
			ID string `json:"client_id"`
		}
		_ = json.Unmarshal([]byte(out), &c)
		return c.ID, resp.StatusCode
	}
	many := func(n int, address string) (ok int) {
		for i := range n {
			if _, status := from(fmt.Sprintf(address, i+1)); status == http.StatusCreated {
				ok++
			}
		}
		return ok
	}
	if n := many(30, "2001:db8:1:2::%x"); n != 20 {
		t.Errorf("one network of 64 bits: %d", n)
	}
	if n := many(60, "2001:db8:1:%x::1"); n != 40 {
		t.Errorf("one network of 48 bits: %d", n)
	}
	honest, status := from("198.51.100.7")
	if status != http.StatusCreated {
		t.Error(status)
	}
	// The flood is as large as it may get, and all of it is new.
	s.Exec(`insert into oauth_clients (client_id, document, name, redirect_uris, network) select 'afc_flood' || n, false, 'x', array['https://x.example'], '2001:db8:1::/48' from generate_series(1, 939) n`)
	s.Exec(`insert into login_attempts (key) select 'oauth' from generate_series(1, 500)`)
	if _, status := from("198.51.100.8"); status != http.StatusCreated {
		t.Errorf("a new app is shut out: %d", status)
	}
	if n := dbtest.Get[int](s.Env, `select count(*) from oauth_clients where client_id = $1`, honest); n != 1 {
		t.Error("an app that somebody is about to allow had to go")
	}
	if n := many(5, "198.51.100.9%.0s"); n != 2 {
		t.Errorf("during a flood one sender gets %d", n)
	}
	if n := dbtest.Get[int](s.Env, `select count(*) from oauth_clients`); n != 1000 {
		t.Errorf("%d apps are kept", n)
	}
}

func TestSwitchedOff(t *testing.T) {
	t.Parallel()
	s := start(t, func(c *config.Config) { c.MCPOAuth = false })
	anna := s.User("Anna")
	secret, hash := auth.NewToken()
	s.Exec(`insert into api_tokens (user_id, name, token_hash) values ($1, 'x', $2)`, anna.ID, hash)
	if !works(t, s, secret) {
		t.Error("a token made by hand must work")
	}
	s.Exec(`insert into oauth_grants (user_id, client_id, app_name, app_host, resource, redirect_uri, code_hash, code_challenge, code_expires_at, connected_at)
		values ($1, 'c', 'App', 'x', $2, 'x', 'h', 'x', now(), now())`, anna.ID, resource)
	s.Exec(`insert into oauth_tokens (token_hash, grant_id, kind, expires_at) select $1, id, 'access', now() + interval '1 hour' from oauth_grants`, auth.HashToken("afo_x"))
	status, _, challenge := ask401(t, s, "afo_x", ping)
	if status != 401 || strings.Contains(challenge, "resource_metadata") {
		t.Errorf("%d %q", status, challenge)
	}
	if l := apptest.Get[model.Page[model.ConnectedApp]](s.As(anna), "/connected-apps"); len(l.Items) != 1 {
		t.Error("the list is needed to end what is there")
	}
	for _, path := range []string{"/oauth/request?x=y"} {
		if resp := s.As(anna).Request("GET", path, nil, nil); resp.StatusCode != 404 {
			t.Errorf("%s: %d", path, resp.StatusCode)
		}
	}
}

// Clients try several addresses. What is not there must not look like a page.
func TestWellKnown(t *testing.T) {
	t.Parallel()
	on, off := start(t), start(t, func(c *config.Config) { c.MCPOAuth = false })
	for path, there := range map[string]bool{
		"oauth-protected-resource": true, "oauth-protected-resource/mcp": true, "oauth-authorization-server": true, "oauth-authorization-server/mcp": true,
		"openid-configuration": true, "openid-configuration/mcp": true,
		"oauth-protected-resource/other": false, "oauth-authorization-server/x/y": false, "security.txt": false, "": false, "x/../y": false,
	} {
		for s, want := range map[*apptest.Server]bool{on: there, off: false} {
			resp, body := do(t, s, "GET", "/.well-known/"+path, "", "", nil)
			if want != (resp.StatusCode == 200) || !want && resp.StatusCode != 404 && resp.StatusCode != 307 || strings.Contains(body, "<html") {
				t.Errorf("%s, switched on %v: %d %.80s", path, s == on, resp.StatusCode, body)
			}
			if want && !strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") {
				t.Errorf("%s: %s", path, resp.Header.Get("Content-Type"))
			}
		}
	}
	if resp, _ := do(t, off, "GET", "/.well-known", "", "", nil); resp.StatusCode != 404 {
		t.Error(resp.StatusCode)
	}
	resp, _ := do(t, on, "OPTIONS", "/mcp/token", "", "", http.Header{"Origin": {"https://claude.example"}, "Access-Control-Request-Method": {"POST"}})
	if resp.StatusCode != 204 || resp.Header.Get("Access-Control-Allow-Origin") != "*" || resp.Header.Get("Access-Control-Allow-Credentials") != "" {
		t.Errorf("%d %v", resp.StatusCode, resp.Header)
	}
}
