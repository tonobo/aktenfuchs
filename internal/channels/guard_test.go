package channels_test

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"regexp"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/channels/feed"
	"aktenfuchs/internal/channels/feed/feedtest"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
)

type testAnswer struct {
	OK     bool
	Detail string
}

// Everybody manages their own channels, so the test must not tell them what
// there is in the network of the server.
func TestTestIsNoScannerOfOurNetwork(t *testing.T) {
	t.Parallel()
	s := start(t, nil)
	anna := s.User("Anna")
	a := s.As(anna)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	open := l.Addr().(*net.TCPAddr).Port
	answers := map[string]bool{}
	for _, c := range []object{
		// Nothing but this machine, should the guard ever break. Package feed tests other networks.
		{"host": "127.0.0.1", "port": open}, {"host": "127.0.0.1", "port": 1}, {"host": "localhost", "port": open}, {"host": "::1", "port": 1},
	} {
		c["username"], c["password"] = "anna", "geheim-12345"
		var made model.Channel
		if status, code := a.JSON("POST", "/channels", object{"tenantId": anna.Tenant, "kind": "imap", "name": "x", "config": c}, &made); status != http.StatusCreated {
			t.Fatalf("%d %s", status, code)
		}
		var out testAnswer
		if status, code := a.JSON("POST", "/channels/"+string(made.ID)+"/test", nil, &out); status != http.StatusOK || out.OK {
			t.Fatalf("%v: %d %s %+v", c, status, code, out)
		}
		answers[out.Detail] = true
	}
	if len(answers) != 1 {
		t.Errorf("the answers differ: %v", answers)
	}
	for text := range answers {
		if !strings.Contains(text, "not allowed") || !strings.Contains(text, "ask the administrator") {
			t.Error(text)
		}
	}
}

// A printer at home is for everybody, without an administrator who sees their
// channels.
func TestOperatorAllowsADevice(t *testing.T) {
	t.Parallel()
	device := func() (url string, port uint16) {
		web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "Capabilities") {
				_, _ = io.WriteString(w, `<ScannerCapabilities><Platen><PlatenInputCaps/></Platen></ScannerCapabilities>`)
			} else {
				_, _ = io.WriteString(w, `<ScannerStatus><State>Idle</State></ScannerStatus>`)
			}
		}))
		t.Cleanup(web.Close)
		return web.URL, web.Listener.Addr().(*net.TCPAddr).AddrPort().Port()
	}
	printer, port := device()
	other, _ := device()
	s := start(t, func(c *config.Config) {
		c.ChannelAllow = []config.Endpoint{{Net: netip.MustParsePrefix("127.0.0.1/32"), Port: port}}
	})
	for _, p := range []dbtest.Person{s.User("Anna"), s.User("Ben")} {
		c := s.As(p)
		test := func(url string) (out testAnswer) {
			var made model.Channel
			if status, code := c.JSON("POST", "/channels", object{"tenantId": p.Tenant, "kind": "escl", "name": "x", "config": object{"url": url}}, &made); status != http.StatusCreated {
				t.Fatalf("%d %s", status, code)
			}
			if status, code := c.JSON("POST", "/channels/"+string(made.ID)+"/test", nil, &out); status != http.StatusOK {
				t.Fatalf("%d %s", status, code)
			}
			return out
		}
		if out := test(printer); !out.OK {
			t.Errorf("%s: the printer: %+v", p.ID, out)
		}
		if out := test(other); out.OK || !strings.Contains(out.Detail, "ask the administrator") {
			t.Errorf("%s: another port: %+v", p.ID, out)
		}
	}
}

func TestTriesAreLimited(t *testing.T) {
	t.Parallel()
	s := start(t, nil)
	anna, ben := s.User("Anna"), s.User("Ben")
	count := func(p dbtest.Person, action string) (n int) {
		id := feedtest.Channel(t, s, p, model.ChannelESCL, feed.Config{URL: "http://127.0.0.1:1"}, "").ID
		c := s.As(p)
		for range 15 {
			if status, _ := c.JSON("POST", "/channels/"+string(id)+"/"+action, object{"source": "adf"}, nil); status == http.StatusTooManyRequests {
				n++
			}
		}
		return n
	}
	if n := count(anna, "test"); n != 5 {
		t.Errorf("%d of 15 tests refused", n)
	}
	if n := count(anna, "scan"); n != 15 {
		t.Errorf("%d of 15 scans refused after too many tests", n)
	}
	if n := count(ben, "scan"); n != 5 { // counted by user
		t.Errorf("%d of 15 scans refused", n)
	}
}

// The flag is for one address. Somebody else who changes the address does not
// take it along.
func TestAllowLocalIsForOneAddress(t *testing.T) {
	t.Parallel()
	s := start(t, nil)
	anna, admin := s.User("Anna"), s.User("Admin")
	s.Exec(`update users set is_admin = true where id = $1`, admin.ID)
	shop := s.Tenant("business", "Laden")
	for _, p := range []*dbtest.Person{&anna, &admin} {
		s.Member(shop, p.ID, "admin", "active")
		p.Tenant = shop
	}
	for name, change := range map[string]object{"host": {"host": "10.0.0.2"}, "port": {"port": 6379}, "url": {"url": "http://10.0.0.2"}} {
		kind, conf := model.ChannelIMAP, feed.Config{Host: "10.0.0.1", Port: 993, Username: "a", Folder: "INBOX", AllowLocal: true}
		if name == "url" {
			kind, conf = model.ChannelESCL, feed.Config{URL: "http://10.0.0.1", AllowLocal: true}
		}
		patch := func(p dbtest.Person) any {
			password := "geheim-12345"
			if name == "url" {
				password = ""
			}
			id := feedtest.Channel(t, s, p, kind, conf, password).ID
			s.Exec(`update channels set connected_by = $2 where id = $1`, id, p.ID)
			path := "/channels/" + string(id)
			c := apptest.Get[model.Channel](s.As(p), path)
			for k, v := range change {
				c.Config[k] = v
			}
			if password != "" {
				c.Config["password"] = password
			}
			if status, code := s.As(p).JSON("PATCH", path, object{"config": c.Config}, nil); status != http.StatusOK {
				t.Fatalf("%s: %d %s", name, status, code)
			}
			return apptest.Get[model.Channel](s.As(p), path).Config["allowLocal"]
		}
		if got := patch(anna); got != nil {
			t.Errorf("%s changed by the owner: allowLocal %v", name, got)
		}
		if got := patch(admin); got != true {
			t.Errorf("%s changed by an instance admin: allowLocal %v", name, got)
		}
	}
	if status, _ := s.As(anna).JSON("POST", "/channels", object{"tenantId": anna.Tenant, "kind": "escl", "name": "x",
		"config": object{"url": "http://10.0.0.1", "allowLocal": true}}, nil); status != http.StatusForbidden {
		t.Errorf("the owner sets the flag: %d", status)
	}
}

// Whoever chooses a folder gets what others scan into it.
func TestOnlyInstanceAdminsChooseFolders(t *testing.T) {
	t.Parallel()
	s := start(t, func(c *config.Config) { c.WatchRoot = t.TempDir() })
	anna, ben := s.User("Anna"), s.User("Ben")
	feedtest.Channel(t, s, anna, model.ChannelWatch, feed.Config{Path: "familie/anna"}, "")
	b := s.As(ben)
	// The same answer for a folder in use, a free one and a wrong one.
	for _, path := range []string{"familie/anna", "familie", "frei", "../etc", ""} {
		if status, code := b.JSON("POST", "/channels", object{"tenantId": ben.Tenant, "kind": "watch", "name": "x", "config": object{"path": path}}, nil); status != http.StatusForbidden {
			t.Errorf("ben takes %q: %d %s", path, status, code)
		}
	}
	path := "/channels/" + string(feedtest.Channel(t, s, ben, model.ChannelWatch, feed.Config{Path: "ben"}, "").ID)
	for _, p := range []string{"familie/anna", "frei", "../etc"} {
		if status, _ := b.JSON("PATCH", path, object{"config": object{"path": p}}, nil); status != http.StatusForbidden {
			t.Errorf("ben moves to %q: %d", p, status)
		}
	}
	var c model.Channel
	if status, code := b.JSON("PATCH", path, object{"name": "Mein Ordner", "enabled": false, "config": object{"path": "ben"}}, &c); status != http.StatusOK || c.Enabled || c.Name != "Mein Ordner" {
		t.Errorf("ben renames and switches off: %d %s", status, code)
	}
}

func TestPasswordFromTheServer(t *testing.T) {
	t.Parallel()
	s := start(t, nil)
	anna := s.User("Anna")
	a := s.As(anna)
	body := smtpBody(anna.Tenant, "a@scan.example.org")
	config := body["config"].(object)
	delete(config, "password")
	config["allowedSenders"] = []string{"*@example.org"} // no reason to leave it out in silence
	var c model.Channel
	if status, code := a.JSON("POST", "/channels", body, &c); status != http.StatusCreated {
		t.Fatalf("%d %s", status, code)
	}
	good := regexp.MustCompile(`^[a-hjkmnp-z2-9]{16}$`)
	first, _ := c.Config["password"].(string)
	if !good.MatchString(first) || c.Config["hasPassword"] != true {
		t.Errorf("%v", c.Config)
	}
	path := "/channels/" + string(c.ID)
	stored := func() string { return feedtest.Reload(t, s, c.ID).Password }
	if stored() != first {
		t.Error("another password is stored")
	}
	if again := apptest.Get[model.Channel](a, path); again.Config["password"] != nil {
		t.Error("the password is shown again")
	}
	delete(c.Config, "password")
	c.Config["generatePassword"] = true
	if status, code := a.JSON("PATCH", path, object{"config": c.Config}, &c); status != http.StatusOK {
		t.Fatalf("%d %s", status, code)
	}
	if next, _ := c.Config["password"].(string); !good.MatchString(next) || next == first || stored() != next {
		t.Errorf("new password %q", next)
	}
	if fields := invalidFields(t, a, "PATCH", path, object{"config": object{"address": c.Config["address"], "password": "x"}}); fields["password"] != "too_short" {
		t.Errorf("%v", fields)
	}
	// Without a password only if somebody says so.
	config["password"], c = "", model.Channel{}
	if status, code := a.JSON("POST", "/channels", body, &c); status != http.StatusCreated || c.Config["hasPassword"] != false || c.Config["password"] != nil {
		t.Errorf("senders only: %d %s %v", status, code, c.Config)
	}
}

// A printer may still send to an address that was deleted or changed.
func TestDeletedAddressesAreNotReused(t *testing.T) {
	t.Parallel()
	s := start(t, nil)
	anna, ben := s.User("Anna"), s.User("Ben")
	id := feedtest.Channel(t, s, anna, model.ChannelSMTP, feed.Config{Address: "one@scan.example.org"}, "").ID
	s.Exec(`update channels set address = 'two@scan.example.org' where id = $1`, id)
	s.Exec(`delete from channels where id = $1`, id)
	insert := func(p dbtest.Person, address string) error {
		return s.App.DB.Tx(s.AsTenant(p.Tenant), func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `insert into channels (tenant_id, kind, name, address) values ($1, 'smtp', 'x', $2)`, p.Tenant, address)
			return err
		})
	}
	for _, address := range []string{"one@scan.example.org", "two@scan.example.org"} {
		if err := insert(ben, address); err == nil {
			t.Errorf("ben gets %s", address)
		}
		if err := insert(anna, address); err != nil {
			t.Errorf("anna gets %s back: %v", address, err)
		}
	}
	dbtest.CheckSchema(s.Env)
}
