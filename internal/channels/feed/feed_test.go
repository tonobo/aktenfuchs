package feed_test

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/channels/feed"
	"aktenfuchs/internal/channels/feed/feedtest"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
)

func TestDialerKeepsOutOfThisMachine(t *testing.T) {
	t.Parallel()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	_, port, _ := net.SplitHostPort(l.Addr().String())
	for _, host := range []string{"127.0.0.1", "localhost", "::ffff:127.0.0.1", "0.0.0.0", "169.254.169.254", "fd00:ec2::254", "64:ff9b::7f00:1", "2002:7f00:1::1"} {
		c, err := feed.Config{}.Dialer().DialContext(t.Context(), "tcp", net.JoinHostPort(host, port))
		if err == nil {
			_ = c.Close()
			t.Errorf("%s: connected", host)
			continue
		}
		if text, _ := feed.Explain(err); !strings.Contains(text, "administrator") {
			t.Errorf("%s: %v", host, err)
		}
	}
	c, err := feed.Config{AllowLocal: true}.Dialer().DialContext(t.Context(), "tcp", l.Addr().String())
	if err != nil {
		t.Fatalf("allowed: %v", err)
	}
	_ = c.Close()
}

func TestHTTPFollowsNoRedirect(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer target.Close()
	s := httptest.NewServer(http.RedirectHandler(target.URL, http.StatusFound))
	defer s.Close()
	resp, err := feed.Config{AllowLocal: true}.HTTP().Get(s.URL)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusFound || hits.Load() != 0 {
		t.Errorf("status %d, target hit %d times", resp.StatusCode, hits.Load())
	}
}

func TestAcceptedCertificate(t *testing.T) {
	t.Parallel()
	cert, other := feedtest.NewCert(t, false), feedtest.NewCert(t, false)
	s := httptest.NewUnstartedServer(http.NotFoundHandler())
	s.TLS = &tls.Config{Certificates: []tls.Certificate{cert.TLS}}
	s.StartTLS()
	defer s.Close()
	get := func(pin string) error {
		c := feed.Config{AllowLocal: true, CertSHA256: pin}.HTTP()
		defer c.CloseIdleConnections()
		resp, err := c.Get(s.URL)
		if err == nil {
			_ = resp.Body.Close()
		}
		return err
	}
	if err := get(cert.Pin); err != nil {
		t.Errorf("accepted certificate: %v", err)
	}
	for _, pin := range []string{"", other.Pin} {
		err := get(pin)
		text, known := feed.Explain(err)
		if err == nil || !known || !strings.Contains(strings.ReplaceAll(strings.ToLower(text), ":", ""), cert.Pin) {
			t.Errorf("pin %q: %v, %q", pin, err, text)
		}
	}
}

func TestParseConfig(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name  string
		kind  model.ChannelKind
		in    map[string]any
		wrong string // field
	}{
		{"smtp", "smtp", map[string]any{"address": " Scan@Example.org ", "allowedSenders": []any{"*@example.org"}, "smtpHost": "x", "username": "x"}, ""},
		{"no address", "smtp", map[string]any{}, "address"},
		{"address with name", "smtp", map[string]any{"address": "A <a@example.org>"}, "address"},
		{"bad sender", "smtp", map[string]any{"address": "a@example.org", "allowedSenders": []any{"*"}}, "allowedSenders"},
		{"unknown key", "smtp", map[string]any{"address": "a@example.org", "relay": true}, "relay"},
		{"imap", "imap", map[string]any{"host": "mail.example.org", "username": "a"}, ""},
		{"imap url", "imap", map[string]any{"host": "https://mail.example.org", "username": "a"}, "host"},
		{"imap port", "imap", map[string]any{"host": "mail.example.org", "username": "a", "port": 70000}, "port"},
		{"port as text", "imap", map[string]any{"host": "mail.example.org", "username": "a", "port": "993"}, "port"},
		{"system keyword", "imap", map[string]any{"host": "mail.example.org", "username": "a", "keyword": `\Deleted`}, "keyword"},
		{"jmap without tls", "jmap", map[string]any{"url": "http://mail.example.org", "username": "a"}, "url"},
		{"password in url", "jmap", map[string]any{"url": "https://a:b@mail.example.org", "username": "a"}, "url"},
		{"watch", "watch", map[string]any{"path": "anna/scans"}, ""},
		{"watch up", "watch", map[string]any{"path": "../etc"}, "path"},
		{"watch absolute", "watch", map[string]any{"path": "/etc"}, "path"},
		{"watch root", "watch", map[string]any{"path": "."}, "path"},
		{"scanner", "escl", map[string]any{"url": "http://192.168.1.5/eSCL"}, ""},
		{"scanner file", "escl", map[string]any{"url": "file:///etc/passwd"}, "url"},
		{"bad pin", "escl", map[string]any{"url": "https://192.168.1.5", "certSha256": "abc"}, "certSha256"},
	} {
		_, wrong := feed.ParseConfig(tt.kind, tt.in)
		if tt.wrong == "" && len(wrong) > 0 || tt.wrong != "" && (len(wrong) != 1 || wrong[tt.wrong] == "") {
			t.Errorf("%s: %v", tt.name, wrong)
		}
	}
	c, _ := feed.ParseConfig("smtp", map[string]any{"address": " Scan@Example.org ", "allowedSenders": []any{"*@example.org"}})
	if c.Address != "scan@example.org" || !c.Allows("Kopierer@EXAMPLE.org") || c.Allows("x@sub.example.org") || c.Allows("") {
		t.Errorf("%+v", c)
	}
}

func TestPublicSMTP(t *testing.T) {
	t.Parallel()
	a, err := feed.PublicSMTP(&config.Config{SMTPPublic: "starttls://scan.example.org:587"})
	if err != nil || *a != (feed.SMTPAccess{Host: "scan.example.org", Port: 587, Security: "starttls"}) {
		t.Errorf("%+v, %v", a, err)
	}
	for _, s := range []string{"scan.example.org:587", "smtp://scan.example.org:587", "tls://scan.example.org", "tls://scan.example.org:0", "tls://a@b:25"} {
		if _, err := feed.PublicSMTP(&config.Config{SMTPPublic: s}); err == nil {
			t.Errorf("%s was accepted", s)
		}
	}
}

func TestExplainHidesTheUnexpected(t *testing.T) {
	t.Parallel()
	if text, known := feed.Explain(errors.New("password=secret at 10.0.0.1")); known || strings.Contains(text, "secret") {
		t.Errorf("%q, %v", text, known)
	}
}

// Two processes poll the same channels: each poll happens once, a dead process
// is replaced, and a failure is stored and tried again.
func TestPollerSharesChannels(t *testing.T) {
	t.Parallel()
	s := apptest.New(t, apptest.Options{})
	anna, ben := s.User("Anna"), s.User("Ben")
	one := feedtest.Channel(t, s, anna, model.ChannelIMAP, feed.Config{}, "")
	two := feedtest.Channel(t, s, ben, model.ChannelIMAP, feed.Config{}, "")
	off := feedtest.Channel(t, s, ben, model.ChannelIMAP, feed.Config{}, "")
	s.Exec(`update channels set enabled = false where id = $1`, off.ID)
	// A process died while it worked on the second one.
	s.Exec(`update channel_polls set worker = 'dead', locked_until = now() + interval '1 second' where channel_id = $1`, two.ID)

	var running, polls atomic.Int32
	ctx, cancel := context.WithCancel(t.Context())
	ended := make(chan error, 2)
	for range 2 {
		p := feed.Poller{App: s.App, Kinds: []string{"imap"}, Interval: time.Hour, MaxPause: time.Hour, Parallel: 2,
			Lease: time.Second, Tick: 10 * time.Millisecond,
			Poll: func(_ context.Context, c feed.Channel) (feed.Result, error) {
				if c.ID == off.ID {
					t.Error("polled a channel that is switched off")
				}
				if c.ID == two.ID {
					return feed.Result{}, feed.Problem("The mail server refused user name or password.")
				}
				if running.Add(1) > 1 {
					t.Error("two polls of one channel at the same time")
				}
				time.Sleep(2200 * time.Millisecond) // longer than the lease
				running.Add(-1)
				polls.Add(1)
				return feed.Result{}, nil
			}}
		go func() { ended <- p.Run(ctx) }()
	}
	s.Eventually("both polls", func() bool {
		return dbtest.Get[int](s.Env, `select count(*) from channels where last_ok_at is not null or last_error is not null`) == 2
	})
	time.Sleep(100 * time.Millisecond)
	if n := polls.Load(); n != 1 {
		t.Errorf("%d polls, want 1", n)
	}
	if got := dbtest.Get[string](s.Env, `select last_error from channels where id = $1`, two.ID); !strings.Contains(got, "password") {
		t.Errorf("error %q", got)
	}
	if n := dbtest.Get[int](s.Env, `select failures from channel_polls where channel_id = $1`, two.ID); n != 1 {
		t.Errorf("%d failures", n)
	}
	// Only the owner hears of it.
	if n := dbtest.Get[int](s.Env, `select count(*) from events where type = 'channel' and tenant_id = $1 and audience = array[$1]::uuid[]`, ben.Tenant); n != 1 {
		t.Errorf("%d events for ben", n)
	}
	// A change makes the channel due at once.
	s.Exec(`update channels set config = '{"host":"new"}' where id = $1`, one.ID)
	s.Eventually("poll after a change", func() bool { return polls.Load() == 2 })
	cancel()
	for range 2 {
		if err := <-ended; err != nil {
			t.Error(err)
		}
	}
	if n := dbtest.Get[int](s.Env, `select count(*) from channel_polls where worker is not null`); n != 0 {
		t.Errorf("%d leases left after the end", n)
	}
	dbtest.CheckSchema(s.Env)
}

func TestReportTellsOnlyChanges(t *testing.T) {
	t.Parallel()
	s := apptest.New(t, apptest.Options{Modules: []func(*app.App) error{}})
	c := feedtest.Channel(t, s, s.User("Anna"), model.ChannelIMAP, feed.Config{}, "")
	for _, h := range []feed.Health{{OK: true}, {OK: true}, {Problem: "a"}, {Problem: "a"}, {OK: true}} {
		if err := feed.Report(t.Context(), s.App, c.ID, h); err != nil {
			t.Fatal(err)
		}
	}
	if n := dbtest.Get[int](s.Env, `select count(*) from events where type = 'channel'`); n != 3 {
		t.Errorf("%d events, want 3", n)
	}
}
