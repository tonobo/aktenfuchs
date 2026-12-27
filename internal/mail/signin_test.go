package mail

import (
	"testing"
	"time"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/channels/feed"
	"aktenfuchs/internal/channels/feed/feedtest"
	"aktenfuchs/internal/channels/signin"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
)

const annaMail = "anna@example.org"

// A sign-in that ends costs nothing: what comes meanwhile is fetched after the
// next one, and nothing twice.
func TestFetchWithSignIn(t *testing.T) {
	t.Parallel()
	for _, auth := range []string{signin.Google, signin.Microsoft} {
		t.Run(auth, func(t *testing.T) {
			t.Parallel()
			p := feedtest.NewProvider(t, auth == signin.Microsoft, annaMail)
			ing := &feedtest.Ingestor{}
			s := apptest.New(t, apptest.Options{Modules: []func(*app.App) error{ing.Register}, Config: func(c *config.Config) {
				c.Google, c.Microsoft = p.Client, p.Client
			}})
			conf := signin.Server(s.App.Config, auth)
			conf.Username = annaMail
			days := 30
			conf.Folder, conf.Keyword, conf.SinceDays = "INBOX", "aktenfuchs", &days
			ch := feedtest.Channel(t, s, s.User("Anna"), model.ChannelIMAP, conf, "")
			signedIn := func() {
				t.Helper()
				// The tokens as the callback gets them.
				token := p.SignIn(annaMail)
				sealed, err := feed.Token{Refresh: token, Expires: time.Now().Add(-time.Hour)}.Seal(s.App, feed.TokenContext(ch.ID))
				if err != nil {
					t.Fatal(err)
				}
				s.Exec(`update channels set token = $2 where id = $1`, ch.ID, sealed)
			}
			signedIn()
			due := func() string {
				return dbtest.Get[string](s.Env, `select next_at::text from channel_polls where channel_id = $1`, ch.ID)
			}
			poll := func(code feed.Code, want int) {
				t.Helper()
				_, err := fetch(t.Context(), s.App, feedtest.Reload(t, s, ch.ID))
				if feed.CodeOf(err) != code || (err != nil) != (code != "") {
					t.Errorf("%v, want %q", err, code)
				}
				if n := len(ing.Taken()); n != want {
					t.Errorf("%d mails, want %d", n, want)
				}
			}
			p.Add(annaMail, "INBOX", mailNo(1), time.Now())
			before := due()
			poll("", 1)
			if due() != before {
				t.Error("new tokens make the channel due, so it would never rest")
			}
			n := p.Requests()
			poll("", 1)
			if p.Requests() != n {
				t.Error("a good token was renewed")
			}
			p.Forget()
			p.Add(annaMail, "INBOX", mailNo(2), time.Now())
			poll("", 2)

			p.Withdraw()
			p.Add(annaMail, "INBOX", mailNo(3), time.Now())
			poll(feed.CodeLoginExpired, 2)
			n = p.Requests()
			poll(feed.CodeLoginExpired, 2)
			if p.Requests() != n {
				t.Error("an ended sign-in is tried again")
			}
			signedIn()
			poll("", 3)
			poll("", 3)
		})
	}
}

// A sign-in that happens while the old tokens are renewed is not overwritten.
func TestNewSignInWins(t *testing.T) {
	t.Parallel()
	s := apptest.New(t, apptest.Options{})
	days := 30
	ch := feedtest.Channel(t, s, s.User("Anna"), model.ChannelIMAP, feed.Config{Host: "imap.example.org", Port: 993, Auth: signin.Google, SinceDays: &days}, "")
	store := func(refresh string) {
		sealed, err := feed.Token{Refresh: refresh}.Seal(s.App, feed.TokenContext(ch.ID))
		if err != nil {
			t.Fatal(err)
		}
		s.Exec(`update channels set token = $2 where id = $1`, ch.ID, sealed)
	}
	store("old")
	old := feedtest.Reload(t, s, ch.ID)
	store("new")
	if err := old.SaveToken(t.Context(), s.App, feed.Token{Refresh: "old", Ended: true}); err != nil {
		t.Fatal(err)
	}
	if got := feedtest.Reload(t, s, ch.ID).Token; got.Refresh != "new" || got.Ended {
		t.Errorf("%+v", got)
	}
	// A token is good for the server of its provider only.
	s.App.Config.Google = config.OAuthClient{ID: "x", Secret: "x"}
	if _, _, err := signin.Access(t.Context(), s.App, old, true); err == nil || feed.CodeOf(err) != "" {
		t.Errorf("another server gets the token: %v", err)
	}
}

func TestCleanPassword(t *testing.T) {
	t.Parallel()
	for _, x := range [][3]string{{Gmail, "abcd efgh ijkl mnop", "abcdefghijklmnop"}, {Gmail, "my own pass word", "my own pass word"}, {GMX, "abcd efgh ijkl mnop", "abcd efgh ijkl mnop"}} {
		if got := CleanPassword(x[0], x[1]); got != x[2] {
			t.Errorf("%s %q: %q", x[0], x[1], got)
		}
	}
}

func TestJMAPFolders(t *testing.T) {
	t.Parallel()
	x := startJMAP(t, nil)
	x.srv.add("up", mailNo(1), time.Now())
	x.srv.add("up", mailNo(2), time.Now().AddDate(0, 0, -60))
	list, err := Folders(t.Context(), x.App, x.c)
	if err != nil || len(list) != 3 || list[0].Role != "inbox" || list[1].Name != "Belege" || list[2].Name != "Belege/Fertig" {
		t.Fatalf("%v %+v", err, list)
	}
	x.c.Config.Folder = "Belege"
	if p, err := Look(t.Context(), x.App, x.c); err != nil || p.Mails != 1 || p.WithAttachments != 0 {
		t.Errorf("%v %+v", err, p)
	}
	if err := CreateFolder(t.Context(), x.App, x.c, "aktenfuchs"); err != nil {
		t.Error(err)
	}
	if err := CreateFolder(t.Context(), x.App, x.c, "Belege"); err != nil || x.srv.calls["Mailbox/set"] != 1 {
		t.Errorf("%v %v", err, x.srv.calls)
	}
}
