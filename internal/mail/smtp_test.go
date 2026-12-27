package mail

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/textproto"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-sasl"
	"github.com/emersion/go-smtp"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/channels/feed"
	"aktenfuchs/internal/channels/feed/feedtest"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
)

const printer = "printer@example.org"

type smtpTest struct {
	*apptest.Server
	ing              *feedtest.Ingestor
	r                *receiver
	plain, encrypted string
	stop             func()
}

func startSMTP(t *testing.T, change func(*config.Config)) *smtpTest {
	t.Helper()
	ing := &feedtest.Ingestor{}
	s := serveSMTP(t, apptest.New(t, apptest.Options{Modules: []func(*app.App) error{ing.Register}, Config: func(c *config.Config) {
		withSMTP(t, c)
		c.MaxUpload = 1 << 20
		if change != nil {
			change(c)
		}
	}}))
	s.ing = ing
	return s
}

func withSMTP(t *testing.T, c *config.Config) {
	t.Helper()
	cert := feedtest.NewCert(t, true)
	c.SMTPListen, c.SMTPTLSListen, c.SMTPDomain = "127.0.0.1:0", "127.0.0.1:0", "scan.example.org"
	c.SMTPTLSCertFile, c.SMTPTLSKeyFile = cert.CertFile, cert.KeyFile
}

func serveSMTP(t *testing.T, on *apptest.Server) *smtpTest {
	t.Helper()
	s := &smtpTest{Server: on, r: newReceiver(on.App)}
	s.r.loginWait = 0
	ready := make(chan struct{})
	s.r.onListening = func(plain, encrypted net.Addr) {
		if plain != nil {
			s.plain = plain.String()
		}
		if encrypted != nil {
			s.encrypted = encrypted.String()
		}
		close(ready)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.r.run(ctx) }()
	s.stop = func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
		done <- nil
	}
	t.Cleanup(s.stop)
	select {
	case <-ready:
	case err := <-done:
		t.Fatal(err)
	}
	return s
}

func (s *smtpTest) channel(t *testing.T, p dbtest.Person, address, password string, senders ...string) feed.Channel {
	return feedtest.Channel(t, s.Server, p, model.ChannelSMTP, feed.Config{Address: address, AllowedSenders: senders}, password)
}

func insecure() *tls.Config { return &tls.Config{InsecureSkipVerify: true} }

func (s *smtpTest) dial(t *testing.T, user, password string) *smtp.Client {
	t.Helper()
	c, err := smtp.DialTLS(s.encrypted, insecure())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if user != "" {
		if err := c.Auth(sasl.NewPlainClient("", user, password)); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

func send(c *smtp.Client, from, body string, to ...string) error {
	return c.SendMail(from, to, strings.NewReader(body))
}

func code(err error) int {
	var e *smtp.SMTPError
	if errors.As(err, &e) {
		return e.Code
	}
	return 0
}

func message(id, subject string) string {
	return strings.ReplaceAll(fmt.Sprintf(`From: =?utf-8?q?B=C3=BCro?= <printer@example.org>
To: anna@scan.example.org
Subject: %s
Message-ID: <%s>
Date: Mon, 05 Jan 2026 10:00:00 +0000
MIME-Version: 1.0
Content-Type: text/plain

.starts with a dot
`, subject, id), "\n", "\r\n")
}

func TestSMTPDelivery(t *testing.T) {
	t.Parallel()
	s := startSMTP(t, nil)
	anna, ben := s.User("Anna"), s.User("Ben")
	ca := s.channel(t, anna, "anna@scan.example.org", "geheim123")
	s.channel(t, anna, "private@scan.example.org", "anderes123")
	cb := s.channel(t, ben, "ben@scan.example.org", "benbenben")
	s.channel(t, ben, "open@scan.example.org", "", "*@example.org")
	off := s.channel(t, anna, "off@scan.example.org", "geheim123")
	s.Exec(`update channels set enabled = false where id = $1`, off.ID)

	// STARTTLS and LOGIN, with TLS 1.2 and an old cipher, as old printers have.
	old := insecure()
	old.MaxVersion, old.CipherSuites = tls.VersionTLS12, []uint16{tls.TLS_ECDHE_RSA_WITH_AES_128_CBC_SHA}
	c, err := smtp.DialStartTLS(s.plain, old)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if err := c.Auth(sasl.NewLoginClient("Anna@scan.example.org", "geheim123")); err != nil {
		t.Fatal(err)
	}
	body := message("1@example.org", "=?utf-8?q?Rechnung_M=C3=A4rz?=")
	if err := send(c, printer, body, "Anna@Scan.example.org"); err != nil {
		t.Fatal(err)
	}
	got := s.ing.Taken()
	if len(got) != 1 {
		t.Fatalf("%d mails", len(got))
	}
	want := model.Source{Kind: model.SourceSMTP, From: printer, Subject: "Rechnung März", MessageID: "1@example.org"}
	if g := got[0]; g.Channel != ca.ID || g.Tenant != anna.Tenant || g.Source != want || g.Name != "Rechnung März.eml" || g.MIME != "message/rfc822" || string(g.Data) != body {
		t.Errorf("%+v\n%q", g, g.Data)
	}
	if n := dbtest.Get[int](s.Env, `select count(*) from channels where id = $1 and last_ok_at is not null and last_error is null`, ca.ID); n != 1 {
		t.Error("health is not stored")
	}

	// The printer sends again: 250, but nothing new.
	if err := send(c, printer, body, "anna@scan.example.org"); err != nil {
		t.Error(err)
	}
	if n := len(s.ing.Taken()); n != 1 {
		t.Errorf("%d mails after sending again", n)
	}

	// One login is good for all channels of its owner, and for nobody else's.
	c = s.dial(t, "anna@scan.example.org", "geheim123")
	for to, want := range map[string]int{
		"private@scan.example.org": 0, "open@scan.example.org": 0,
		"ben@scan.example.org": 550, "off@scan.example.org": 550, "nobody@scan.example.org": 550, "someone@elsewhere.example.net": 550,
	} {
		if err := send(c, printer, message(to, to), to); code(err) != want {
			t.Errorf("to %s: %v, want %d", to, err, want)
		}
		_ = c.Reset()
	}
	for _, g := range s.ing.Taken() {
		if g.Channel == cb.ID {
			t.Error("anna's login delivered to ben")
		}
	}
	// Without login all but the open one look the same.
	c = s.dial(t, "", "")
	answers := map[string]bool{}
	for _, to := range []string{"anna@scan.example.org", "off@scan.example.org", "nobody@scan.example.org"} {
		err := send(c, printer, body, to)
		if code(err) != 550 {
			t.Errorf("%s without login: %v", to, err)
		} else {
			answers[err.Error()] = true
		}
		_ = c.Reset()
	}
	if err := send(c, "x@evil.example.net", body, "open@scan.example.org"); code(err) != 550 {
		t.Errorf("sender not allowed: %v", err)
	} else {
		answers[err.Error()] = true
	}
	if len(answers) != 1 {
		t.Errorf("the answers tell addresses apart: %v", answers)
	}
}

// 250 means stored. Anything that may pass is 451, the rest 554.
func TestSMTPAnswersAfterStoring(t *testing.T) {
	t.Parallel()
	s := startSMTP(t, nil)
	anna, ben := s.User("Anna"), s.User("Ben")
	s.channel(t, anna, "anna@scan.example.org", "", printer)
	b := s.channel(t, ben, "ben@scan.example.org", "", printer)
	var itemCode string
	var fail error
	s.ing.Answer = func(tk feedtest.Taken) (string, error) {
		if tk.Channel == b.ID {
			return itemCode, fail
		}
		return "", nil
	}
	c := s.dial(t, "", "")
	both := []string{"anna@scan.example.org", "ben@scan.example.org"}
	body := message("1@example.org", "Scan")
	for _, tt := range []struct {
		code string
		err  error
		want int
	}{{"", errors.New("disk of host db1 is full"), 451}, {"internal", nil, 451}, {"too_large", nil, 554}, {"", nil, 0}} {
		itemCode, fail = tt.code, tt.err
		err := send(c, printer, body, both...)
		if code(err) != tt.want {
			t.Errorf("%+v: %v", tt, err)
		}
		if err != nil && strings.Contains(err.Error(), "db1") {
			t.Errorf("the answer tells about the inside: %v", err)
		}
	}
	// Anna's copy arrived with the first try and was not taken in again.
	count := map[model.ID]int{}
	for _, g := range s.ing.Taken() {
		count[g.Tenant]++
	}
	if count[anna.Tenant] != 1 || count[ben.Tenant] != 1 {
		t.Errorf("%v", count)
	}
}

func TestSMTPLimits(t *testing.T) {
	t.Parallel()
	s := startSMTP(t, nil)
	anna := s.User("Anna")
	s.channel(t, anna, "anna@scan.example.org", "", printer)
	c := s.dial(t, "", "")
	big := message("1@example.org", "Scan") + strings.Repeat(strings.Repeat("x", 76)+"\r\n", 40000)
	if err := send(c, printer, big, "anna@scan.example.org"); code(err) != 552 {
		t.Errorf("too large: %v", err)
	}
	c = s.dial(t, "", "")
	if err := c.Mail(printer, nil); err != nil {
		t.Fatal(err)
	}
	for i := range maxRecipients + 1 {
		if err := c.Rcpt("anna@scan.example.org", nil); (err == nil) != (i < maxRecipients) {
			t.Errorf("recipient %d: %v", i+1, err)
		}
	}
	// The connection breaks in the middle.
	c = s.dial(t, "", "")
	if err := c.Mail(printer, nil); err != nil {
		t.Fatal(err)
	}
	if err := c.Rcpt("anna@scan.example.org", nil); err != nil {
		t.Fatal(err)
	}
	w, err := c.Data()
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(w, message("2@example.org", "Half"))
	_ = c.Close()
	time.Sleep(200 * time.Millisecond)
	if n := len(s.ing.Taken()); n != 0 {
		t.Errorf("%d mails were taken in", n)
	}
	if files, err := os.ReadDir(s.App.Config.TempDir); err != nil || len(files) != 0 {
		t.Errorf("temporary files left: %v %v", files, err)
	}
}

func TestSMTPLoginNeedsTLS(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		change func(*config.Config)
		want   bool
	}{
		"with certificate": {nil, false},
		"without certificate": {func(c *config.Config) {
			c.SMTPTLSListen, c.SMTPTLSCertFile, c.SMTPTLSKeyFile = "", "", ""
		}, false},
		"allowed by the administrator": {func(c *config.Config) { c.SMTPInsecureAuth = true }, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := startSMTP(t, tt.change)
			s.channel(t, s.User("Anna"), "anna@scan.example.org", "geheim123")
			c, err := smtp.Dial(s.plain)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = c.Close() }()
			if offered, _ := c.Extension("AUTH"); offered != tt.want {
				t.Errorf("AUTH offered: %v", offered)
			}
			if err := c.Auth(sasl.NewPlainClient("", "anna@scan.example.org", "geheim123")); (err == nil) != tt.want {
				t.Errorf("login: %v", err)
			}
		})
	}
}

// Many devices share one address: behind a router, or a load balancer that
// hides them. The mistakes of one must not stop the others.
func TestSMTPThrottlesFailedLogins(t *testing.T) {
	t.Parallel()
	s := startSMTP(t, nil)
	s.channel(t, s.User("Anna"), "anna@scan.example.org", "geheim123456")
	s.channel(t, s.User("Ben"), "ben@scan.example.org", "geheim654321")
	login := func(user, password string) int {
		c := s.dial(t, "", "")
		defer func() { _ = c.Close() }()
		return code(c.Auth(sasl.NewPlainClient("", user, password)))
	}
	for i := range 10 {
		if got := login("ben@scan.example.org", "wrong"); got != 535 {
			t.Fatalf("attempt %d: %d", i, got)
		}
	}
	if got := login("Ben@scan.example.org", "geheim654321"); got != 454 {
		t.Errorf("ben after too many: %d, want 454", got)
	}
	if got := login("anna@scan.example.org", "geheim123456"); got != 0 {
		t.Errorf("anna behind the same address: %d", got)
	}

	// Trying one user after the other still ends.
	stopped := false
	for i := 0; i < 1000 && !stopped; i++ {
		_, err := s.r.login("192.0.2.1", fmt.Sprintf("guess%d@scan.example.org", i), "x")
		stopped = code(err) == 454
	}
	if !stopped {
		t.Error("one address may try any number of users")
	}
}

func TestSMTPRefusedRecipientsOfOthers(t *testing.T) {
	t.Parallel()
	s := startSMTP(t, nil)
	s.channel(t, s.User("Anna"), "anna@scan.example.org", "geheim123456")
	stranger := s.dial(t, "", "")
	for range unknownPerPeer {
		if err := stranger.Mail(printer, nil); err != nil {
			t.Fatal(err)
		}
		if got := code(stranger.Rcpt("guess@scan.example.org", nil)); got != 550 {
			t.Fatalf("stranger: %d", got)
		}
		if err := stranger.Reset(); err != nil {
			t.Fatal(err)
		}
	}
	if err := stranger.Mail(printer, nil); err != nil {
		t.Fatal(err)
	}
	if got := code(stranger.Rcpt("guess@scan.example.org", nil)); got != 454 {
		t.Errorf("stranger after too many: %d, want 454", got)
	}
	if err := send(s.dial(t, "anna@scan.example.org", "geheim123456"), printer, message("1@x", "Scan"), "anna@scan.example.org"); err != nil {
		t.Errorf("a printer with a login, behind the same address: %v", err)
	}
}

func TestSMTPFinishesBeforeStopping(t *testing.T) {
	t.Parallel()
	s := startSMTP(t, nil)
	s.channel(t, s.User("Anna"), "anna@scan.example.org", "", printer)
	began := make(chan struct{})
	s.ing.Answer = func(feedtest.Taken) (string, error) {
		close(began)
		time.Sleep(300 * time.Millisecond)
		return "", nil
	}
	c := s.dial(t, "", "")
	sent := make(chan error, 1)
	go func() { sent <- send(c, printer, message("1@example.org", "Scan"), "anna@scan.example.org") }()
	<-began
	s.stop()
	if n := len(s.ing.Taken()); n != 1 {
		t.Errorf("%d mails stored", n)
	}
	if err := <-sent; err != nil {
		// The answer may be lost with the connection; the mail then comes again.
		t.Logf("client: %v", err)
	}
}

// Stopping right after the start must not hang.
func TestSMTPStopsAtOnce(t *testing.T) {
	t.Parallel()
	s := startSMTP(t, nil)
	s.stop()
	for range 300 {
		ctx, cancel := context.WithCancel(t.Context())
		r := newReceiver(s.App)
		r.onListening = func(_, _ net.Addr) { cancel() }
		done := make(chan error, 1)
		go func() { done <- r.run(ctx) }()
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("does not stop")
		}
	}
}

func TestSMTPRefusesOldTLS(t *testing.T) {
	t.Parallel()
	s := startSMTP(t, nil)
	old := insecure()
	old.MinVersion, old.MaxVersion = tls.VersionTLS10, tls.VersionTLS11
	if c, err := tls.Dial("tcp", s.encrypted, old); err == nil {
		_ = c.Close()
		t.Error("TLS 1.1 was accepted")
	}
}

func TestSMTPRenewedCertificate(t *testing.T) {
	t.Parallel()
	s := startSMTP(t, nil)
	serial := func() string {
		c, err := tls.Dial("tcp", s.encrypted, insecure())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
		return c.ConnectionState().PeerCertificates[0].SerialNumber.String()
	}
	before := serial()
	next := feedtest.NewCert(t, true)
	for from, to := range map[string]string{next.CertFile: s.App.Config.SMTPTLSCertFile, next.KeyFile: s.App.Config.SMTPTLSKeyFile} {
		b, err := os.ReadFile(from)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(to, b, 0o600); err != nil {
			t.Fatal(err)
		}
		later := time.Now().Add(time.Minute)
		if err := os.Chtimes(to, later, later); err != nil {
			t.Fatal(err)
		}
	}
	if serial() == before {
		t.Error("still the old certificate")
	}
}

func TestSMTPCheck(t *testing.T) {
	t.Parallel()
	s := startSMTP(t, nil)
	c := s.channel(t, s.User("Anna"), "anna@scan.example.org", "geheim123")
	s.App.Config.SMTPListen, s.App.Config.SMTPTLSListen = s.plain, s.encrypted
	if detail, err := Check(t.Context(), s.App, c); err != nil {
		t.Errorf("%q, %v", detail, err)
	}
	s.App.Config.SMTPTLSCertFile = ""
	if _, err := Check(t.Context(), s.App, c); err == nil || !strings.Contains(err.Error(), "cannot log in") {
		t.Errorf("without certificate: %v", err)
	}
	c.Password = ""
	if _, err := Check(t.Context(), s.App, c); err == nil {
		t.Error("nobody can deliver, but the check is happy")
	}
}

func TestLimitedListener(t *testing.T) {
	t.Parallel()
	s := startSMTP(t, nil)
	var open []net.Conn
	for range maxConnsPerPeer + 1 {
		c, err := net.Dial("tcp", s.plain)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
		_ = c.SetDeadline(time.Now().Add(5 * time.Second))
		if _, err := textproto.NewConn(c).ReadLine(); err != nil {
			break
		}
		open = append(open, c)
	}
	if len(open) != maxConnsPerPeer {
		t.Errorf("%d connections, want %d", len(open), maxConnsPerPeer)
	}
}

// A few addresses with many connections leave room for a printer.
func TestListenerKeepsRoom(t *testing.T) {
	t.Parallel()
	l := limit(nil)
	for i := range 20 {
		for range 10 {
			l.enter(fmt.Sprintf("192.0.2.%d", i))
		}
	}
	if !l.enter("198.51.100.1") {
		t.Error("no place left for another address")
	}
}

// Somebody unknown who sends a little now and then loses the connection; a
// device that has logged in may be slow.
func TestStrangersDoNotStay(t *testing.T) {
	t.Parallel()
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = inner.Close() }()
	l := limit(inner)
	l.idle, l.stranger, l.session = 200*time.Millisecond, 300*time.Millisecond, 900*time.Millisecond
	stays := func(known bool) time.Duration {
		out, err := net.Dial("tcp", inner.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = out.Close() }()
		in, err := l.Accept()
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = in.Close() }()
		if known {
			trust(tls.Server(in, &tls.Config{}))
		}
		start := time.Now()
		go func() {
			for {
				if _, err := out.Write([]byte("x")); err != nil {
					return
				}
				time.Sleep(20 * time.Millisecond)
			}
		}()
		for b := make([]byte, 1); ; {
			if _, err := in.Read(b); err != nil {
				return time.Since(start)
			}
		}
	}
	if d := stays(false); d > 700*time.Millisecond {
		t.Errorf("a stranger stays %v", d)
	}
	if d := stays(true); d < 700*time.Millisecond || d > 3*time.Second {
		t.Errorf("a known device stays %v", d)
	}
}

func TestLookupsEndWithTheServer(t *testing.T) {
	t.Parallel()
	s := startSMTP(t, nil)
	s.channel(t, s.User("Anna"), "open@scan.example.org", "", "*@example.org")
	x := &session{r: s.r, peer: "192.0.2.1", from: printer}
	if err := x.Rcpt("open@scan.example.org", nil); err != nil {
		t.Fatal(err)
	}
	s.r.cancel()
	if err := x.Rcpt("open@scan.example.org", nil); code(err) != 451 {
		t.Errorf("after the end: %v", err)
	}
}

func TestSMTPMetrics(t *testing.T) {
	t.Parallel()
	s := startSMTP(t, nil)
	anna := s.User("Anna")
	s.channel(t, anna, "anna@scan.example.org", "geheim123")
	s.channel(t, anna, "open@scan.example.org", "", printer)
	s.channel(t, anna, "new@scan.example.org", "")
	body := message("1@example.org", "Scan")
	c := s.dial(t, "anna@scan.example.org", "geheim123")
	for range 2 {
		if err := send(c, printer, body, "anna@scan.example.org"); err != nil {
			t.Fatal(err)
		}
	}
	s.HasMetrics(`smtp_connections 1`)
	if err := s.dial(t, "", "").Auth(sasl.NewPlainClient("", "anna@scan.example.org", "wrong")); err == nil {
		t.Error("a wrong password works")
	}
	for from, to := range map[string]string{printer: "nobody@scan.example.org", "a@example.org": "anna@scan.example.org",
		"b@example.org": "new@scan.example.org", "stranger@example.net": "open@scan.example.org"} {
		c := s.dial(t, "", "")
		if err := send(c, from, body, to); err == nil {
			t.Errorf("%s accepts %s", to, from)
		}
		_ = c.Close() // there is a limit for one address
	}
	s.HasMetrics(`mails_total{result="taken",via="smtp"} 1`, `mails_total{result="known",via="smtp"} 1`,
		`smtp_logins_total{result="ok"} 1`, `smtp_logins_total{result="refused"} 1`,
		`smtp_recipients_refused_total{reason="unknown"} 1`, `smtp_recipients_refused_total{reason="login"} 1`,
		`smtp_recipients_refused_total{reason="not_ready"} 1`, `smtp_recipients_refused_total{reason="sender"} 1`,
		`smtp_certificate_expiry_timestamp_seconds `)
}
