package channels_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/channels"
	"aktenfuchs/internal/channels/feed/feedtest"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/einvoice/sample"
	"aktenfuchs/internal/mail"
	"aktenfuchs/internal/model"
	"aktenfuchs/migrations"
)

type choiceSummary struct {
	Mine, Listed                                                bool
	Total, Take, Unsure, Leave, Waiting, Taken, Failed, Senders int
	Since                                                       *time.Time
	Batches                                                     []struct {
		ID    model.ID
		Mails int
	}
}

type choiceMail struct{ Key, Choice, Reason string }

type sender struct {
	Sender                     string
	Rule                       *string
	Take, Unsure, Leave, Taken int
	Subjects                   []string
}

// bill is a mail with a PDF of its own number.
func bill(from, subject string, n int, pdf []byte) string {
	return fmt.Sprintf("From: %s\r\nTo: anna@example.org\r\nSubject: %s\r\nMessage-ID: <%d@example.org>\r\nDate: Mon, 05 Jan 2026 10:00:00 +0000\r\nMIME-Version: 1.0\r\n"+
		"Content-Type: multipart/mixed; boundary=x\r\n\r\n--x\r\nContent-Type: text/plain\r\n\r\nHallo\r\n--x\r\nContent-Type: application/pdf\r\n"+
		"Content-Disposition: attachment; filename=\"rechnung-%d.pdf\"\r\nContent-Transfer-Encoding: base64\r\n\r\n%s\r\n--x--\r\n", from, subject, n, n,
		base64.StdEncoding.EncodeToString(append(slices.Clone(pdf), fmt.Sprintf("\n%% %d", n)...)))
}

// twoFiles is a mail with a bill and its terms.
func twoFiles(n int, pdf []byte, names ...string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "From: strom@example.org\r\nSubject: Rechnung %d\r\nMessage-ID: <two%d@example.org>\r\nDate: Mon, 05 Jan 2026 10:00:00 +0000\r\nMIME-Version: 1.0\r\n"+
		"Content-Type: multipart/mixed; boundary=x\r\n\r\n--x\r\nContent-Type: text/plain\r\n\r\nHallo %d\r\n", n, n, n)
	for _, name := range names {
		fmt.Fprintf(&b, "--x\r\nContent-Type: application/pdf\r\nContent-Disposition: attachment; filename=\"%s.pdf\"\r\nContent-Transfer-Encoding: base64\r\n\r\n%s\r\n",
			name, base64.StdEncoding.EncodeToString(append(slices.Clone(pdf), "\n% "+name...)))
	}
	return b.String() + "--x--\r\n"
}

func note(from, subject string, n int) string {
	return fmt.Sprintf("From: %s\r\nSubject: %s\r\nMessage-ID: <%d@example.org>\r\nDate: Mon, 05 Jan 2026 10:00:00 +0000\r\n\r\nHallo\r\n", from, subject, n)
}

func TestChooseMails(t *testing.T) {
	t.Parallel()
	p := feedtest.NewProvider(t, false, annaMail)
	pdf, err := sample.ZUGFeRD(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	p.Add(annaMail, "INBOX", bill("Strom <strom@example.org>", "Ihre Rechnung", 1, pdf), time.Now())
	p.Add(annaMail, "INBOX", bill("Strom <strom@example.org>", "Rechnung Dezember", 2, pdf), time.Now())
	p.Add(annaMail, "INBOX", bill("Shop <shop@example.org>", "Rechnung", 3, pdf), time.Now())
	p.Add(annaMail, "INBOX", note("Oma <oma@example.org>", "Liebe Anna", 4), time.Now())
	s := feedtest.Start(t, func(a *app.App) error {
		if err := mail.Register(a); err != nil {
			return err
		}
		return channels.Register(a)
	}, func(c *config.Config) { c.Google = p.Client })
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.App.Serve(ctx, []app.Role{app.RoleIngest}, nil) }()
	t.Cleanup(func() {
		stop()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	anna, ben := s.User("Anna"), s.User("Ben")
	a := s.As(anna)
	login := browser(t, a, object{"auth": "google", "address": annaMail}, nil).Query().Get("login")
	var made struct{ ID model.ID }
	if status, code := a.JSON("POST", "/channels", object{"tenantId": anna.Tenant, "kind": "imap", "name": "Mail", "login": login, "config": object{"folder": "INBOX", "choose": true, "sinceDays": 0}}, &made); status != http.StatusCreated {
		t.Fatalf("create: %d %s", status, code)
	}
	base := "/channels/" + string(made.ID) + "/mails"
	summary := func() choiceSummary { return apptest.Get[choiceSummary](a, base+"/summary") }
	wait := func(what string, ok func(choiceSummary) bool) choiceSummary {
		t.Helper()
		var got choiceSummary
		for range 200 {
			if got = summary(); ok(got) {
				return got
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("%s: %+v", what, got)
		return got
	}
	do := func(path string, body object, out any) {
		t.Helper()
		if status, code := a.JSON("POST", base+path, body, out); status >= 300 {
			t.Fatalf("%s: %d %s", path, status, code)
		}
	}
	got := wait("listed", func(c choiceSummary) bool { return c.Total == 4 && c.Listed })
	if got.Take != 3 || got.Leave != 1 || got.Senders != 2 || got.Taken != 0 || got.Since != nil {
		t.Errorf("summary: %+v", got)
	}

	// A mail can be opened before anybody decides about it, and nothing is stored.
	key := dbtest.Get[string](s.Env, `select mail_key from mailbox_mails where subject = 'Ihre Rechnung'`)
	var look struct {
		Text  string
		Files []struct{ Name, Show string }
	}
	if status, code := a.JSON("GET", base+"/look?key="+url.QueryEscape(key), nil, &look); status != http.StatusOK || len(look.Files) != 1 || look.Files[0].Show != "pdf" {
		t.Errorf("look: %d %s %+v", status, code, look)
	}
	file := a.Raw("GET", "/api/v1"+base+"/look/0?key="+url.QueryEscape(key), nil, nil)
	if got, err := io.ReadAll(file.Body); err != nil || file.StatusCode != http.StatusOK || !bytes.HasPrefix(got, pdf) || file.Header.Get("Content-Type") != "application/pdf" {
		t.Errorf("file: %d, %d bytes, %s, %v", file.StatusCode, len(got), file.Header.Get("Content-Type"), err)
	}
	_ = file.Body.Close()
	for _, path := range []string{"/look/1?key=" + url.QueryEscape(key), "/look?key=" + url.QueryEscape(key+"9"), "/look"} {
		if status, _ := a.JSON("GET", base+path, nil, nil); status != http.StatusNotFound {
			t.Errorf("%s: %d", path, status)
		}
	}
	if n := dbtest.Get[int](s.Env, `select count(*) from documents`); n != 0 {
		t.Errorf("%d documents", n)
	}

	// Nobody else sees the list, also not an admin of the same archive who has
	// not signed in to the mailbox.
	closed := func(c *apptest.Client, who string) {
		t.Helper()
		for _, x := range []struct{ method, path string }{{"GET", ""}, {"GET", "/summary"}, {"GET", "/senders"}, {"GET", "/look?key=x"}, {"GET", "/look/0?key=x"}, {"POST", "/take"}} {
			if status, _ := c.JSON(x.method, base+x.path, object{}, nil); status != http.StatusNotFound {
				t.Errorf("%s: %s %s: %d", who, x.method, x.path, status)
			}
		}
	}
	closed(s.As(ben), "ben")
	s.Exec(`update channels set connected_by = $2 where id = $1`, made.ID, ben.ID)
	closed(a, "another admin")
	// A mailbox from before this list belongs to whoever signs in again.
	s.Exec(`update channels set connected_by = null where id = $1`, made.ID)
	closed(a, "nobody signed in")
	login = browser(t, a, object{"auth": "google", "channelId": made.ID}, nil).Query().Get("login")
	if status, code := a.JSON("PATCH", "/channels/"+string(made.ID), object{"login": login}, nil); status != http.StatusOK {
		t.Fatalf("sign in again: %d %s", status, code)
	}
	s.Exec(`update channel_polls set next_at = now()`)
	wait("listed anew", func(c choiceSummary) bool { return c.Total == 4 && c.Listed })

	list := apptest.Get[model.Page[sender]](a, base+"/senders?choice=take").Items
	if len(list) != 2 || list[0].Sender != "strom@example.org" || list[0].Take != 2 || len(list[0].Subjects) != 2 {
		t.Errorf("senders: %+v", list)
	}
	var effect struct{ More, Fewer int }
	do("/rule", object{"sender": "Shop@example.org", "action": "never", "dryRun": true}, &effect)
	if effect.More != 0 || effect.Fewer != 1 || summary().Take != 3 {
		t.Errorf("dry run: %+v", effect)
	}
	do("/rule", object{"sender": "shop@example.org", "action": "never"}, nil)
	found := apptest.Get[model.Page[choiceMail]](a, base+"?q=liebe+oma")
	if found.Total != 1 || found.Items[0].Reason != "sign" || found.Items[0].Choice != "leave" {
		t.Fatalf("search: %+v", found)
	}
	do("/decide", object{"keys": []string{found.Items[0].Key}, "decision": "take"}, nil)

	var order struct {
		Batch model.ID
		Mails int
	}
	do("/take", object{}, &order)
	if order.Mails != 3 {
		t.Errorf("ordered: %+v", order)
	}
	got = wait("taken", func(c choiceSummary) bool { return c.Taken == 3 })
	titles := func(status string) int {
		return dbtest.Get[int](s.Env, `select count(*) from documents where status = $1`, status)
	}
	eventually(t, "filed", func() bool { return titles("filed") == 3 })
	// A document can be read before the worker has noted that it belongs to the order.
	s.Exec(`create table noted as select mail_key, documents, taken_at from mailbox_mails`)
	s.Exec(`update mailbox_mails set documents = '{}', taken_at = null`)
	if n := dbtest.Get[int](s.Env, `select count(*) from documents where app_ordered(id) = 'old'`); n != 3 {
		t.Errorf("%d of 3 documents are known as ordered", n)
	}
	s.Exec(`update mailbox_mails m set documents = n.documents, taken_at = n.taken_at from noted n where n.mail_key = m.mail_key`)
	s.Exec(`drop table noted`)
	if len(got.Batches) != 1 || got.Batches[0].Mails != 3 {
		t.Errorf("batches: %+v", got.Batches)
	}

	// All back, then the same once more: the documents come out of the trash.
	do("/undo", object{"batch": order.Batch}, nil)
	if got = summary(); got.Taken != 0 || got.Take != 3 || titles("trashed") != 3 {
		t.Errorf("after undo: %+v", got)
	}
	do("/take", object{}, &order)
	if got = summary(); got.Taken != 3 || titles("trashed") != 0 || titles("filed") != 3 {
		t.Errorf("taken again: %+v", got)
	}

	// Later mails come by themselves if they fit, and are filed like those before.
	p.Add(annaMail, "INBOX", bill("Strom <strom@example.org>", "Rechnung Januar", 5, pdf), time.Now())
	p.Add(annaMail, "INBOX", bill("Shop <shop@example.org>", "Rechnung", 6, pdf), time.Now())
	s.Exec(`update channel_polls set next_at = now()`)
	wait("later", func(c choiceSummary) bool { return c.Total == 6 && c.Taken == 4 })
	eventually(t, "filed at once", func() bool { return titles("filed") == 4 })

	// Who wants to look at them first says so once, and another order leaves it.
	if status, code := a.JSON("PATCH", "/channels/"+string(made.ID), object{"autoFile": "off"}, nil); status != http.StatusOK {
		t.Fatalf("look first: %d %s", status, code)
	}
	do("/take", object{}, nil)
	p.Add(annaMail, "INBOX", bill("Strom <strom@example.org>", "Rechnung Februar", 7, pdf), time.Now())
	s.Exec(`update channel_polls set next_at = now()`)
	wait("one to look at", func(c choiceSummary) bool { return c.Total == 7 && c.Taken == 5 })
	eventually(t, "in the inbox", func() bool { return titles("inbox") == 1 })

	// 0047 does the same for mailboxes that were released before.
	sql, err := fs.ReadFile(migrations.Files, "0047_released.sql")
	if err != nil {
		t.Fatal(err)
	}
	rule := func() string {
		return dbtest.Get[string](s.Env, `select auto_file from channels where id = $1`, made.ID)
	}
	for _, x := range []struct{ set, want string }{{"choosing_since = null", "off"}, {"choosing_since = now(), auto_file = 'confident'", "confident"}, {"auto_file = 'off'", "always"}} {
		s.Exec(`update channels set ` + x.set)
		s.Exec(string(sql))
		if got := rule(); got != x.want {
			t.Errorf("%s: %s, want %s", x.set, got, x.want)
		}
	}

	// All files of a mail are filed and undone. A file that another mail brought
	// as well stays as long as one of the two is taken.
	each := func(n int, names ...string) model.ID {
		t.Helper()
		// Otherwise it may come by itself before it is ordered.
		s.Exec(`update channels set choosing_since = null`)
		before := summary()
		p.Add(annaMail, "INBOX", twoFiles(n, pdf, names...), time.Now())
		s.Exec(`update channel_polls set next_at = now()`)
		wait("one more", func(c choiceSummary) bool { return c.Total == before.Total+1 })
		do("/take", object{}, &order)
		wait("taken", func(c choiceSummary) bool { return c.Taken == before.Taken+1 && c.Waiting == 0 })
		return order.Batch
	}
	is := func(name string) string {
		return dbtest.Get[string](s.Env, `select d.status from documents d join document_files f on f.document_id = d.id where f.filename = $1 limit 1`, name+".pdf")
	}
	first := each(10, "strom", "agb")
	eventually(t, "both filed", func() bool { return is("strom") == "filed" && is("agb") == "filed" })
	second := each(11, "gas", "agb")
	eventually(t, "filed as well", func() bool { return is("gas") == "filed" })
	do("/undo", object{"batch": first}, nil)
	if is("strom") != "trashed" || is("agb") != "filed" {
		t.Errorf("after one undo: %s, %s", is("strom"), is("agb"))
	}
	do("/undo", object{"batch": second}, nil)
	if is("gas") != "trashed" || is("agb") != "trashed" {
		t.Errorf("after both: %s, %s", is("gas"), is("agb"))
	}

	// "Never" also takes back what is ordered and not fetched yet.
	s.Exec(`update channel_polls set next_at = now() + interval '1 day'`)
	s.Exec(`update mailbox_mails set batch = gen_random_uuid() where sender = 'strom@example.org' and taken_at is null`)
	if summary().Waiting == 0 {
		t.Error("nothing waits")
	}
	do("/rule", object{"sender": "strom@example.org", "action": "never"}, nil)
	if n := summary().Waiting; n != 0 {
		t.Errorf("%d wait for ever", n)
	}
	if strings.Contains(dbtest.Get[string](s.Env, `select coalesce(string_agg(subject, ','), '') from mailbox_mails where problem is not null`), "R") {
		t.Error("something failed")
	}
	dbtest.CheckIsolation(s.Env)
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for range 400 {
		if ok() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Errorf("never: %s", what)
}
