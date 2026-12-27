package channels_test

import (
	"aktenfuchs/internal/channels/signin"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/channels/feed/feedtest"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/mail"
	"aktenfuchs/internal/model"
)

// The fake runs on this machine, so whoever signs in there is an administrator.
func startServer(t *testing.T) (*feedtest.MailServer, *apptest.Server, dbtest.Person, *apptest.Client) {
	t.Helper()
	p := feedtest.NewMailServer(t, map[string]string{"main": annaMail, "team": "info@example.org"})
	s := startWith(t, &names{}, nil)
	anna := s.User("Anna")
	s.Exec(`update users set is_admin = true where id = $1`, anna.ID)
	return p, s, anna, s.As(anna)
}

func at(p *feedtest.MailServer) object {
	return object{"auth": "server", "host": p.Host, "certSha256": p.Pin, "allowLocal": true, "address": annaMail}
}

// toServer goes to the mail server and comes back. Without a redirect back is nil.
func toServer(t *testing.T, c *apptest.Client, body object) (back *url.URL, cookie string) {
	t.Helper()
	b, _ := model.MarshalJSON(body)
	resp := c.Request("POST", "/mailboxes/sign-in", strings.NewReader(string(b)), nil)
	defer func() { _ = resp.Body.Close() }()
	text, _ := io.ReadAll(resp.Body)
	_, rest, ok := strings.Cut(string(text), `"url":"`)
	if resp.StatusCode != http.StatusOK || !ok {
		t.Fatalf("sign-in: %d %s", resp.StatusCode, text)
	}
	for _, x := range resp.Cookies() {
		if x.Name == "af_mailbox" {
			cookie = x.Name + "=" + x.Value
		}
	}
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	target := strings.ReplaceAll(strings.SplitN(rest, `"`, 2)[0], `\u0026`, "&")
	page, err := client.Get(target)
	if err != nil {
		t.Fatal(err)
	}
	_ = page.Body.Close()
	back, _ = page.Location()
	return back, cookie
}

func signInThere(t *testing.T, c *apptest.Client, body object) url.Values {
	t.Helper()
	back, cookie := toServer(t, c, body)
	if back == nil {
		t.Fatal("the mail server does not send the browser back")
	}
	return land(t, c, "/api/v1/mailboxes/callback?"+back.RawQuery, cookie).Query()
}

func TestSignInAtMailServer(t *testing.T) {
	t.Parallel()
	p, s, anna, a := startServer(t)
	shop := s.Tenant("business", "Laden")
	s.Member(shop, anna.ID, "admin", "active")
	ben := s.User("Ben")
	s.Member(shop, ben.ID, "admin", "active")

	var found struct{ Host string }
	ask := at(p)
	delete(ask, "auth")
	if status, code := a.JSON("POST", "/mailboxes/server", ask, &found); status != http.StatusOK || found.Host != p.Host {
		t.Fatalf("%d %s %+v", status, code, found)
	}

	q := signInThere(t, a, at(p))
	id := q.Get("login")
	if id == "" || q.Get("auth") != "server" {
		t.Fatalf("back with %v", q)
	}
	path := "/mailboxes/" + id
	accounts := apptest.Get[model.Page[mail.Account]](a, path+"/accounts").Items
	if len(accounts) != 2 || accounts[0] != (mail.Account{ID: "main", Name: annaMail, Main: true}) || accounts[1].ID != "team" {
		t.Fatalf("%+v", accounts)
	}
	b := s.As(ben)
	if status, _ := b.JSON("GET", path+"/accounts", nil, nil); status != http.StatusNotFound {
		t.Errorf("ben sees the accounts: %d", status)
	}
	pick := func(id string, tenant model.ID) object { return object{"id": id, "tenantId": tenant} }
	for name, body := range map[string][]object{"unknown": {pick("x", shop)}, "twice": {pick("main", shop), pick("main", anna.Tenant)}, "none": {}, "of ben": {pick("main", ben.Tenant)}} {
		if status, _ := a.JSON("POST", path+"/channels", object{"accounts": body}, nil); status != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d", name, status)
		}
	}
	if status, _ := a.JSON("POST", "/channels", object{"tenantId": anna.Tenant, "kind": "jmap", "name": "x", "login": id}, nil); status != http.StatusUnprocessableEntity {
		t.Errorf("a channel without an account: %d", status)
	}
	var made model.Page[model.Channel]
	if status, code := a.JSON("POST", path+"/channels", object{"accounts": []object{pick("main", anna.Tenant), pick("team", shop)}}, &made); status != http.StatusCreated || len(made.Items) != 2 {
		t.Fatalf("%d %s %+v", status, code, made)
	}
	one, two := made.Items[0], made.Items[1]
	if !one.Enabled || !two.Enabled || one.Config["choose"] != true || one.Config["sinceDays"] != 0.0 || one.Config["keyword"] != nil || one.TenantID != anna.Tenant || two.TenantID != shop || two.Name != "info@example.org" ||
		one.Config["accountId"] != "main" || two.Config["accountId"] != "team" || two.Config["auth"] != "server" || two.Config["username"] != "info@example.org" {
		t.Errorf("%+v", made.Items)
	}
	if status, _ := a.JSON("GET", path, nil, nil); status != http.StatusNotFound {
		t.Errorf("the login is still there: %d", status)
	}
	stored := dbtest.Get[string](s.Env, `select (select encode(token, 'escape') from mail_signins) || (select encode(client, 'escape') from mail_clients)`)
	if strings.Contains(stored, "access-") || strings.Contains(stored, "refresh-") || strings.Contains(stored, "client-") {
		t.Error("stored in clear")
	}
	dbtest.CheckIsolation(s.Env)

	// Both renew at the same moment. The server ends a sign-in whose old refresh
	// token comes again, so only one of them may ask.
	folder := func(c model.Channel) string {
		var f model.Page[mail.Folder]
		status, code := a.JSON("GET", "/channels/"+string(c.ID)+"/folders", nil, &f)
		if status != http.StatusOK || len(f.Items) != 2 {
			t.Errorf("folders: %d %s", status, code)
			return ""
		}
		return f.Items[1].Name
	}
	for range 3 {
		p.Expire()
		n := p.Requests()
		var wg sync.WaitGroup
		wg.Go(func() {
			if got := folder(one); got != "Ordner von "+annaMail {
				t.Error(got)
			}
		})
		wg.Go(func() {
			if got := folder(two); got != "Ordner von info@example.org" {
				t.Error(got)
			}
		})
		wg.Wait()
		if n = p.Requests() - n; n != 1 {
			t.Errorf("%d requests for a new token", n)
		}
	}

	// A change of the folder keeps the account, and nobody chooses another one.
	two.Config["folder"], two.Config["accountId"] = "Belege", "main"
	if status, code := a.JSON("PATCH", "/channels/"+string(two.ID), object{"config": two.Config}, &two); status != http.StatusOK || two.Config["accountId"] != "team" || two.Config["auth"] != "server" {
		t.Errorf("%d %s %v", status, code, two.Config)
	}
	if got := folder(two); got != "Ordner von info@example.org" {
		t.Error(got)
	}
	two.Config["url"] = "https://evil.example"
	if status, _ := a.JSON("PATCH", "/channels/"+string(two.ID), object{"config": two.Config}, nil); status != http.StatusUnprocessableEntity {
		t.Errorf("another server: %d", status)
	}

	// The tokens go when the last channel goes, or the person leaves.
	if status, _ := a.JSON("DELETE", "/channels/"+string(one.ID), nil, nil); status != http.StatusNoContent {
		t.Errorf("delete: %d", status)
	}
	if n := dbtest.Get[int](s.Env, `select count(*) from mail_signins`); n != 1 {
		t.Errorf("%d sign-ins, but a channel uses it", n)
	}
	s.Exec(`delete from memberships where tenant_id = $1 and user_id = $2`, shop, anna.ID)
	if n := dbtest.Get[int](s.Env, `select count(*) from mail_signins`); n != 0 {
		t.Errorf("%d sign-ins without a channel", n)
	}
}

func TestSignInAtMailServerAgain(t *testing.T) {
	t.Parallel()
	p, s, anna, a := startServer(t)
	id := signInThere(t, a, at(p)).Get("login")
	var made model.Page[model.Channel]
	a.JSON("POST", "/mailboxes/"+id+"/channels", object{"accounts": []object{{"id": "main", "tenantId": anna.Tenant}, {"id": "team", "tenantId": anna.Tenant}}}, &made)
	if len(made.Items) != 2 {
		t.Fatal("no channels")
	}
	s.Exec(`update channels set enabled = true, last_problem = 'login_expired', last_error = 'x' where signin_id is not null`)
	s.Exec(`update channel_polls set next_at = now() + interval '1 day'`)
	one, two := "/channels/"+string(made.Items[0].ID), "/channels/"+string(made.Items[1].ID)
	p.Withdraw()
	var test struct {
		OK      bool
		Problem string
	}
	for range 2 {
		if a.JSON("POST", one+"/test", nil, &test); test.OK || test.Problem != "login_expired" {
			t.Errorf("%+v", test)
		}
	}
	if n := p.Requests(); n != 2 {
		t.Errorf("%d requests: an ended sign-in is tried again", n)
	}
	id = signInThere(t, a, at(p)).Get("login")
	if status, _ := a.JSON("POST", "/mailboxes/"+id+"/channels", object{"accounts": []object{{"id": "team", "tenantId": anna.Tenant}}}, nil); status != http.StatusConflict {
		t.Errorf("the same mailbox twice: %d", status)
	}
	id = signInThere(t, a, object{"auth": "server", "channelId": made.Items[0].ID}).Get("login")
	if status, _ := a.JSON("PATCH", two, object{"login": id}, nil); status != http.StatusUnprocessableEntity {
		t.Errorf("a sign-in for another channel: %d", status)
	}
	if status, code := a.JSON("PATCH", one, object{"login": id}, nil); status != http.StatusOK {
		t.Fatalf("%d %s", status, code)
	}
	if c := apptest.Get[model.Channel](a, two); c.Problem != nil {
		t.Errorf("the other channel still says %s", *c.Problem)
	}
	for _, c := range []string{one, two} {
		if a.JSON("POST", c+"/test", nil, &test); !test.OK {
			t.Errorf("%s: %+v", c, test)
		}
	}
	if n := dbtest.Get[int](s.Env, `select count(*) from mail_signins`); n != 1 {
		t.Errorf("%d sign-ins", n)
	}
	p.Session(func(m map[string]any) { m["apiUrl"] = "https://other.example.org/jmap" })
	if a.JSON("POST", one+"/test", nil, &test); test.OK {
		t.Error("the token goes to another host")
	}
	p.Session(nil)
	p.Remove("team")
	if a.JSON("POST", two+"/test", nil, &test); test.OK || test.Problem != "mailbox_refused" {
		t.Errorf("an account that is gone: %+v", test)
	}
	if q := signInThere(t, a, object{"auth": "server", "channelId": made.Items[1].ID}); q.Get("signin") != "mailbox" {
		t.Errorf("signed in, but not to this mailbox: %v", q)
	}
}

// Some servers take no registration of a web page. They read who we are at our
// own address, which is the client_id.
func TestSignInWithOwnDocument(t *testing.T) {
	t.Parallel()
	const base = "https://akten.example.org"
	p := feedtest.NewMailServer(t, map[string]string{"main": annaMail})
	p.Metadata(func(m map[string]any) {
		m["client_id_metadata_document_supported"] = true
		delete(m, "registration_endpoint")
	})
	s := startWith(t, &names{}, func(c *config.Config) { c.BaseURL, c.MailServer, c.MailServerName = base, p.Host, "Vereinspost" })
	anna := s.User("Anna")
	s.Exec(`update users set is_admin = true where id = $1`, anna.ID)
	var doc struct {
		ID        string   `json:"client_id"`
		Redirects []string `json:"redirect_uris"`
		Method    string   `json:"token_endpoint_auth_method"`
	}
	if status, code := s.Anonymous().JSON("GET", "/mailboxes/client", nil, &doc); status != http.StatusOK {
		t.Fatalf("%d %s", status, code)
	}
	if doc.ID != base+"/api/v1/mailboxes/client" || len(doc.Redirects) != 1 || doc.Redirects[0] != base+"/api/v1/mailboxes/callback" || doc.Method != "none" {
		t.Fatalf("%+v", doc)
	}
	if own := apptest.Get[struct{ Server struct{ Host, Name string } }](s.As(anna), "/mailboxes").Server; own.Host != p.Host || own.Name != "Vereinspost" {
		t.Errorf("%+v", own)
	}
	p.Know(doc.ID, doc.Redirects[0])
	if q := signInThere(t, s.As(anna), at(p)); q.Get("login") == "" {
		t.Errorf("back with %v", q)
	}
	if n := dbtest.Get[int](s.Env, `select count(*)::int from mail_clients`); n != 0 {
		t.Errorf("%d registrations", n)
	}
}

func TestSignInAtMailServerGoesWrong(t *testing.T) {
	t.Parallel()
	p, s, _, a := startServer(t)
	for name, iss := range map[string]string{"another issuer": "https://evil.example", "no issuer": "-"} {
		p.Issuer(iss)
		n := p.Requests()
		if q := signInThere(t, a, at(p)); q.Get("signin") != "failed" {
			t.Errorf("%s: %v", name, q)
		}
		if p.Requests() != n {
			t.Errorf("%s: the code was sent on", name)
		}
	}
	p.Issuer("")
	if n := p.Clients(); n != 1 {
		t.Errorf("%d registrations", n)
	}

	// The server has forgotten us and shows an error. Later we register anew.
	p.ForgetClients()
	if back, _ := toServer(t, a, at(p)); back != nil {
		t.Fatalf("back at %s", back)
	}
	s.Exec(`update mail_clients set open_since = now() - interval '11 minutes'`)
	if q := signInThere(t, a, at(p)); q.Get("login") == "" {
		t.Errorf("registered anew: %v", q)
	}

	// Its addresses must be its own, and it must offer what we need.
	b := s.As(s.User("Ben"))
	s.Exec(`update users set is_admin = true`)
	carl := s.As(s.User("Carl"))
	ask := at(p)
	delete(ask, "auth")
	host := func(c *apptest.Client, body object) string {
		var out struct{ Host string }
		if status, code := c.JSON("POST", "/mailboxes/server", body, &out); status != http.StatusOK {
			t.Errorf("%d %s", status, code)
		}
		return out.Host
	}
	for key, value := range map[string]any{"issuer": "https://evil.example", "authorization_endpoint": "javascript:alert(1)", "token_endpoint": "https://evil.example/token",
		"registration_endpoint": "http://" + p.Host + "/register", "scopes_supported": []string{"openid"}, "code_challenge_methods_supported": []string{"plain"}} {
		p.Metadata(func(m map[string]any) { m[key] = value })
		if got := host(b, ask); got != "" {
			t.Errorf("%s: %v is accepted", key, value)
		}
	}
	if status, _ := carl.JSON("POST", "/mailboxes/sign-in", at(p), nil); status != http.StatusForbidden {
		t.Errorf("only administrators reach our own network: %d", status)
	}
	if status, _ := b.JSON("POST", "/mailboxes/sign-in", at(p), nil); status != http.StatusConflict {
		t.Errorf("sign-in: %d", status)
	}
	p.Metadata(nil)
	if host(b, ask) != p.Host {
		t.Error("the server is not found any more")
	}
	delete(ask, "allowLocal")
	if got := host(b, ask); got != "" {
		t.Errorf("a private address: %s", got)
	}
	ask["host"] = p.Host + "/x?y"
	if got := host(b, ask); got != "" {
		t.Errorf("no host: %s", got)
	}
}

// A channel that goes while it renews the sign-in leaves the new tokens to the
// other one, and two that go at once leave none.
func TestSharedSignInOutlivesAChannel(t *testing.T) {
	t.Parallel()
	p, s, anna, a := startServer(t)
	shop := s.Tenant("business", "Laden")
	s.Member(shop, anna.ID, "admin", "active")
	connect := func() (one, two model.Channel) {
		var made model.Page[model.Channel]
		id := signInThere(t, a, at(p)).Get("login")
		if status, code := a.JSON("POST", "/mailboxes/"+id+"/channels", object{"accounts": []object{{"id": "main", "tenantId": anna.Tenant}, {"id": "team", "tenantId": shop}}}, &made); status != http.StatusCreated || len(made.Items) != 2 {
			t.Fatalf("%d %s", status, code)
		}
		return made.Items[0], made.Items[1]
	}
	one, two := connect()
	first, second := feedtest.Reload(t, s, one.ID), feedtest.Reload(t, s, two.ID)
	stale, _, err := signin.Access(t.Context(), s.App, first, false)
	if err != nil {
		t.Fatal(err)
	}
	first.Token.Access = stale
	p.WhileRenewing(func() { s.Exec(`delete from channels where id = $1`, one.ID) })
	if _, _, err := signin.Access(t.Context(), s.App, first, true); err != nil {
		t.Error(err)
	}
	p.WhileRenewing(nil)
	token, _, err := signin.Access(t.Context(), s.App, second, false)
	if err != nil || token == stale {
		t.Errorf("the new tokens are lost: %v", err)
	}
	second.Token.Access = token
	if _, _, err := signin.Access(t.Context(), s.App, second, true); err != nil {
		t.Errorf("the next renewal: %v", err)
	}
	s.Exec(`delete from channels where id = $1`, two.ID)

	one, two = connect()
	tx, err := s.Super.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
	if _, err := tx.Exec(t.Context(), `delete from channels where id = $1`, one.ID); err != nil {
		t.Fatal(err)
	}
	done := make(chan error)
	go func() {
		_, err := s.Super.Exec(t.Context(), `delete from channels where id = $1`, two.ID)
		done <- err
	}()
	for range 100 { // until it waits for the first
		var waits bool
		if err := tx.QueryRow(t.Context(), `select exists (select 1 from pg_locks l join pg_stat_activity a using (pid) where not l.granted and a.datname = current_database())`).Scan(&waits); err != nil || waits {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := errors.Join(tx.Commit(t.Context()), <-done); err != nil {
		t.Fatal(err)
	}
	if n := dbtest.Get[int](s.Env, `select count(*) from mail_signins`); n != 0 {
		t.Errorf("%d sign-ins without a channel", n)
	}
}
