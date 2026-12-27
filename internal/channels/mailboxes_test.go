package channels_test

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/channels"
	"aktenfuchs/internal/channels/feed/feedtest"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/mail"
	"aktenfuchs/internal/model"
)

const annaMail = "anna@example.org"

// names answers lookups from memory.
type names struct {
	mx  map[string]string
	srv map[string]string // _imaps._tcp.domain. → host:port
	ip  map[string]string
	n   int
}

func (d *names) LookupMX(_ context.Context, name string) ([]*net.MX, error) {
	d.n++
	if h := d.mx[name]; h != "" {
		return []*net.MX{{Host: h}}, nil
	}
	return nil, &net.DNSError{IsNotFound: true}
}

func (d *names) LookupSRV(_ context.Context, service, proto, name string) (string, []*net.SRV, error) {
	h, p, err := net.SplitHostPort(d.srv["_"+service+"._"+proto+"."+name])
	if err != nil {
		return "", nil, &net.DNSError{IsNotFound: true}
	}
	return "", []*net.SRV{{Target: h, Port: netip.MustParseAddrPort("0.0.0.0:" + p).Port()}}, nil
}

func (d *names) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	if ip := d.ip[host]; ip != "" {
		return []netip.Addr{netip.MustParseAddr(ip)}, nil
	}
	return nil, &net.DNSError{IsNotFound: true}
}

func startWith(t *testing.T, dns *names, change func(*config.Config)) *apptest.Server {
	return apptest.New(t, apptest.Options{Modules: []func(*app.App) error{channels.RegisterWith(dns)}, Config: change})
}

func TestFindProvider(t *testing.T) {
	t.Parallel()
	dns := &names{
		mx: map[string]string{"firma.example.": "aspmx.l.google.com.", "amt.example.": "amt-example.mail.protection.outlook.com.",
			"trick.example.": "protection.outlook.com.evil.example.", "xn--mller-kva.example.": "in1-smtp.messagingengine.com."},
		srv: map[string]string{"_imaps._tcp.haus.example.": "mail.haus.example.:993", "_imap._tcp.alt.example.": "alt.example.:143",
			"_imap._tcp.clear.example.": "alt.example.:1143", "_imaps._tcp.none.example.": ".:0",
			"_imaps._tcp.innen.example.": "db.innen.example.:993", "_imaps._tcp.lost.example.": "lost.example.:993"},
		ip: map[string]string{"mail.haus.example.": "9.9.9.9", "alt.example.": "9.9.9.10", "db.innen.example.": "10.0.0.5"},
	}
	s := startWith(t, dns, nil)
	a := s.As(s.User("Anna"))
	for address, want := range map[string]mail.Found{
		"Anna@Gmail.com":     {Provider: "gmail", Host: "imap.gmail.com", Port: 993},
		"a@hotmail.co.uk":    {Provider: "outlook", Host: "outlook.office365.com", Port: 993},
		"a@gmx.de":           {Provider: "gmx", Host: "imap.gmx.net", Port: 993},
		"a@gmx.com":          {Provider: "gmx", Host: "imap.gmx.com", Port: 993},
		"a@t-online.de":      {Provider: "tonline", Host: "secureimap.t-online.de", Port: 993},
		"a@firma.example":    {Provider: "gmail", Host: "imap.gmail.com", Port: 993, Own: true},
		"a@amt.example":      {Provider: "outlook", Host: "outlook.office365.com", Port: 993, Own: true},
		"a@müller.example":   {Provider: "fastmail", Host: "imap.fastmail.com", Port: 993, Own: true},
		"a@haus.example":     {Provider: "other", Host: "mail.haus.example", Port: 993, Own: true},
		"a@alt.example":      {Provider: "other", Host: "alt.example", Port: 143, Own: true},
		"a@trick.example":    {Own: true},
		"a@clear.example":    {Own: true}, // another port without TLS is none of ours
		"a@none.example":     {Own: true},
		"a@innen.example":    {Own: true}, // tells nobody what our network has
		"a@lost.example":     {Own: true},
		"a@unknown.example":  {Own: true},
		"a@mail.live.com.tr": {Own: true},
	} {
		var got mail.Found
		if status, code := a.JSON("POST", "/mailboxes/find", object{"address": address}, &got); status != http.StatusOK || got != want {
			t.Errorf("%s: %d %s %+v, want %+v", address, status, code, got, want)
		}
	}
	before := dns.n
	a.JSON("POST", "/mailboxes/find", object{"address": "b@web.de"}, nil)
	if dns.n != before {
		t.Error("a known domain was looked up")
	}
	for _, address := range []string{"", "anna", "@gmail.com", "a@", "a@localhost", "a b@gmail.com", "a@10.0.0.1", "a@-x-.example"} {
		if status, _ := a.JSON("POST", "/mailboxes/find", object{"address": address}, nil); status != http.StatusUnprocessableEntity {
			t.Errorf("%q: %d", address, status)
		}
	}
	if status, _ := s.Anonymous().JSON("POST", "/mailboxes/find", object{"address": "a@web.de"}, nil); status != http.StatusUnauthorized {
		t.Errorf("without login: %d", status)
	}
}

func letter(id int, attachment bool) string {
	head := "From: shop@example.org\r\nTo: anna@example.org\r\nSubject: Mail\r\nMessage-ID: <" + string(rune('a'+id)) + "@example.org>\r\nMIME-Version: 1.0\r\n"
	if !attachment {
		return head + "Content-Type: text/plain\r\n\r\nHallo\r\n"
	}
	return head + "Content-Type: multipart/mixed; boundary=x\r\n\r\n--x\r\nContent-Type: text/plain\r\n\r\nHallo\r\n--x\r\n" +
		"Content-Type: application/pdf\r\nContent-Disposition: attachment; filename=\"r.pdf\"\r\n\r\n%PDF-1.4\r\n--x--\r\n"
}

// browser goes to the provider and comes back; forge may change the way back.
func browser(t *testing.T, c *apptest.Client, body object, forge func(q url.Values)) *url.URL {
	t.Helper()
	back, cookie := goAndReturn(t, c, body)
	q := back.Query()
	if forge != nil {
		forge(q)
	}
	return land(t, c, "/api/v1/mailboxes/callback?"+q.Encode(), cookie)
}

func land(t *testing.T, c *apptest.Client, path, cookie string) *url.URL {
	t.Helper()
	// As a browser that another site has sent here.
	header := http.Header{"Sec-Fetch-Site": {"cross-site"}, "Sec-Fetch-Mode": {"navigate"}}
	if cookie != "" {
		header.Set("Cookie", cookie)
	}
	resp := c.Raw("GET", path, nil, header)
	defer func() { _ = resp.Body.Close() }()
	to, err := resp.Location()
	if err != nil {
		t.Fatalf("status %d: %v", resp.StatusCode, err)
	}
	if !strings.HasPrefix(to.Path, "/settings/channels/") || to.Host != strings.TrimPrefix(c.URL, "http://") {
		t.Errorf("the way ends at %s", to)
	}
	return to
}

func goAndReturn(t *testing.T, c *apptest.Client, body object) (back *url.URL, cookie string) {
	t.Helper()
	b, _ := model.MarshalJSON(body)
	resp := c.Request("POST", "/mailboxes/sign-in", strings.NewReader(string(b)), nil)
	defer func() { _ = resp.Body.Close() }()
	var out struct{ URL string }
	text, _ := io.ReadAll(resp.Body)
	if err := json.Unmarshal(text, &out); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("sign-in: %d %s", resp.StatusCode, text)
	}
	for _, x := range resp.Cookies() {
		if x.Name == "af_mailbox" {
			if !x.HttpOnly || x.SameSite != http.SameSiteLaxMode || strings.Contains(x.Value, annaMail) {
				t.Errorf("cookie %+v", x)
			}
			cookie = x.Name + "=" + x.Value
		}
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	page, err := client.Get(out.URL)
	if err != nil {
		t.Fatal(err)
	}
	_ = page.Body.Close()
	if back, err = page.Location(); err != nil {
		t.Fatal(err)
	}
	if want := "http://localhost/api/v1/mailboxes/callback"; back.Scheme+"://"+back.Host+back.Path != want {
		t.Errorf("redirect address %s", back)
	}
	return back, cookie
}

type loginAnswer struct {
	ID, Provider, Username, Auth, Detail string
	Problem                              *string
}

func TestSignInWithProvider(t *testing.T) {
	t.Parallel()
	for _, auth := range []string{"google", "microsoft"} {
		t.Run(auth, func(t *testing.T) {
			t.Parallel()
			p := feedtest.NewProvider(t, auth == "microsoft", annaMail)
			p.Add(annaMail, "Rechnungen", letter(0, true), time.Now().AddDate(0, 0, -3))
			p.Add(annaMail, "Rechnungen", letter(1, false), time.Now().AddDate(0, 0, -4))
			p.Add(annaMail, "Rechnungen", letter(2, true), time.Now().AddDate(0, 0, -90))
			s := startWith(t, &names{}, func(c *config.Config) {
				if auth == "google" {
					c.Google = p.Client
				} else {
					c.Microsoft = p.Client
				}
			})
			anna, ben := s.User("Anna"), s.User("Ben")
			a, b := s.As(anna), s.As(ben)
			to := browser(t, a, object{"auth": auth, "address": annaMail}, nil)
			id := to.Query().Get("login")
			if id == "" || to.Path != "/settings/channels/new" {
				t.Fatalf("back at %s", to)
			}
			stored := dbtest.Get[string](s.Env, `select config::text || encode(token, 'escape') from mailbox_logins`)
			if strings.Contains(stored, "access-") || strings.Contains(stored, "refresh-") {
				t.Error("tokens are stored in clear")
			}
			path := "/mailboxes/" + id
			if l := apptest.Get[loginAnswer](a, path); l.Username != annaMail || l.Auth != auth {
				t.Errorf("%+v", l)
			}
			// Nobody else can use the login, and it is not named as somebody's.
			for _, r := range []struct {
				method, path string
				body         any
			}{{"GET", path, nil}, {"GET", path + "/folders", nil}, {"POST", path + "/folders", object{"name": "x"}}, {"POST", path + "/preview", object{"folder": "INBOX", "sinceDays": 30}}} {
				if status, _ := b.JSON(r.method, r.path, r.body, nil); status != http.StatusNotFound {
					t.Errorf("ben %s %s: %d", r.method, r.path, status)
				}
			}
			if status, _ := b.JSON("POST", "/channels", object{"tenantId": ben.Tenant, "kind": "imap", "name": "x", "login": id}, nil); status != http.StatusUnprocessableEntity {
				t.Errorf("ben makes a channel of it: %d", status)
			}
			dbtest.CheckIsolation(s.Env)

			folders := apptest.Get[model.Page[mail.Folder]](a, path+"/folders").Items
			if len(folders) != 2 || folders[0].Role != "inbox" || folders[1].Name != "Rechnungen" || *folders[1].Mails != 3 {
				t.Errorf("%+v", folders)
			}
			for range 2 { // again is fine
				if status, code := a.JSON("POST", path+"/folders", object{"name": "Belege"}, nil); status != http.StatusNoContent {
					t.Errorf("create folder: %d %s", status, code)
				}
			}
			var look mail.Preview
			for days, want := range map[int]mail.Preview{30: {Mails: 2, WithAttachments: 1}, 0: {Mails: 3, WithAttachments: 2}} {
				if status, code := a.JSON("POST", path+"/preview", object{"folder": "Rechnungen", "sinceDays": days}, &look); status != http.StatusOK || !reflect.DeepEqual(look, want) {
					t.Errorf("%d days: %d %s %+v", days, status, code, look)
				}
			}
			if status, _ := a.JSON("POST", path+"/preview", object{"folder": "Weg", "sinceDays": 30}, nil); status != http.StatusConflict {
				t.Errorf("no such folder: %d", status)
			}

			var c model.Channel
			body := object{"tenantId": anna.Tenant, "kind": "imap", "name": "Post", "login": id,
				"config": object{"folder": "Rechnungen", "host": "evil.example", "username": "x"}}
			if status, code := a.JSON("POST", "/channels", body, &c); status != http.StatusCreated {
				t.Fatalf("create: %d %s", status, code)
			}
			if c.Config["host"] != "127.0.0.1" || c.Config["username"] != annaMail || c.Config["auth"] != auth || c.Config["folder"] != "Rechnungen" || c.Config["hasPassword"] != false {
				t.Errorf("%v", c.Config)
			}
			if status, _ := a.JSON("POST", "/channels", body, nil); status != http.StatusUnprocessableEntity {
				t.Errorf("used twice: %d", status)
			}
			one := "/channels/" + string(c.ID)
			var test struct{ OK bool }
			if status, _ := a.JSON("POST", one+"/test", nil, &test); status != http.StatusOK || !test.OK {
				t.Errorf("test: %d %+v", status, test)
			}

			// The page may change the folder, but nobody the server that gets the tokens.
			c.Config["folder"] = "INBOX"
			if status, code := a.JSON("PATCH", one, object{"config": c.Config}, &c); status != http.StatusOK || c.Config["auth"] != auth || c.Config["folder"] != "INBOX" {
				t.Errorf("change: %d %s %v", status, code, c.Config)
			}
			for k, v := range (object{"host": "evil.example", "port": 1, "username": "ben@example.org", "password": "geheim", "certSha256": strings.Repeat("ab", 32)}) {
				conf := object{}
				for x, y := range c.Config {
					conf[x] = y
				}
				conf[k] = v
				if status, _ := a.JSON("PATCH", one, object{"config": conf}, nil); status != http.StatusUnprocessableEntity {
					t.Errorf("%s: %d", k, status)
				}
			}
			if status, _ := a.JSON("POST", one+"/test", nil, &test); status != http.StatusOK || !test.OK {
				t.Errorf("after the change: %d %+v", status, test)
			}
		})
	}
}

func TestSignInAgain(t *testing.T) {
	t.Parallel()
	p := feedtest.NewProvider(t, false, annaMail, "ben@example.org")
	s := startWith(t, &names{}, func(c *config.Config) { c.Google = p.Client })
	anna, carl := s.User("Anna"), s.User("Carl")
	shop := s.Tenant("business", "Laden")
	s.Member(shop, anna.ID, "admin", "active")
	s.Member(shop, carl.ID, "admin", "active")
	a := s.As(anna)
	id := browser(t, a, object{"auth": "google", "address": annaMail}, nil).Query().Get("login")
	var c model.Channel
	if status, code := a.JSON("POST", "/channels", object{"tenantId": shop, "kind": "imap", "name": "Post", "login": id}, &c); status != http.StatusCreated {
		t.Fatalf("%d %s", status, code)
	}
	one := "/channels/" + string(c.ID)
	s.Exec(`update channels set state = '{"last": 7}'`)
	type answer struct {
		OK      bool
		Problem string
	}
	test := func(problem string) {
		t.Helper()
		var out answer
		a.JSON("POST", one+"/test", nil, &out)
		if out.OK != (problem == "") || out.Problem != problem {
			t.Errorf("%+v, want %q", out, problem)
		}
		got := apptest.Get[model.Channel](a, one).Problem
		if (got == nil) != (problem == "") || got != nil && *got != problem {
			t.Errorf("problem of the channel %v, want %q", got, problem)
		}
	}
	test("")
	p.Forget() // a token that ends before its time is renewed
	test("")
	p.Close(true)
	test("mailbox_refused")
	p.Close(false)
	p.Forget()
	p.Refuse("invalid_client")
	test("operator")
	p.Refuse("")
	p.Down(true)
	var out answer
	if a.JSON("POST", one+"/test", nil, &out); out.OK || out.Problem != "" {
		t.Errorf("Google is down: %+v", out)
	}
	p.Down(false)
	test("") // none of these has ended the sign-in
	p.Withdraw()
	test("login_expired")
	n := p.Requests()
	test("login_expired")
	if p.Requests() != n {
		t.Error("an ended sign-in is tried again")
	}

	// Another mailbox is another channel. Anna has used up her tries.
	a = s.As(carl)
	to := browser(t, a, object{"auth": "google", "address": "ben@example.org"}, nil)
	if status, _ := a.JSON("PATCH", one, object{"login": to.Query().Get("login")}, nil); status != http.StatusUnprocessableEntity {
		t.Errorf("other mailbox: %d", status)
	}
	to = browser(t, a, object{"auth": "google", "channelId": c.ID, "address": "ignored@example.org"}, nil)
	if to.Path != "/settings"+one {
		t.Errorf("back at %s", to)
	}
	if status, code := a.JSON("PATCH", one, object{"login": to.Query().Get("login")}, &c); status != http.StatusOK || c.Problem != nil || c.LastError != nil {
		t.Fatalf("%d %s %+v", status, code, c)
	}
	test("")
	if state := dbtest.Get[int](s.Env, `select (state ->> 'last')::int from channels where id = $1`, c.ID); state != 7 {
		t.Errorf("the place in the mailbox is lost: %d", state)
	}
	if status, _ := s.As(s.User("Ben")).JSON("POST", "/mailboxes/sign-in", object{"auth": "google", "channelId": c.ID}, nil); status != http.StatusNotFound {
		t.Errorf("ben signs in for Anna's channel: %d", status)
	}
}

func TestSignInGoesWrong(t *testing.T) {
	t.Parallel()
	p := feedtest.NewProvider(t, false, annaMail)
	s := startWith(t, &names{}, func(c *config.Config) { c.Google = p.Client })
	anna, ben := s.User("Anna"), s.User("Ben")
	a := s.As(anna)
	in := object{"auth": "google", "address": annaMail}
	want := func(name string, to *url.URL, reason string) {
		t.Helper()
		if q := to.Query(); q.Get("signin") != reason || q.Get("login") != "" {
			t.Errorf("%s: %s, want %s", name, to, reason)
		}
	}
	want("state", browser(t, a, in, func(q url.Values) { q.Set("state", "x") }), "late")
	want("cancelled", browser(t, a, in, func(q url.Values) { q.Del("code"); q.Set("error", "access_denied") }), "cancelled")
	want("code", browser(t, a, in, func(q url.Values) { q.Set("code", "x") }), "failed")
	want("no cookie", land(t, a, "/api/v1/mailboxes/callback?code=x&state=y", ""), "late")

	want("not logged in", land(t, s.Anonymous(), "/api/v1/mailboxes/callback?code=x&state=y", ""), "late")

	back, cookie := goAndReturn(t, a, in)
	path := "/api/v1/mailboxes/callback?" + back.RawQuery
	want("another person", land(t, s.As(ben), path, cookie), "late")
	want("another session of hers", land(t, s.As(anna), path, cookie), "late")

	p.Granted = "openid"
	want("scope", browser(t, a, in, nil), "scope")
	p.Granted = ""
	p.Refuse("invalid_client")
	want("operator", browser(t, a, in, nil), "operator")
	p.Refuse("")
	p.Close(true)
	want("IMAP off", browser(t, s.As(ben), in, nil), "mailbox")
	if n := dbtest.Get[int](s.Env, `select count(*) from mailbox_logins`); n != 0 {
		t.Errorf("%d logins are kept", n)
	}
	for _, body := range []object{{"auth": "microsoft", "address": annaMail}, {"auth": "x", "address": annaMail}} {
		if status, _ := s.As(ben).JSON("POST", "/mailboxes/sign-in", body, nil); status != http.StatusConflict {
			t.Errorf("%v: %d", body, status)
		}
	}
	if status, _ := s.As(ben).JSON("POST", "/mailboxes/sign-in", object{"auth": "google", "address": "anna"}, nil); status != http.StatusUnprocessableEntity {
		t.Errorf("no address: %d", status)
	}
	guide := a.Request("GET", "/mailboxes/guide", nil, nil)
	text, _ := io.ReadAll(guide.Body)
	_ = guide.Body.Close()
	if !strings.Contains(string(text), "http://localhost/api/v1/mailboxes/callback") || strings.Contains(string(text), "akten.example.org") {
		t.Errorf("the guide does not name this instance: %.80s", text)
	}
	ways := apptest.Get[struct{ SignIn map[string]bool }](a, "/mailboxes").SignIn
	if !ways["google"] || ways["microsoft"] {
		t.Errorf("%v", ways)
	}
}

func TestLoginWithPassword(t *testing.T) {
	t.Parallel()
	p := feedtest.NewProvider(t, false, annaMail)
	at := p.Client.ForTests
	s := startWith(t, &names{}, nil)
	anna := s.User("Anna")
	s.Exec(`update users set is_admin = true where id = $1`, anna.ID)
	a := s.As(anna)
	conf := func(password string) object {
		return object{"provider": "other", "kind": "imap", "config": object{"host": at.Host, "port": at.Port, "username": annaMail, "password": password, "certSha256": at.Pin, "allowLocal": true}}
	}
	var l loginAnswer
	if status, code := a.JSON("POST", "/mailboxes/login", conf("falsch"), &l); status != http.StatusOK || l.ID != "" || l.Problem == nil || *l.Problem != "login_refused" {
		t.Fatalf("%d %s %+v", status, code, l)
	}
	l = loginAnswer{}
	if status, code := a.JSON("POST", "/mailboxes/login", conf(feedtest.Password), &l); status != http.StatusOK || l.ID == "" || l.Problem != nil {
		t.Fatalf("%d %s %+v", status, code, l)
	}
	if stored := dbtest.Get[string](s.Env, `select config::text || encode(secret, 'escape') from mailbox_logins`); strings.Contains(stored, feedtest.Password) {
		t.Error("the password is stored in clear")
	}
	var c model.Channel
	if status, code := a.JSON("POST", "/channels", object{"tenantId": anna.Tenant, "kind": "imap", "name": "Post", "login": l.ID, "config": object{"folder": "Rechnungen"}}, &c); status != http.StatusCreated || c.Config["hasPassword"] != true {
		t.Fatalf("%d %s %v", status, code, c.Config)
	}
	var test struct{ OK bool }
	if a.JSON("POST", "/channels/"+string(c.ID)+"/test", nil, &test); !test.OK {
		t.Error("the channel does not work")
	}
	if f := apptest.Get[model.Page[mail.Folder]](a, "/channels/"+string(c.ID)+"/folders").Items; len(f) != 2 {
		t.Errorf("%+v", f)
	}

	a.JSON("PATCH", "/channels/"+string(c.ID), object{"enabled": false}, nil)
	if f := apptest.Get[model.Page[mail.Folder]](a, "/channels/"+string(c.ID)+"/folders").Items; len(f) != 2 {
		t.Errorf("switched off: %+v", f)
	}

	// Only administrators reach our own network, and Microsoft takes no passwords.
	b := s.As(s.User("Ben"))
	if status, _ := b.JSON("POST", "/mailboxes/login", conf(feedtest.Password), nil); status != http.StatusForbidden {
		t.Errorf("ben: %d", status)
	}
	if status, _ := b.JSON("POST", "/mailboxes/login", object{"provider": "outlook", "config": object{"username": "b@outlook.com", "password": "x"}}, nil); status != http.StatusUnprocessableEntity {
		t.Errorf("outlook: %d", status)
	}
	s.Exec(`insert into mailbox_logins (id, user_id, kind, config, secret, expires_at) values ($1, $2, 'imap', '{}', 'x', now() - interval '1 second')`, model.NewID(), anna.ID)
	old := dbtest.Get[string](s.Env, `select id::text from mailbox_logins`)
	if status, _ := a.JSON("GET", "/mailboxes/"+old, nil, nil); status != http.StatusNotFound {
		t.Errorf("expired: %d", status)
	}
}
