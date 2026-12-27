package feedtest

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
)

const mailScope = "urn:ietf:params:oauth:scope:mail"

// MailServer stands in for a mail server that signs people in by itself and
// speaks JMAP. Each new refresh token ends the one before.
type MailServer struct {
	Host string // with the port
	Pin  string

	mu       sync.Mutex
	t        testing.TB
	url      string
	accounts map[string]string // id → name
	clients  map[string]string // id → redirect address
	codes    map[string]grant
	refresh  string
	access   string
	requests int
	renewing func()
	// Change edits the metadata before it is sent.
	change func(map[string]any)
	// session edits the JMAP session.
	session func(map[string]any)
	issuer  string // in the redirect, default its own; "-": none
}

// NewMailServer starts one where everybody who signs in opens the accounts, by
// id. The one called "main" is that of the person.
func NewMailServer(t testing.TB, accounts map[string]string) *MailServer {
	t.Helper()
	s := &MailServer{t: t, accounts: accounts, clients: map[string]string{}, codes: map[string]grant{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", s.metadata)
	mux.HandleFunc("POST /register", s.register)
	mux.HandleFunc("GET /authorize", s.authorize)
	mux.HandleFunc("POST /token", s.token)
	mux.HandleFunc("GET /.well-known/jmap", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/jmap/session", http.StatusTemporaryRedirect)
	})
	mux.HandleFunc("GET /jmap/session", s.jmap)
	mux.HandleFunc("POST /jmap", s.call)
	cert := NewCert(t, false)
	web := httptest.NewUnstartedServer(mux)
	web.TLS = &tls.Config{Certificates: []tls.Certificate{cert.TLS}}
	web.StartTLS()
	t.Cleanup(web.Close)
	s.url, s.Host, s.Pin = web.URL, strings.TrimPrefix(web.URL, "https://"), cert.Pin
	return s
}

// Know lets a client in that describes itself at an address of its own.
func (s *MailServer) Know(id, redirect string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.clients[id] = redirect
}

func answer(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *MailServer) metadata(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := map[string]any{"issuer": s.url, "authorization_endpoint": s.url + "/authorize", "token_endpoint": s.url + "/token",
		"registration_endpoint": s.url + "/register", "scopes_supported": []string{"openid", "offline_access", mailScope},
		"code_challenge_methods_supported": []string{"S256"}, "authorization_response_iss_parameter_supported": true}
	if s.change != nil {
		s.change(m)
	}
	answer(w, http.StatusOK, m)
}

func (s *MailServer) register(w http.ResponseWriter, r *http.Request) {
	var in struct {
		RedirectURIs []string `json:"redirect_uris"`
		Method       string   `json:"token_endpoint_auth_method"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil || len(in.RedirectURIs) != 1 || in.Method != "none" {
		s.t.Errorf("registration %+v: %v", in, err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	id := "client-" + rand.Text()
	s.clients[id] = in.RedirectURIs[0]
	answer(w, http.StatusCreated, map[string]any{"client_id": id, "token_endpoint_auth_method": "none"})
}

func (s *MailServer) authorize(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	q := r.URL.Query()
	back := q.Get("redirect_uri")
	if s.clients[q.Get("client_id")] != back || back == "" {
		answer(w, http.StatusBadRequest, map[string]string{"error": "invalid_client"})
		return
	}
	if q.Get("code_challenge_method") != "S256" || q.Get("state") == "" || q.Get("response_type") != "code" || q.Get("scope") != mailScope+" offline_access" {
		s.t.Errorf("sign-in with %v", q)
	}
	code := rand.Text()
	s.codes[code] = grant{q.Get("client_id"), q.Get("code_challenge"), back}
	out := url.Values{"code": {code}, "state": {q.Get("state")}, "iss": {s.url}}
	if s.issuer != "" {
		out.Set("iss", s.issuer)
	}
	if s.issuer == "-" {
		out.Del("iss")
	}
	http.Redirect(w, r, back+"?"+out.Encode(), http.StatusFound)
}

func (s *MailServer) token(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests++
	refuse := func(code string) { answer(w, http.StatusBadRequest, map[string]string{"error": code}) }
	if s.clients[r.PostFormValue("client_id")] == "" {
		refuse("invalid_client")
		return
	}
	switch r.PostFormValue("grant_type") {
	case "authorization_code":
		g, ok := s.codes[r.PostFormValue("code")]
		delete(s.codes, r.PostFormValue("code"))
		sum := sha256.Sum256([]byte(r.PostFormValue("code_verifier")))
		if !ok || g.address != r.PostFormValue("client_id") || g.redirect != r.PostFormValue("redirect_uri") || g.challenge != base64.RawURLEncoding.EncodeToString(sum[:]) {
			refuse("invalid_grant")
			return
		}
	default:
		if s.refresh == "" || r.PostFormValue("refresh_token") != s.refresh {
			s.refresh, s.access = "", "" // as servers do that notice a second use
			refuse("invalid_grant")
			return
		}
	}
	if s.renewing != nil && r.PostFormValue("grant_type") == "refresh_token" {
		s.renewing()
	}
	s.access, s.refresh = "access-"+rand.Text(), "refresh-"+rand.Text()
	answer(w, http.StatusOK, map[string]any{"access_token": s.access, "refresh_token": s.refresh, "token_type": "Bearer", "expires_in": 3600})
}

func (s *MailServer) allowed(w http.ResponseWriter, r *http.Request) bool {
	if s.access == "" || r.Header.Get("Authorization") != "Bearer "+s.access {
		w.WriteHeader(http.StatusUnauthorized)
		return false
	}
	return true
}

func (s *MailServer) jmap(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.allowed(w, r) {
		return
	}
	const mail = "urn:ietf:params:jmap:mail"
	accounts := map[string]any{"files": map[string]any{"name": "Dateien", "accountCapabilities": map[string]any{}}}
	for id, name := range s.accounts {
		accounts[id] = map[string]any{"name": name, "accountCapabilities": map[string]any{mail: map[string]any{}}}
	}
	out := map[string]any{"username": s.accounts["main"], "apiUrl": s.url + "/jmap", "downloadUrl": s.url + "/blob/{accountId}/{blobId}/{name}?accept={type}",
		"primaryAccounts": map[string]string{mail: "main"}, "accounts": accounts}
	if s.session != nil {
		s.session(out)
	}
	answer(w, http.StatusOK, out)
}

// call answers Mailbox/get; the folder says whose mailbox it is.
func (s *MailServer) call(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.allowed(w, r) {
		return
	}
	var in struct {
		MethodCalls [][]json.RawMessage `json:"methodCalls"`
	}
	var args struct {
		AccountID string `json:"accountId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil || len(in.MethodCalls) != 1 || json.Unmarshal(in.MethodCalls[0][1], &args) != nil {
		s.t.Errorf("jmap call: %v", err)
		return
	}
	answer(w, http.StatusOK, map[string]any{"methodResponses": []any{[]any{"Mailbox/get", map[string]any{"list": []any{
		map[string]any{"id": "in", "name": "Inbox", "role": "inbox"}, map[string]any{"id": "own", "name": "Ordner von " + s.accounts[args.AccountID]},
	}}, "0"}}})
}

func (s *MailServer) locked(fn func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn()
}

// Metadata changes what the server says about itself.
func (s *MailServer) Metadata(change func(map[string]any)) { s.locked(func() { s.change = change }) }

// Session changes the JMAP session.
func (s *MailServer) Session(change func(map[string]any)) { s.locked(func() { s.session = change }) }

// Issuer sets iss in the redirect; "-" leaves it out.
func (s *MailServer) Issuer(iss string) { s.locked(func() { s.issuer = iss }) }

// Remove takes an account away from who signs in.
func (s *MailServer) Remove(id string) { s.locked(func() { delete(s.accounts, id) }) }

// Expire ends the access token before its time.
func (s *MailServer) Expire() { s.locked(func() { s.access = "" }) }

// Withdraw ends the sign-in.
func (s *MailServer) Withdraw() { s.locked(func() { s.access, s.refresh = "", "" }) }

// ForgetClients loses all registrations.
func (s *MailServer) ForgetClients() { s.locked(func() { clear(s.clients) }) }

// Clients counts the registrations.
func (s *MailServer) Clients() (n int) { s.locked(func() { n = len(s.clients) }); return n }

// Requests counts those at the token endpoint.
func (s *MailServer) Requests() (n int) { s.locked(func() { n = s.requests }); return n }

// WhileRenewing calls f before each answer with new tokens.
func (s *MailServer) WhileRenewing(f func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.renewing = f
}
