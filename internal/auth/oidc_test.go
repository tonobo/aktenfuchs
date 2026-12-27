package auth_test

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"maps"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/auth"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/dbtest"
)

// issuer is a small OpenID provider. Whoever arrives is logged in as claims.
type issuer struct {
	*httptest.Server
	mu        sync.Mutex
	claims    map[string]any
	challenge string
	nonce     string
}

func newIssuer(t *testing.T) *issuer {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	i := &issuer{}
	mux := http.NewServeMux()
	answer := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(v); err != nil {
			t.Error(err)
		}
	}
	b64 := base64.RawURLEncoding.EncodeToString
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, map[string]any{"issuer": i.URL, "authorization_endpoint": i.URL + "/auth", "token_endpoint": i.URL + "/token",
			"jwks_uri": i.URL + "/keys", "id_token_signing_alg_values_supported": []string{"RS256"}})
	})
	mux.HandleFunc("GET /keys", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, map[string]any{"keys": []any{map[string]any{"kty": "RSA", "alg": "RS256", "use": "sig", "kid": "k",
			"n": b64(key.N.Bytes()), "e": b64(big.NewInt(int64(key.E)).Bytes())}}})
	})
	mux.HandleFunc("GET /auth", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		i.mu.Lock()
		i.challenge, i.nonce = q.Get("code_challenge"), q.Get("nonce")
		i.mu.Unlock()
		http.Redirect(w, r, q.Get("redirect_uri")+"?"+url.Values{"code": {"c"}, "state": {q.Get("state")}}.Encode(), http.StatusFound)
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		i.mu.Lock()
		defer i.mu.Unlock()
		sum := sha256.Sum256([]byte(r.FormValue("code_verifier")))
		if i.challenge == "" || b64(sum[:]) != i.challenge {
			http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
			return
		}
		c := map[string]any{"iss": i.URL, "aud": "aktenfuchs", "exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(), "nonce": i.nonce}
		maps.Copy(c, i.claims)
		payload, err := json.Marshal(c)
		if err != nil {
			t.Error(err)
		}
		token := b64([]byte(`{"alg":"RS256","kid":"k"}`)) + "." + b64(payload)
		digest := sha256.Sum256([]byte(token))
		sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
		if err != nil {
			t.Error(err)
		}
		answer(w, map[string]any{"access_token": "a", "token_type": "Bearer", "id_token": token + "." + b64(sig)})
	})
	i.Server = httptest.NewServer(mux)
	t.Cleanup(i.Close)
	return i
}

func (i *issuer) set(fn func()) {
	i.mu.Lock()
	defer i.mu.Unlock()
	fn()
}

func (i *issuer) as(claims map[string]any) { i.set(func() { i.claims = claims }) }

// loginOIDC follows the redirects by hand and returns where the browser ends
// up and its session cookie.
func loginOIDC(t *testing.T, s *apptest.Server, next string, tamper func(callback *url.URL)) (location string, session *http.Cookie) {
	t.Helper()
	c := s.Anonymous()
	step := func(u string, cookies []*http.Cookie) *http.Response {
		r, err := http.NewRequest("GET", u, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, k := range cookies {
			r.AddCookie(k)
		}
		resp, err := c.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp
	}
	begin := step(s.URL+"/api/v1/auth/login?next="+url.QueryEscape(next), nil)
	for _, k := range begin.Cookies() {
		if n := len(k.Name) + len(k.Value); n > 4096 {
			t.Errorf("browsers drop the cookie %s with %d bytes", k.Name, n)
		}
	}
	at := step(begin.Header.Get("Location"), nil)
	callback, err := url.Parse(at.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	if tamper != nil {
		tamper(callback)
	}
	end := step(s.URL+callback.RequestURI(), begin.Cookies())
	for _, k := range end.Cookies() {
		if k.Name == auth.SessionCookie {
			session = k
		}
	}
	return end.Header.Get("Location"), session
}

func TestOIDC(t *testing.T) {
	t.Parallel()
	i := newIssuer(t)
	groups := map[string]config.GroupTarget{}
	s := apptest.New(t, apptest.Options{Config: func(c *config.Config) {
		c.BaseURL, c.OIDCIssuer, c.OIDCClientID, c.OIDCGroupsClaim = "http://docs.example.org", i.URL, "aktenfuchs", "groups"
		c.OIDCScopes, c.OIDCAdminGroup, c.OIDCGroupMap = []string{"openid"}, "admins", groups
	}})
	parents := s.Tenant("virtual", "Eltern")
	groups["parents"] = config.GroupTarget{Tenant: string(parents), Role: "viewer"}

	i.as(map[string]any{"sub": "1", "email": "Anna@example.org", "email_verified": true, "name": "Anna", "groups": []string{"parents", "admins"}})
	for range 2 { // the second login finds the same user
		loc, session := loginOIDC(t, s, "/inbox?x=1", nil)
		if loc != "/inbox?x=1" || session == nil || get(t, s, session) != 200 {
			t.Fatalf("location %q, session %v", loc, session)
		}
	}
	if got := dbtest.Get[string](s.Env, `select u.name || '|' || u.is_admin || '|' || m.role || '|' || m.state || '|' || (select count(*) from users)
		from users u join memberships m on m.user_id = u.id and m.tenant_id = $1`, parents); got != "Anna|true|viewer|pending|1" {
		t.Errorf("user = %s; groups must only invite", got)
	}

	// Somebody else claims Anna's address.
	i.as(map[string]any{"sub": "2", "email": "anna@example.org"})
	if loc, session := loginOIDC(t, s, "/", nil); loc != "/login?error=email_taken" || session != nil {
		t.Errorf("unverified address: %q %v", loc, session)
	}
	// An unverified address must not even make a new account: its real owner
	// would share it later.
	i.as(map[string]any{"sub": "5", "email": "victim@example.org", "email_verified": false})
	if loc, session := loginOIDC(t, s, "/", nil); loc != "/login?error=email_unverified" || session != nil {
		t.Errorf("new unverified address: %q %v", loc, session)
	}
	if n := dbtest.Get[int](s.Env, `select count(*) from users where email = 'victim@example.org'`); n != 0 {
		t.Error("the account was made anyway")
	}
	// A local user logs in with a verified address.
	ben := s.User("Ben")
	i.as(map[string]any{"sub": "3", "email": ben.Email, "email_verified": true})
	if _, session := loginOIDC(t, s, "/", nil); session == nil {
		t.Error("verified address was refused")
	}
	if id := dbtest.Get[string](s.Env, `select user_id::text from user_identities where subject = '3'`); id != string(ben.ID) {
		t.Errorf("linked to %s", id)
	}
	s.Exec(`update users set disabled_at = now() where id = $1`, ben.ID)
	if loc, _ := loginOIDC(t, s, "/", nil); loc != "/login?error=not_allowed" {
		t.Errorf("disabled: %q", loc)
	}
	i.as(map[string]any{"sub": "4"})
	if loc, _ := loginOIDC(t, s, "/", nil); loc != "/login?error=no_email" {
		t.Errorf("no email: %q", loc)
	}

	i.as(map[string]any{"sub": "1", "email": "anna@example.org"})
	for name, tamper := range map[string]func(*url.URL){
		"state": func(u *url.URL) { q := u.Query(); q.Set("state", "x"); u.RawQuery = q.Encode() },
		"error": func(u *url.URL) { u.RawQuery += "&error=access_denied" },
		"nonce": func(*url.URL) { i.set(func() { i.nonce = "other" }) },
		"pkce":  func(*url.URL) { i.set(func() { i.challenge = "other" }) },
	} {
		if loc, session := loginOIDC(t, s, "/", tamper); loc != "/login?error=login_failed" || session != nil {
			t.Errorf("%s: %q %v", name, loc, session)
		}
	}
	for _, next := range []string{"https://evil.example.com/", "//evil.example.com", `/\evil.example.com`, "inbox"} {
		if loc, _ := loginOIDC(t, s, next, nil); loc != "/" {
			t.Errorf("next=%q leads to %q", next, loc)
		}
	}
	// The longest request of an app that wants to be connected, see internal/mcp/oauth.
	connect := "/mcp/connect?request=q" + strings.Repeat("x", 2400)
	if loc, session := loginOIDC(t, s, connect, nil); loc != connect || session == nil {
		t.Errorf("back at %q", loc)
	}
}

func TestOIDCTrustsEmail(t *testing.T) {
	t.Parallel()
	i := newIssuer(t)
	s := apptest.New(t, apptest.Options{Config: func(c *config.Config) {
		c.BaseURL, c.OIDCIssuer, c.OIDCClientID, c.OIDCScopes, c.OIDCTrustEmail = "http://docs.example.org", i.URL, "aktenfuchs", []string{"openid"}, true
	}})
	i.as(map[string]any{"sub": "1", "email": "anna@example.org", "email_verified": false})
	if loc, session := loginOIDC(t, s, "/", nil); loc != "/" || session == nil {
		t.Errorf("trusted issuer: %q %v", loc, session)
	}
}

func TestIssuerDownDoesNotQueueLogins(t *testing.T) {
	t.Parallel()
	calls := 0
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.WriteHeader(http.StatusBadGateway)
	}))
	t.Cleanup(down.Close)
	s := apptest.New(t, apptest.Options{Config: func(c *config.Config) {
		c.BaseURL, c.OIDCIssuer, c.OIDCClientID = "http://docs.example.org", down.URL, "aktenfuchs"
	}})
	for range 3 {
		r := s.Anonymous().Request("GET", "/auth/login", nil, nil)
		_ = r.Body.Close()
		if loc := r.Header.Get("Location"); loc != "/login?error=login_failed" {
			t.Errorf("location %q", loc)
		}
	}
	if calls != 1 {
		t.Errorf("asked the issuer %d times", calls)
	}
}
