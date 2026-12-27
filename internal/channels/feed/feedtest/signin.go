package feedtest

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapserver"
	"github.com/emersion/go-imap/v2/imapserver/imapmemserver"
	"github.com/emersion/go-sasl"

	"aktenfuchs/internal/config"
)

// Password opens the mailboxes of a Provider that takes passwords.
const Password = "abcdefghijklmnop"

// Provider stands in for Google or Microsoft: pages to sign in, tokens, and a
// mail server that takes them by XOAUTH2.
type Provider struct {
	Client config.OAuthClient // for the configuration

	mu       sync.Mutex
	t        testing.TB
	scope    string
	users    map[string]*imapmemserver.User
	codes    map[string]grant
	refresh  map[string]string // token → address
	access   map[string]string
	refusal  string // error code of the token endpoint
	down     bool
	closed   bool   // IMAP is switched off
	Granted  string // scope the person allows, default all
	requests int    // at the token endpoint
}

type grant struct{ address, challenge, redirect string }

// NewProvider starts one with mailboxes for the addresses. Google sends no new
// refresh token when it renews, Microsoft does.
func NewProvider(t testing.TB, microsoft bool, addresses ...string) *Provider {
	t.Helper()
	p := &Provider{t: t, scope: "https://mail.google.com/", users: map[string]*imapmemserver.User{}, codes: map[string]grant{},
		refresh: map[string]string{}, access: map[string]string{}}
	if microsoft {
		p.scope = "https://outlook.office.com/IMAP.AccessAsUser.All"
	}
	for _, a := range addresses {
		p.users[a] = imapmemserver.NewUser(a, Password)
		for _, box := range []string{"INBOX", "Rechnungen"} {
			if err := p.users[a].Create(box, nil); err != nil {
				t.Fatal(err)
			}
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /authorize", p.authorize)
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) { p.token(w, r, microsoft) })
	web := httptest.NewServer(mux)
	t.Cleanup(web.Close)

	cert := NewCert(t, false)
	srv := imapserver.New(&imapserver.Options{
		NewSession: func(*imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
			return &session{provider: p}, nil, nil
		},
		Caps: imap.CapSet{imap.CapIMAP4rev1: {}, imap.CapSASLIR: {}}, Logger: log.New(io.Discard, "", 0),
	})
	l, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert.TLS}})
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })
	host, port, _ := net.SplitHostPort(l.Addr().String())
	n, _ := strconv.Atoi(port)
	p.Client = config.OAuthClient{ID: "client", Secret: "client-secret",
		ForTests: &config.OAuthStandIn{AuthURL: web.URL + "/authorize", TokenURL: web.URL + "/token", Host: host, Port: n, Pin: cert.Pin}}
	return p
}

// authorize lets everybody in as the hinted user.
func (p *Provider) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("client_id") != "client" || q.Get("code_challenge_method") != "S256" || q.Get("state") == "" || q.Get("response_type") != "code" ||
		!strings.Contains(q.Get("scope"), p.scope) {
		p.t.Errorf("sign-in with %v", q)
	}
	code := rand.Text()
	p.mu.Lock()
	p.codes[code] = grant{q.Get("login_hint"), q.Get("code_challenge"), q.Get("redirect_uri")}
	p.mu.Unlock()
	http.Redirect(w, r, q.Get("redirect_uri")+"?"+url.Values{"code": {code}, "state": {q.Get("state")}}.Encode(), http.StatusFound)
}

func (p *Provider) token(w http.ResponseWriter, r *http.Request, rotate bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.requests++
	refuse := func(code string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": code, "error_description": "AADSTS1: about somebody@example.org"})
	}
	if p.down {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	if p.refusal != "" {
		refuse(p.refusal)
		return
	}
	if r.PostFormValue("client_id") != "client" || r.PostFormValue("client_secret") != "client-secret" {
		refuse("invalid_client")
		return
	}
	var address, refresh string
	switch r.PostFormValue("grant_type") {
	case "authorization_code":
		g, ok := p.codes[r.PostFormValue("code")]
		delete(p.codes, r.PostFormValue("code"))
		sum := sha256.Sum256([]byte(r.PostFormValue("code_verifier")))
		if !ok || g.redirect != r.PostFormValue("redirect_uri") || g.challenge != base64.RawURLEncoding.EncodeToString(sum[:]) {
			refuse("invalid_grant")
			return
		}
		address, refresh = g.address, "refresh-"+rand.Text()
	case "refresh_token":
		old := r.PostFormValue("refresh_token")
		var ok bool
		if address, ok = p.refresh[old]; !ok {
			refuse("invalid_grant")
			return
		}
		if rotate {
			refresh = "refresh-" + rand.Text()
		}
	}
	scope := p.scope
	if p.Granted != "" {
		scope = p.Granted
	}
	access := "access-" + rand.Text()
	p.access[access] = address
	out := map[string]any{"access_token": access, "token_type": "Bearer", "expires_in": 3599, "scope": scope}
	if refresh != "" {
		p.refresh[refresh] = address
		out["refresh_token"] = refresh
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

// User is the mailbox of an address.
func (p *Provider) User(address string) *imapmemserver.User { return p.users[address] }

// Add puts a mail into a folder.
func (p *Provider) Add(address, folder, body string, at time.Time) {
	p.t.Helper()
	if _, err := p.users[address].Append(folder, literal{strings.NewReader(body)}, &imap.AppendOptions{Time: at}); err != nil {
		p.t.Fatal(err)
	}
}

// Forget ends the access tokens, as time does.
func (p *Provider) Forget() { p.change(func() { clear(p.access) }) }

// Withdraw ends all sign-ins, as people do in their account.
func (p *Provider) Withdraw() { p.change(func() { clear(p.access); clear(p.refresh) }) }

// Refuse makes the token endpoint answer with an error; empty: no more.
func (p *Provider) Refuse(code string) { p.change(func() { p.refusal = code }) }

// Down switches the token endpoint off or on.
func (p *Provider) Down(down bool) { p.change(func() { p.down = down }) }

// Close switches IMAP off or on, for all.
func (p *Provider) Close(closed bool) { p.change(func() { p.closed = closed }) }

// Requests counts those at the token endpoint.
func (p *Provider) Requests() (n int) { p.change(func() { n = p.requests }); return n }

func (p *Provider) change(fn func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	fn()
}

type literal struct{ *strings.Reader }

func (l literal) Size() int64 { return l.Reader.Size() }

type session struct {
	*imapmemserver.UserSession // nil before the login
	provider                   *Provider
}

func (s *session) Close() error { return s.UserSession.Close() }

func (s *session) Login(user, password string) error {
	u := s.provider.users[user]
	if u == nil || u.Login(user, password) != nil {
		return imapserver.ErrAuthFailed
	}
	s.UserSession = imapmemserver.NewUserSession(u)
	return nil
}

func (s *session) AuthenticateMechanisms() []string { return []string{"XOAUTH2", "PLAIN"} }

func (s *session) Authenticate(mech string) (sasl.Server, error) {
	if mech == "PLAIN" {
		return sasl.NewPlainServer(func(_, user, password string) error { return s.Login(user, password) }), nil
	}
	return &xoauth2{session: s}, nil
}

// xoauth2 behaves as Google describes it: a refusal is a challenge with the
// reason first, and NO only after the answer.
type xoauth2 struct {
	session *session
	refused bool
}

func (x *xoauth2) Next(response []byte) (challenge []byte, done bool, err error) {
	if x.refused {
		return nil, false, imapserver.ErrAuthFailed
	}
	user, ok := strings.CutPrefix(string(response), "user=")
	user, token, ok2 := strings.Cut(user, "\x01auth=Bearer ")
	token, ok3 := strings.CutSuffix(token, "\x01\x01")
	if !ok || !ok2 || !ok3 {
		return nil, false, errors.New("this is no XOAUTH2")
	}
	p := x.session.provider
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || p.access[token] == "" || p.access[token] != user || p.users[user] == nil {
		x.refused = true
		return []byte(`{"status":"401","schemes":"bearer","scope":"` + p.scope + `"}`), false, nil
	}
	x.session.UserSession = imapmemserver.NewUserSession(p.users[user])
	return nil, true, nil
}

// SignIn returns the refresh token of a new sign-in.
func (p *Provider) SignIn(address string) (refresh string) {
	refresh = "refresh-" + rand.Text()
	p.change(func() { p.refresh[refresh] = address })
	return refresh
}
