package channels_test

import (
	"encoding/json"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/channels"
	"aktenfuchs/internal/channels/feed"
	"aktenfuchs/internal/channels/feed/feedtest"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
)

type object = map[string]any

// start runs an instance that receives mail, unless change says otherwise.
func start(t *testing.T, change func(*config.Config)) *apptest.Server {
	return apptest.New(t, apptest.Options{Modules: []func(*app.App) error{channels.Register}, Config: func(c *config.Config) {
		c.SMTPPublic = "tls://scan.example.org:465"
		if change != nil {
			change(c)
		}
	}})
}

func smtpBody(tenant model.ID, address string) object {
	return object{"tenantId": tenant, "kind": "smtp", "name": "Drucker", "enabled": true, "aiPolicy": "none", "defaultTagIds": []string{},
		"autoFile": "off", "config": object{"address": address, "password": "geheim-12345"}}
}

func TestLifeOfAChannel(t *testing.T) {
	t.Parallel()
	s := start(t, nil)
	anna, ben := s.User("Anna"), s.User("Ben")
	shop := s.Tenant("business", "Laden")
	s.Member(shop, anna.ID, "admin", "active")
	a, b := s.As(anna), s.As(ben)

	var c model.Channel
	if status, code := a.JSON("POST", "/channels", smtpBody(shop, "Anna@scan.example.org"), &c); status != http.StatusCreated {
		t.Fatalf("create: %d %s", status, code)
	}
	path := "/channels/" + string(c.ID)
	address, _ := c.Config["address"].(string)
	if !regexp.MustCompile(`^anna-[a-z2-9]{6}@scan\.example\.org$`).MatchString(address) {
		t.Errorf("address %q", address)
	}
	for k, want := range map[string]any{"username": address, "hasPassword": true,
		"smtpHost": "scan.example.org", "smtpPort": 465.0, "smtpSecurity": "tls"} {
		if c.Config[k] != want {
			t.Errorf("config.%s = %v, want %v", k, c.Config[k], want)
		}
	}
	if c.Config["password"] != nil || c.AIPolicy != model.AINone {
		t.Errorf("%+v", c)
	}
	if stored := dbtest.Get[string](s.Env, `select config::text || encode(secret, 'escape') from channels where id = $1`, c.ID); strings.Contains(stored, "geheim-12345") {
		t.Error("the password is stored in clear")
	}

	// Nobody learns that there is an address, and nobody gets the same.
	var second model.Channel
	for _, want := range []string{"anna@scan.example.org", address} {
		if status, code := b.JSON("POST", "/channels", smtpBody(ben.Tenant, want), &second); status != http.StatusCreated || second.Config["address"] == address {
			t.Errorf("ben wants %s: %d %s %v", want, status, code, second.Config["address"])
		}
		s.Exec(`delete from events`)
		s.Exec(`delete from channels where id = $1`, second.ID)
	}

	// Ben neither sees nor changes it, nor makes one for the shop.
	for _, l := range apptest.Get[model.Page[model.Channel]](b, "/channels").Items {
		if l.TenantID != ben.Tenant {
			t.Errorf("ben sees %+v", l)
		}
	}
	for _, r := range []struct {
		method, path string
		body         any
	}{{"GET", path, nil}, {"PATCH", path, object{"name": "x"}}, {"DELETE", path, nil}, {"POST", path + "/test", nil},
		{"POST", path + "/scan", object{"source": "adf", "color": true, "duplex": false}}} {
		if status, code := b.JSON(r.method, r.path, r.body, nil); status != http.StatusNotFound {
			t.Errorf("ben %s %s: %d %s", r.method, r.path, status, code)
		}
	}
	if status, _ := b.JSON("POST", "/channels", smtpBody(shop, "ben@scan.example.org"), nil); status != http.StatusUnprocessableEntity {
		t.Errorf("ben creates for the shop: %d", status)
	}

	// Members see it, only admins change it.
	s.Member(shop, ben.ID, "editor", "active")
	if status, _ := b.JSON("GET", path, nil, nil); status != http.StatusOK {
		t.Errorf("member reads: %d", status)
	}
	for _, method := range []string{"PATCH", "DELETE"} {
		if status, _ := b.JSON(method, path, object{"name": "x"}, nil); status != http.StatusForbidden {
			t.Errorf("editor %s: %d", method, status)
		}
	}

	// The config of the page comes back without password; the old one stays.
	secret := dbtest.Get[[]byte](s.Env, `select secret from channels where id = $1`, c.ID)
	if status, code := a.JSON("PATCH", path, object{"name": " Scanner ", "config": object{"address": address, "allowedSenders": []string{"Drucker@example.org"}}}, &c); status != http.StatusOK {
		t.Fatalf("update: %d %s", status, code)
	}
	if c.Name != "Scanner" || c.Config["hasPassword"] != true || c.Config["address"] != address {
		t.Errorf("%+v", c)
	}
	if again := dbtest.Get[[]byte](s.Env, `select secret from channels where id = $1`, c.ID); len(again) == 0 || len(secret) == 0 {
		t.Error("the password is gone")
	}
	if status, _ := a.JSON("PATCH", path, object{"enabled": false}, &c); status != http.StatusOK || c.Enabled {
		t.Errorf("switch off: %d %v", status, c.Enabled)
	}
	if status, _ := a.JSON("DELETE", path, nil, nil); status != http.StatusNoContent {
		t.Errorf("delete: %d", status)
	}
	if n := dbtest.Get[int](s.Env, `select count(*) from events where type = 'channel'`); n != 3 {
		t.Errorf("%d events, want 3", n)
	}
}

func TestWrongFields(t *testing.T) {
	t.Parallel()
	s := start(t, nil)
	anna, ben := s.User("Anna"), s.User("Ben")
	foreign := s.Tag(ben.Tenant, "Ben")
	for name, tt := range map[string]struct {
		change func(b, config object)
		field  string
	}{
		"open for everybody": {func(_, c object) { c["password"] = "" }, "password"},
		"short password":     {func(_, c object) { c["password"] = "geheim-1234" }, "password"},
		"foreign tag":        {func(b, _ object) { b["defaultTagIds"] = []any{foreign} }, "defaultTagIds"},
		"no name":            {func(b, _ object) { b["name"] = " " }, "name"},
		"policy":             {func(b, _ object) { b["aiPolicy"] = "some" }, "aiPolicy"},
		"auto file":          {func(b, _ object) { b["autoFile"] = "yes" }, "autoFile"},
		"second upload":      {func(b, _ object) { b["kind"] = "upload" }, "kind"},
		"address":            {func(_, c object) { c["address"] = "anna" }, "address"},
	} {
		body := smtpBody(anna.Tenant, "a@scan.example.org")
		tt.change(body, body["config"].(object))
		fields := invalidFields(t, s.As(anna), "POST", "/channels", body)
		if fields[tt.field] == "" {
			t.Errorf("%s: fields %v", name, fields)
		}
	}
	upload := dbtest.Get[model.ID](s.Env, `select id from channels where kind = 'upload' and tenant_id = $1`, anna.Tenant)
	if status, _ := s.As(anna).JSON("DELETE", "/channels/"+string(upload), nil, nil); status != http.StatusConflict {
		t.Errorf("delete upload channel: %d", status)
	}
	if status, code := s.As(anna).JSON("PATCH", "/channels/"+string(upload), object{"aiPolicy": "none", "autoFile": "confident"}, nil); status != http.StatusOK {
		t.Errorf("rules of upload channel: %d %s", status, code)
	}
}

// Otherwise somebody could have a stored password sent to their own server.
func TestPasswordStaysWithItsServer(t *testing.T) {
	t.Parallel()
	s := start(t, nil)
	anna := s.User("Anna")
	a := s.As(anna)
	config := object{"host": "imap.example.org", "port": 993, "username": "anna", "password": "geheim-12345"}
	var c model.Channel
	if status, code := a.JSON("POST", "/channels", object{"tenantId": anna.Tenant, "kind": "imap", "name": "Post", "config": config}, &c); status != http.StatusCreated {
		t.Fatalf("%d %s", status, code)
	}
	path := "/channels/" + string(c.ID)
	delete(config, "password")
	config["folder"] = "Rechnungen"
	if status, code := a.JSON("PATCH", path, object{"config": config}, nil); status != http.StatusOK {
		t.Errorf("other folder: %d %s", status, code)
	}
	config["host"] = "evil.example.org"
	if fields := invalidFields(t, a, "PATCH", path, object{"config": config}); fields["password"] == "" {
		t.Errorf("other host: %v", fields)
	}
	config["host"], config["allowLocal"], config["password"] = "127.0.0.1", true, "x"
	if status, _ := a.JSON("PATCH", path, object{"config": config}, nil); status != http.StatusForbidden {
		t.Errorf("local address by a normal user: %d", status)
	}
	s.Exec(`update users set is_admin = true where id = $1`, anna.ID)
	if status, code := s.As(anna).JSON("PATCH", path, object{"config": config}, nil); status != http.StatusOK {
		t.Errorf("local address by an instance admin: %d %s", status, code)
	}

	// With another key the password is lost. It must be typed again and is not
	// dropped in silence.
	s.Exec(`update channels set secret = '\x00' where id = $1`, c.ID)
	delete(config, "password")
	if fields := invalidFields(t, s.As(anna), "PATCH", path, object{"config": config}); fields["password"] == "" {
		t.Errorf("lost password: %v", fields)
	}
	if status, _ := a.JSON("PATCH", path, object{"name": "Neu"}, nil); status != http.StatusOK {
		t.Errorf("rename with a lost password: %d", status)
	}
}

func TestWatchFoldersDoNotOverlap(t *testing.T) {
	t.Parallel()
	s := start(t, nil)
	anna, ben := s.User("Anna"), s.User("Ben")
	s.Exec(`update users set is_admin = true`)
	create := func(p dbtest.Person, path string) int {
		status, _ := s.As(p).JSON("POST", "/channels", object{"tenantId": p.Tenant, "kind": "watch", "name": "Ordner", "config": object{"path": path}}, nil)
		return status
	}
	if status := create(anna, "familie/anna"); status != http.StatusCreated {
		t.Fatal(status)
	}
	for _, p := range []string{"familie/anna", "familie", "familie/anna/scans", "Familie/Anna/", "familie/./anna"} {
		if status := create(ben, p); status != http.StatusConflict {
			t.Errorf("ben takes %q: %d", p, status)
		}
	}
	for _, p := range []string{"familie/ben", "familie/anna2"} {
		if status := create(ben, p); status != http.StatusCreated {
			t.Errorf("ben takes %q: %d", p, status)
		}
	}
}

func TestTestButton(t *testing.T) {
	t.Parallel()
	s := start(t, func(c *config.Config) { c.WatchRoot = t.TempDir() })
	anna := s.User("Anna")
	s.Exec(`update users set is_admin = true`) // for the folder
	a := s.As(anna)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_ = l.Close() // nobody answers there now
	for _, tt := range []struct {
		kind   string
		config object
		want   string
	}{
		{"watch", object{"path": "anna"}, "does not exist"},
		{"escl", object{"url": "http://" + l.Addr().String()}, "administrator of the instance"},
		{"imap", object{"host": "127.0.0.1", "username": "a", "password": "geheim-12345"}, "administrator of the instance"},
		{"jmap", object{"url": "https://169.254.169.254", "username": "a", "password": "geheim-12345"}, "administrator of the instance"},
	} {
		var c model.Channel
		if status, code := a.JSON("POST", "/channels", object{"tenantId": anna.Tenant, "kind": tt.kind, "name": tt.kind, "config": tt.config}, &c); status != http.StatusCreated {
			t.Fatalf("%s: %d %s", tt.kind, status, code)
		}
		var out struct {
			OK     bool
			Detail string
		}
		if status, code := a.JSON("POST", "/channels/"+string(c.ID)+"/test", nil, &out); status != http.StatusOK {
			t.Errorf("%s: %d %s", tt.kind, status, code)
		}
		if out.OK || !strings.Contains(out.Detail, tt.want) || strings.Contains(out.Detail, "geheim-12345") {
			t.Errorf("%s: %+v", tt.kind, out)
		}
		if c = apptest.Get[model.Channel](a, "/channels/"+string(c.ID)); c.LastError == nil || *c.LastError != out.Detail {
			t.Errorf("%s: last error %v", tt.kind, c.LastError)
		}
	}
}

func TestDeletedTagsAreLeftOut(t *testing.T) {
	t.Parallel()
	s := start(t, nil)
	anna := s.User("Anna")
	keep, gone := s.Tag(anna.Tenant, "Bleibt"), s.Tag(anna.Tenant, "Weg")
	body := smtpBody(anna.Tenant, "a@scan.example.org")
	body["defaultTagIds"] = []model.ID{keep, gone}
	var c model.Channel
	if status, code := s.As(anna).JSON("POST", "/channels", body, &c); status != http.StatusCreated || len(c.DefaultTagIDs) != 2 {
		t.Fatalf("%d %s %v", status, code, c.DefaultTagIDs)
	}
	s.Exec(`delete from tags where id = $1`, gone)
	list := apptest.Get[model.Page[model.Channel]](s.As(anna), "/channels?tenant="+string(anna.Tenant))
	i := slices.IndexFunc(list.Items, func(o model.Channel) bool { return o.ID == c.ID })
	if i < 0 || !slices.Equal(list.Items[i].DefaultTagIDs, []model.ID{keep}) || list.Total != 2 {
		t.Errorf("%+v", list)
	}
}

func TestWrongPublicAddressStopsTheStart(t *testing.T) {
	t.Parallel()
	s := start(t, nil)
	s.App.Config.SMTPPublic = "scan.example.org"
	if err := channels.Register(s.App); err == nil || !strings.Contains(err.Error(), "AKTENFUCHS_SMTP_PUBLIC") {
		t.Errorf("%v", err)
	}
}

func invalidFields(t *testing.T, c *apptest.Client, method, path string, body any) map[string]string {
	t.Helper()
	b, err := model.MarshalJSON(body)
	if err != nil {
		t.Fatal(err)
	}
	resp := c.Request(method, path, strings.NewReader(string(b)), http.Header{"Content-Type": {"application/json"}})
	defer func() { _ = resp.Body.Close() }()
	var out struct {
		Error struct{ Fields map[string]string }
	}
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("%s %s: %d, want 422", method, path, resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out.Error.Fields
}

func TestScanRoute(t *testing.T) {
	t.Parallel()
	adfState := "ScannerAdfEmpty"
	dev := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/eSCL/ScannerCapabilities":
			_, _ = io.WriteString(w, `<ScannerCapabilities><Adf><AdfSimplexInputCaps/></Adf></ScannerCapabilities>`)
		case "/eSCL/ScannerStatus":
			_, _ = io.WriteString(w, `<ScannerStatus><State>Idle</State><AdfState>`+adfState+`</AdfState></ScannerStatus>`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer dev.Close()
	s := start(t, nil)
	anna := s.User("Anna")
	s.Exec(`update users set is_admin = true where id = $1`, anna.ID) // the fake runs on this machine
	a := s.As(anna)
	var c model.Channel
	if status, code := a.JSON("POST", "/channels", object{"tenantId": anna.Tenant, "kind": "escl", "name": "Scanner",
		"config": object{"url": dev.URL, "allowLocal": true}}, &c); status != http.StatusCreated {
		t.Fatalf("%d %s", status, code)
	}
	path := "/channels/" + string(c.ID) + "/scan"
	body := object{"source": "adf", "color": true, "duplex": false}
	jobs := func() int { return dbtest.Get[int](s.Env, `select count(*) from jobs where kind = 'scan'`) }
	if status, _ := a.JSON("POST", path, body, nil); status != http.StatusConflict || jobs() != 0 {
		t.Errorf("empty feeder: %d, %d jobs", status, jobs())
	}
	adfState = "ScannerAdfLoaded"
	if status, code := a.JSON("POST", path, body, nil); status != http.StatusNoContent || jobs() != 1 {
		t.Errorf("scan: %d %s, %d jobs", status, code, jobs())
	}
	if status, _ := s.As(s.User("Ben")).JSON("POST", path, body, nil); status != http.StatusNotFound || jobs() != 1 {
		t.Errorf("ben scans: %d", status)
	}
	if fields := invalidFields(t, a, "POST", path, object{"source": "roof"}); fields["source"] == "" {
		t.Errorf("%v", fields)
	}
}

// What the settings page does: it sends back what it got, without the keys the
// server fills in, and sometimes with nothing changed at all.
func TestConfigRoundTrip(t *testing.T) {
	t.Parallel()
	s := start(t, func(c *config.Config) { c.SMTPPublic = "starttls://scan.example.org:587" })
	anna := s.User("Anna")
	s.Exec(`update users set is_admin = true`) // for the folder
	a := s.As(anna)
	for kind, config := range map[string]object{
		"smtp":  {"address": "a@scan.example.org", "password": "geheim-12345", "allowedSenders": []string{}},
		"imap":  {"host": "imap.example.org", "port": 993, "username": "a", "password": "geheim-12345", "folder": "INBOX"},
		"jmap":  {"url": "https://mail.example.org", "username": "a", "password": "geheim-12345", "keyword": "aktenfuchs"},
		"watch": {"path": "anna"},
		"escl":  {"url": "http://192.168.1.5"},
	} {
		var c, again model.Channel
		if status, code := a.JSON("POST", "/channels", object{"tenantId": anna.Tenant, "kind": kind, "name": kind, "enabled": true, "aiPolicy": "standard",
			"defaultTagIds": []string{}, "autoFile": "off", "config": config}, &c); status != http.StatusCreated {
			t.Errorf("%s: create: %d %s", kind, status, code)
			continue
		}
		path := "/channels/" + string(c.ID)
		if status, code := a.JSON("PATCH", path, object{"name": kind, "config": c.Config}, &again); status != http.StatusOK || !maps.EqualFunc(c.Config, again.Config, reflect.DeepEqual) {
			t.Errorf("%s: everything sent back: %d %s\n%v\n%v", kind, status, code, c.Config, again.Config)
		}
		sent := maps.Clone(c.Config)
		for _, k := range []string{"hasPassword", "smtpHost", "smtpPort", "smtpSecurity"} {
			delete(sent, k)
		}
		if kind == "smtp" {
			delete(sent, "username")
		}
		if kind == "imap" || kind == "jmap" {
			other := maps.Clone(sent) // a password for a whole server must not open the mailbox of somebody else
			other["username"] = "ben"
			if status, _ := a.JSON("PATCH", path, object{"name": kind, "config": other}, nil); status != http.StatusUnprocessableEntity {
				t.Errorf("%s: another login with the stored password: %d", kind, status)
			}
			// Fields emptied by a person.
			delete(sent, "folder")
			delete(sent, "keyword")
		}
		if status, code := a.JSON("PATCH", path, object{"name": kind, "config": sent}, &again); status != http.StatusOK || again.Config["hasPassword"] != c.Config["hasPassword"] {
			t.Errorf("%s: like the page: %d %s %v", kind, status, code, again.Config)
		}
	}

	// An administrator allowed a local address once; the owner may still rename.
	s.Exec(`update users set is_admin = false`)
	a = s.As(anna)
	id := feedtest.Channel(t, s, anna, model.ChannelESCL, feed.Config{URL: "http://127.0.0.1:8080", AllowLocal: true}, "").ID
	c := apptest.Get[model.Channel](a, "/channels/"+string(id))
	if status, code := a.JSON("PATCH", "/channels/"+string(id), object{"name": "Neu", "config": c.Config}, &c); status != http.StatusOK || c.Name != "Neu" || c.Config["allowLocal"] != true {
		t.Errorf("rename with a local address: %d %s %+v", status, code, c)
	}
}

// Virtual tenants only bundle access. They own no channels: one of a real
// tenant is shared with them.
func TestVirtualTenantsOwnNoChannels(t *testing.T) {
	t.Parallel()
	s := start(t, nil)
	anna := s.User("Anna")
	family := s.Tenant("virtual", "Familie")
	s.Member(family, anna.ID, "admin", "active")
	if fields := invalidFields(t, s.As(anna), "POST", "/channels", smtpBody(family, "familie@scan.example.org")); fields["tenantId"] == "" {
		t.Errorf("%v", fields)
	}
}
