package mail

import (
	"bufio"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapserver"
	"github.com/emersion/go-imap/v2/imapserver/imapmemserver"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/channels/feed"
	"aktenfuchs/internal/channels/feed/feedtest"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
)

const (
	mailLogin    = "anna@example.org"
	mailPassword = "geheim123"
)

type imapTest struct {
	*apptest.Server
	ing  *feedtest.Ingestor
	user *imapmemserver.User
	c    feed.Channel
}

// startIMAP runs a mail server on this machine. more are its capabilities
// besides the basic ones.
func startIMAP(t *testing.T, change func(*feed.Config), more ...imap.Cap) *imapTest {
	t.Helper()
	x := &imapTest{ing: &feedtest.Ingestor{}}
	user, conf := serveIMAP(t, more...)
	x.user = user
	x.Server = apptest.New(t, apptest.Options{Modules: []func(*app.App) error{x.ing.Register}, Config: func(c *config.Config) { c.MaxUpload = 1 << 20 }})
	if change != nil {
		change(&conf)
	}
	x.c = feedtest.Channel(t, x.Server, x.User("Anna"), model.ChannelIMAP, conf, mailPassword)
	return x
}

// refusals makes the server of a user answer some requests with NO, from the
// next connection on.
var refusals sync.Map

func (x *imapTest) refuse(f func(o *imap.FetchOptions, uids imap.NumSet) error) {
	refusals.Store(x.user, f)
}

type refusing struct {
	imapserver.Session
	refuse func(*imap.FetchOptions, imap.NumSet) error
	user   *imapmemserver.User
}

func (r refusing) Fetch(w *imapserver.FetchWriter, uids imap.NumSet, o *imap.FetchOptions) error {
	if err := r.refuse(o, uids); err != nil {
		return err
	}
	return r.Session.Fetch(w, uids, o)
}

var searchRefusals sync.Map

func (r refusing) Search(kind imapserver.NumKind, c *imap.SearchCriteria, o *imap.SearchOptions) (*imap.SearchData, error) {
	if f, ok := searchRefusals.Load(r.user); ok && len(c.Or) > 0 {
		if err := f.(func() error)(); err != nil {
			return nil, err
		}
	}
	return r.Session.Search(kind, c, o)
}

func serveIMAP(t *testing.T, more ...imap.Cap) (*imapmemserver.User, feed.Config) {
	t.Helper()
	user := imapmemserver.NewUser(mailLogin, mailPassword)
	mem := imapmemserver.New()
	mem.AddUser(user)
	for _, box := range []string{"INBOX", "Fertig"} {
		if err := user.Create(box, nil); err != nil {
			t.Fatal(err)
		}
	}
	caps := imap.CapSet{imap.CapIMAP4rev1: {}}
	for _, c := range more {
		caps[c] = struct{}{}
	}
	cert := feedtest.NewCert(t, false)
	srv := imapserver.New(&imapserver.Options{
		NewSession: func(*imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
			if refuse, ok := refusals.Load(user); ok {
				return refusing{mem.NewSession(), refuse.(func(*imap.FetchOptions, imap.NumSet) error), user}, nil, nil
			}
			return mem.NewSession(), nil, nil
		},
		Caps: caps, Logger: log.New(io.Discard, "", 0),
	})
	l, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert.TLS}})
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })

	host, port, _ := net.SplitHostPort(l.Addr().String())
	n, _ := strconv.Atoi(port)
	conf, wrong := feed.ParseConfig(model.ChannelIMAP, map[string]any{"host": host, "port": n, "username": mailLogin, "certSha256": cert.Pin, "allowLocal": true})
	if len(wrong) > 0 {
		t.Fatal(wrong)
	}
	return user, conf
}

func (x *imapTest) add(t *testing.T, body string, at time.Time) {
	t.Helper()
	if _, err := x.user.Append("INBOX", literal{strings.NewReader(body)}, &imap.AppendOptions{Time: at}); err != nil {
		t.Fatal(err)
	}
}

type literal struct{ *strings.Reader }

func (l literal) Size() int64 { return l.Reader.Size() }

func (x *imapTest) poll(t *testing.T) (feed.Result, error) {
	t.Helper()
	return fetch(t.Context(), x.App, feedtest.Reload(t, x.Server, x.c.ID))
}

func (x *imapTest) ok(t *testing.T) feed.Result {
	t.Helper()
	res, err := x.poll(t)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func (x *imapTest) subjects() (s []string) {
	for _, g := range x.ing.Taken() {
		s = append(s, g.Source.Subject)
	}
	return s
}

func (x *imapTest) count(t *testing.T, box string) uint32 {
	t.Helper()
	d, err := x.user.Status(box, &imap.StatusOptions{NumMessages: true, NumDeleted: true})
	if err != nil {
		t.Fatal(err)
	}
	if *d.NumDeleted != 0 {
		t.Errorf("%d mails in %s are marked as deleted", *d.NumDeleted, box)
	}
	return *d.NumMessages
}

func mailNo(i int) string {
	return message(fmt.Sprintf("%d@example.org", i), fmt.Sprintf("Mail %d", i))
}

func TestIMAPFetch(t *testing.T) {
	t.Parallel()
	x := startIMAP(t, nil)
	now := time.Now()
	x.add(t, mailNo(1), now.AddDate(-1, 0, 0)) // was there long before
	x.add(t, mailNo(2), now.AddDate(0, 0, -3))
	x.add(t, mailNo(3), now)
	x.ok(t)
	if got := x.subjects(); !slices.Equal(got, []string{"Mail 2", "Mail 3"}) {
		t.Errorf("first poll: %v", got)
	}
	if g := x.ing.Taken()[0]; g.Source.Kind != model.SourceMail || g.Source.MessageID != "2@example.org" || string(g.Data) != mailNo(2) {
		t.Errorf("%+v", g)
	}
	x.ok(t)
	if got := x.subjects(); len(got) != 2 {
		t.Errorf("second poll took mails again: %v", got)
	}
	// Somebody moves an old mail into the folder: wanted.
	x.add(t, mailNo(4), now.AddDate(-5, 0, 0))
	x.ok(t)
	if got := x.subjects(); !slices.Equal(got, []string{"Mail 2", "Mail 3", "Mail 4"}) {
		t.Errorf("moved mail: %v", got)
	}
	if n := x.count(t, "INBOX"); n != 4 {
		t.Errorf("%d mails left in the mailbox", n)
	}
	// Fetched mails have the keyword and are still unread.
	b, err := openIMAP(t.Context(), x.App, feedtest.Reload(t, x.Server, x.c.ID))
	if err != nil {
		t.Fatal(err)
	}
	defer b.close()
	for flag, want := range map[imap.Flag]int{feed.DefaultKeyword: 3, imap.FlagSeen: 0} {
		found, err := b.UIDSearch(&imap.SearchCriteria{Flag: []imap.Flag{flag}}, nil).Wait()
		if err != nil || len(found.AllUIDs()) != want {
			t.Errorf("%s on %v, want %d, %v", flag, found.AllUIDs(), want, err)
		}
	}
	dbtest.CheckIsolation(x.Env)
}

func TestIMAPMove(t *testing.T) {
	t.Parallel()
	for _, canMove := range []bool{true, false} {
		var caps []imap.Cap
		if canMove {
			caps = append(caps, imap.CapMove)
		}
		x := startIMAP(t, func(c *feed.Config) { c.MoveTo = "Fertig" }, caps...)
		x.add(t, mailNo(1), time.Now())
		x.ok(t)
		in, done := x.count(t, "INBOX"), x.count(t, "Fertig")
		if canMove && (in != 0 || done != 1) || !canMove && (in != 1 || done != 0) {
			t.Errorf("MOVE %v: %d in the inbox, %d moved", canMove, in, done)
		}
		if _, err := Check(t.Context(), x.App, feedtest.Reload(t, x.Server, x.c.ID)); (err == nil) != canMove {
			t.Errorf("MOVE %v: check says %v", canMove, err)
		}
	}
	x := startIMAP(t, func(c *feed.Config) { c.MoveTo = "Gibt es nicht" }, imap.CapMove)
	x.add(t, mailNo(1), time.Now())
	if res := x.ok(t); !strings.Contains(res.Note, "Gibt es nicht") {
		t.Errorf("note %q", res.Note)
	}
	if err := x.user.Create("Gibt es nicht", nil); err != nil {
		t.Fatal(err)
	}
	if res := x.ok(t); res.Note != "" || x.count(t, "Gibt es nicht") != 1 || len(x.ing.Taken()) != 1 {
		t.Errorf("the move is not made up for: %+v", res)
	}
}

func TestIMAPRenumbered(t *testing.T) {
	t.Parallel()
	x := startIMAP(t, nil)
	x.add(t, mailNo(1), time.Now())
	x.add(t, mailNo(2), time.Now())
	x.ok(t)
	if err := x.user.Delete("INBOX"); err != nil {
		t.Fatal(err)
	}
	if err := x.user.Create("INBOX", nil); err != nil {
		t.Fatal(err)
	}
	for _, i := range []int{3, 2, 1} { // other numbers for the same mails
		x.add(t, mailNo(i), time.Now())
	}
	x.ok(t)
	x.add(t, mailNo(4), time.Now())
	x.ok(t)
	if got := x.subjects(); !slices.Equal(got, []string{"Mail 1", "Mail 2", "Mail 3", "Mail 4"}) {
		t.Errorf("%v", got)
	}
}

func TestIMAPContinuesAfterErrors(t *testing.T) {
	t.Parallel()
	x := startIMAP(t, nil)
	for i := range 4 {
		x.add(t, mailNo(i), time.Now())
	}
	bad := true
	x.ing.Answer = func(tk feedtest.Taken) (string, error) {
		switch {
		case tk.Source.Subject == "Mail 1" && bad:
			return "", errors.New("does not work")
		case tk.Source.Subject == "Mail 2":
			return "empty", nil // final
		}
		return "", nil
	}
	if _, err := x.poll(t); err == nil {
		t.Error("the failure is not reported")
	}
	if got := x.subjects(); !slices.Equal(got, []string{"Mail 0", "Mail 3"}) {
		t.Errorf("one bad mail stops the others: %v", got)
	}
	bad = false
	if res := x.ok(t); !strings.Contains(res.Note, "could not be taken in: 1") {
		t.Errorf("note %q", res.Note)
	}
	if got := x.subjects(); !slices.Equal(got, []string{"Mail 0", "Mail 3", "Mail 1"}) {
		t.Errorf("not made up for: %v", got)
	}

	// While nothing can be stored at all, no mail is given up.
	x.ing.Answer = func(feedtest.Taken) (string, error) { return "", app.ErrUnavailable }
	x.add(t, mailNo(5), time.Now())
	for range maxTries + 1 {
		if _, err := x.poll(t); err == nil {
			t.Fatal("no error")
		}
	}
	x.ing.Answer = nil
	x.ok(t)
	if got := x.subjects(); !slices.Contains(got, "Mail 5") {
		t.Errorf("mail 5 is lost: %v", got)
	}
}

// A mail that never works is given up, and stays in the mailbox.
func TestIMAPGivesUp(t *testing.T) {
	t.Parallel()
	x := startIMAP(t, nil)
	x.add(t, mailNo(1), time.Now())
	x.ing.Answer = func(tk feedtest.Taken) (string, error) {
		if tk.Source.Subject == "Mail 1" {
			return "", errors.New("does not work")
		}
		return "", nil
	}
	for i := range maxTries { // others work meanwhile
		x.add(t, mailNo(100+i), time.Now())
		if _, err := x.poll(t); err == nil {
			t.Fatal("no error")
		}
	}
	if res := x.ok(t); res.Note == "" {
		t.Error("nobody is told")
	}
	if n := x.count(t, "INBOX"); n != 1+maxTries {
		t.Errorf("%d mails in the mailbox", n)
	}
}

func TestIMAPManyMails(t *testing.T) {
	t.Parallel()
	x := startIMAP(t, nil)
	old := time.Now().AddDate(-1, 0, 0)
	for i := range 3000 {
		x.add(t, mailNo(i), old)
	}
	for i := range batch + 20 {
		x.add(t, mailNo(10000+i), time.Now())
	}
	if res := x.ok(t); !res.More || len(x.ing.Taken()) != batch {
		t.Errorf("first poll: %+v, %d mails", res, len(x.ing.Taken()))
	}
	if res := x.ok(t); res.More || len(x.ing.Taken()) != batch+20 {
		t.Errorf("second poll: %+v, %d mails", res, len(x.ing.Taken()))
	}
}

func TestIMAPProblems(t *testing.T) {
	t.Parallel()
	x := startIMAP(t, nil)
	for name, tt := range map[string]struct {
		change func(*feed.Channel)
		want   string
	}{
		"password": {func(c *feed.Channel) { c.Password = "falsch" }, "refused user name or password"},
		"folder":   {func(c *feed.Channel) { c.Config.Folder = "Rechnungen" }, "“Rechnungen” does not exist"},
		"cert":     {func(c *feed.Channel) { c.Config.CertSHA256 = "" }, "SHA-256 fingerprint"},
		"local":    {func(c *feed.Channel) { c.Config.AllowLocal = false }, "administrator"},
	} {
		c := x.c
		tt.change(&c)
		_, err := Check(t.Context(), x.App, c)
		text, known := feed.Explain(err)
		if err == nil || !known || !strings.Contains(text, tt.want) || strings.Contains(text, mailPassword) {
			t.Errorf("%s: %q (%v)", name, text, err)
		}
		if _, err := fetch(t.Context(), x.App, c); err == nil {
			t.Errorf("%s: fetching works", name)
		}
	}
	if detail, err := Check(t.Context(), x.App, x.c); err != nil || !strings.Contains(detail, "INBOX") {
		t.Errorf("%q, %v", detail, err)
	}
}

// Port 143: the connection is upgraded before the login.
func TestIMAPUpgrade(t *testing.T) {
	t.Parallel()
	mem, user := imapmemserver.New(), imapmemserver.NewUser(mailLogin, mailPassword)
	mem.AddUser(user)
	if err := user.Create("INBOX", nil); err != nil {
		t.Fatal(err)
	}
	cert := feedtest.NewCert(t, false)
	srv := imapserver.New(&imapserver.Options{
		NewSession: func(*imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
			return mem.NewSession(), nil, nil
		},
		TLSConfig: &tls.Config{Certificates: []tls.Certificate{cert.TLS}}, Logger: log.New(io.Discard, "", 0),
	})
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(l) }()
	defer func() { _ = srv.Close() }()
	c := localIMAP(t, l)
	c.Config.CertSHA256 = cert.Pin
	b, err := openBox(t.Context(), c, true, passwordLogin(c))
	if err != nil {
		t.Fatal(err)
	}
	b.close()
	c.Config.CertSHA256 = feedtest.NewCert(t, false).Pin
	if _, err := openBox(t.Context(), c, true, passwordLogin(c)); err == nil {
		t.Error("another certificate is accepted")
	}
}

// A server without encryption, or somebody in between who hides it, never gets
// the password.
func TestIMAPNeverInClear(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]string{
		"refused": "%s NO not here\r\n",
		"ignored": "%s OK go on\r\n* OK still in clear\r\n",
	} {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		heard := make(chan string, 1)
		go func() {
			c, err := l.Accept()
			if err != nil {
				heard <- ""
				return
			}
			_, _ = io.WriteString(c, "* OK [CAPABILITY IMAP4rev1 AUTH=PLAIN] hello\r\n")
			_ = c.SetReadDeadline(time.Now().Add(time.Second))
			r := bufio.NewReader(c)
			line, _ := r.ReadString('\n')
			_, _ = fmt.Fprintf(c, answer, strings.Fields(line + " x")[0])
			rest, _ := io.ReadAll(io.LimitReader(r, 4096))
			_ = c.Close()
			heard <- line + string(rest)
		}()
		_, err = openBox(t.Context(), localIMAP(t, l), true, passwordLogin(feed.Channel{}))
		if err == nil {
			t.Errorf("%s: opened", name)
		}
		if text, _ := feed.Explain(err); name == "refused" && !strings.Contains(text, "no encryption") {
			t.Errorf("%s: %q", name, text)
		}
		got := <-heard
		if !strings.Contains(got, "STARTTLS") {
			t.Errorf("%s: the test missed its point, the server heard %q", name, got)
		}
		if strings.Contains(got, "LOGIN") || strings.Contains(got, "AUTHENTICATE") || strings.Contains(got, mailPassword) {
			t.Errorf("%s: login in clear: %q", name, got)
		}
		_ = l.Close()
	}
}

func localIMAP(t *testing.T, l net.Listener) feed.Channel {
	t.Helper()
	_, port, _ := net.SplitHostPort(l.Addr().String())
	n, err := strconv.Atoi(port)
	if err != nil {
		t.Fatal(err)
	}
	return feed.Channel{Password: mailPassword, Config: feed.Config{Host: "127.0.0.1", Port: n, Username: mailLogin, Folder: "INBOX", AllowLocal: true}}
}

// When nothing works, that is not the fault of the mails.
func TestIMAPOutageGivesUpNothing(t *testing.T) {
	t.Parallel()
	x := startIMAP(t, nil)
	for i := range 5 {
		x.add(t, mailNo(i), time.Now())
	}
	x.ing.Answer = func(feedtest.Taken) (string, error) { return "internal", nil }
	for range 3 * maxTries {
		if _, err := x.poll(t); err == nil {
			t.Fatal("no error")
		}
	}
	x.ing.Answer = nil
	x.ok(t)
	if got := x.subjects(); len(got) != 5 {
		t.Errorf("after the outage: %v", got)
	}
}

// A mail during which the program dies is put aside, all others come.
func TestIMAPDeadlyMail(t *testing.T) {
	t.Parallel()
	x := startIMAP(t, nil)
	for i := range 3 {
		x.add(t, mailNo(i), time.Now())
	}
	died := 0
	x.ing.Answer = func(tk feedtest.Taken) (string, error) {
		if tk.Source.Subject == "Mail 1" {
			died++
			panic("out of memory")
		}
		return "", nil
	}
	for range 5 {
		func() {
			defer func() { _ = recover() }()
			_, _ = x.poll(t)
		}()
	}
	if got := x.subjects(); died != maxCrashes || !slices.Equal(got, []string{"Mail 0", "Mail 2"}) {
		t.Errorf("%d crashes, taken %v", died, got)
	}
}

func TestIMAPReachesFurtherBack(t *testing.T) {
	t.Parallel()
	x := startIMAP(t, nil)
	x.add(t, mailNo(1), time.Now().AddDate(-3, 0, 0))
	x.add(t, mailNo(2), time.Now())
	x.ok(t)
	for _, days := range []int{7, 0} { // less changes nothing, all brings the old one
		x.Exec(`update channels set config = config || jsonb_build_object('sinceDays', $2::int) where id = $1`, x.c.ID, days)
		x.ok(t)
	}
	if got := x.subjects(); !slices.Equal(got, []string{"Mail 2", "Mail 1"}) {
		t.Errorf("%v", got)
	}
}
