package mail

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-message/mail"

	"aktenfuchs/internal/channels/feed"
	"aktenfuchs/internal/channels/feed/feedtest"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
)

// head is what a server says of a mail in Email/get.
func (m *fakeMail) head(limit int) obj {
	r, err := mail.CreateReader(strings.NewReader(m.body))
	if err != nil {
		return obj{}
	}
	h := r.Header
	out := obj{"textBody": []obj{}, "attachments": []obj{}, "bodyValues": obj{}, "subject": h.Get("Subject")}
	if id, _ := h.MessageID(); id != "" {
		out["messageId"] = []string{id}
	}
	if at, err := h.Date(); err == nil {
		out["sentAt"] = at.Format(time.RFC3339)
	}
	if from, _ := h.AddressList("From"); len(from) > 0 {
		out["from"] = []obj{{"name": from[0].Name, "email": from[0].Address}}
	}
	for _, name := range listHeaders {
		if v := h.Get(name); v != "" {
			out["header:"+name] = " " + v
		} else {
			out["header:"+name] = nil
		}
	}
	for i := 0; ; i++ {
		p, err := r.NextPart()
		if err != nil {
			return out
		}
		id := fmt.Sprint(i)
		if a, ok := p.Header.(*mail.AttachmentHeader); ok {
			name, _ := a.Filename()
			kind, _, _ := a.ContentType()
			size, _ := io.Copy(io.Discard, p.Body)
			out["attachments"] = append(out["attachments"].([]obj), obj{"partId": id, "name": name, "type": kind, "size": size})
			continue
		}
		kind, _, _ := p.Header.(*mail.InlineHeader).ContentType()
		var b bytes.Buffer
		_, _ = b.ReadFrom(p.Body)
		out["textBody"] = append(out["textBody"].([]obj), obj{"partId": id, "name": nil, "type": kind})
		if limit > 0 {
			out["bodyValues"].(obj)[id] = obj{"value": string(b.Next(limit)), "isTruncated": b.Len() > 0}
		}
	}
}

func startJMAPList(t *testing.T) *jmapTest {
	return startJMAP(t, func(c *feed.Config) { c.Choose, c.Keyword, c.SinceDays = true, "", new(int) })
}

func (x *jmapTest) once(t *testing.T) feed.Result {
	t.Helper()
	res, err := fetch(t.Context(), x.App, feedtest.Reload(t, x.Server, x.c.ID))
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func (x *jmapTest) choices() map[string]string {
	return (&imapTest{Server: x.Server}).choices()
}

func TestJMAPList(t *testing.T) {
	t.Parallel()
	x := startJMAPList(t)
	old := time.Now().Add(-48 * time.Hour)
	first := x.srv.add("in", withFile("1", "Ihre Rechnung Nr. 4711", "Hallo", "application/pdf", "r.pdf"), old)
	x.srv.add("in", plain("2", "Winterschuhe", "bequem auf Rechnung zahlen"), old)
	x.srv.add("in", withFile("3", "Protokoll", "Anbei.", "application/pdf", "protokoll.pdf"), old.Add(time.Hour))
	x.srv.add("in", withFile("4", "Gruss", "Hallo", "image/jpeg", "strand.jpg"), old)
	x.srv.add("in", withScan("8", "Dell"), old)
	x.srv.add("up", plain("5", "Rechnung woanders", "Hallo"), old)
	x.drain(t)
	want := map[string]string{"Ihre Rechnung Nr. 4711": "take likely", "Winterschuhe": "unsure unclear", "Protokoll": "unsure unclear", "Gruss": "leave nothing", "Dell": "unsure unclear"}
	if got := x.choices(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("list: %v", got)
	}
	if n := len(x.ing.Taken()); n != 0 {
		t.Errorf("%d taken before anybody has chosen", n)
	}
	if got := dbtest.Get[string](x.Env, `select sender || ' ' || files::text || ' ' || message_id || ' ' || (state ->> 'down') from mailbox_mails m join channels c on c.id = m.channel_id where subject = 'Protokoll'`); got != "laden@example.org {protokoll.pdf} 3@example.org 1" {
		t.Errorf("row: %s", got)
	}

	// The person takes one, then new mails come by themselves if they fit. An old
	// one that is moved into the folder is only listed.
	x.Exec(`update mailbox_mails set decision = 'take', batch = gen_random_uuid() where subject = 'Protokoll'`)
	x.Exec(`update channels set choosing_since = now() where id = $1`, x.c.ID)
	x.srv.add("in", withFile("6", "Rechnung 2", "Hallo", "application/pdf", "r.pdf"), time.Now().Add(time.Minute))
	x.srv.add("in", withFile("7", "Rechnung von damals", "Hallo", "application/pdf", "r.pdf"), old)
	x.srv.change(first, func() { first.keywords = append(first.keywords, "$seen") })
	x.drain(t)
	x.drain(t)
	if got := dbtest.Get[string](x.Env, `select string_agg(subject, ', ' order by subject) from mailbox_mails where taken_at is not null and problem is null`); got != "Protokoll, Rechnung 2" {
		t.Errorf("taken: %s", got)
	}
	if n := len(x.ing.Taken()); n != 2 {
		t.Errorf("%d mails were handed over", n)
	}
	if n := dbtest.Get[int](x.Env, `select count(*) from mailbox_mails`); n != 7 {
		t.Errorf("%d on the list", n)
	}
	if x.srv.calls["Email/set"] != 0 {
		t.Error("the mailbox was changed")
	}

	// A server that forgets the state leads to another look at the folder.
	x.srv.first = x.srv.state + 1
	x.srv.add("in", plain("8", "Spaeter", "Hallo"), time.Now().Add(time.Minute))
	x.srv.first = x.srv.state
	x.drain(t)
	if n := dbtest.Get[int](x.Env, `select count(*) from mailbox_mails where not away`); n != 8 {
		t.Errorf("%d on the list after a new start", n)
	}

	// One that is gone when it is wanted.
	x.Exec(`update mailbox_mails set decision = 'take', batch = gen_random_uuid() where subject = 'Winterschuhe'`)
	x.srv.change(x.srv.mails[1], func() { x.srv.mails[1].box = "up" })
	x.drain(t)
	if got := dbtest.Get[string](x.Env, `select coalesce(problem, '') from mailbox_mails where subject = 'Winterschuhe'`); got != "gone" {
		t.Errorf("problem: %q", got)
	}
}

func TestJMAPLongList(t *testing.T) {
	t.Parallel()
	x := startJMAPList(t)
	const n = listStep*listSteps + 300
	for i := range n {
		x.srv.add("in", mailNo(i), time.Now().Add(time.Duration(i-n)*time.Minute))
	}
	x.once(t)
	if got := dbtest.Get[string](x.Env, `select count(*) || ' ' || (select state ->> 'down' from channels where id = $1) from mailbox_mails`, x.c.ID); got != fmt.Sprint(listStep*listSteps, " ", 2) {
		t.Errorf("after one poll: %s", got)
	}
	if got := dbtest.Get[bool](x.Env, `select bool_or(subject like '%'||$1) from mailbox_mails`, fmt.Sprint(n-1)); !got {
		t.Error("the latest are not first")
	}
	x.drain(t)
	if got := dbtest.Get[int](x.Env, `select count(*) from mailbox_mails`); got != n {
		t.Errorf("%d of %d", got, n)
	}
}

func TestJMAPJudge(t *testing.T) {
	t.Parallel()
	x := startJMAPList(t)
	ai := &judgeAI{say: func(p string) (string, error) {
		if strings.Contains(p, "Aktenzeichen") {
			return "document", nil
		}
		return "nothing", nil
	}, kind: func(string) string { return "mixed" }}
	x.App.Services.SetAI(ai)
	at := time.Now().Add(-time.Hour)
	x.srv.add("in", plain("1", "Zwischenstand", "Ihr Aktenzeichen 12"), at)
	x.srv.add("in", strings.Replace(plain("2", "Rundbrief", "Neues"), "\r\n", "\r\nList-Id: <l.example.org>\r\n", 1), at)
	x.srv.add("in", withFile("3", "Tagesordnung", "Unsichtbar", "application/pdf", "t.pdf"), at)
	x.Exec(`update channels set judging_since = now(), sifting_since = now() where id = $1`, x.c.ID)
	x.drain(t)
	if got := x.choices(); got["Zwischenstand"] != "take unclear" || got["Rundbrief"] != "leave nothing" || got["Tagesordnung"] != "leave unclear" {
		t.Error(got)
	}
	if len(ai.sifted) != 1 || strings.Contains(strings.Join(append(ai.sifted, ai.prompts...), ""), "Rundbrief") {
		t.Errorf("asked: %q %q", ai.sifted, ai.prompts)
	}
}

func TestLookAtJMAP(t *testing.T) {
	t.Parallel()
	x := startJMAPList(t)
	body := plain("1", "Zwischenstand", "Hallo")
	m := x.srv.add("in", body, time.Now().Add(-time.Hour))
	x.drain(t)
	key := dbtest.Get[string](x.Env, `select mail_key from mailbox_mails`)
	if raw, err := Read(t.Context(), x.App, x.c, key, 0); err != nil || string(raw) != body {
		t.Errorf("%v %q", err, raw)
	}
	if _, err := Read(t.Context(), x.App, x.c, jmapKey("other", m.id), 0); !errors.Is(err, ErrGone) {
		t.Errorf("a key of another folder: %v", err)
	}
	x.srv.change(m, func() { m.box = "up" })
	if _, err := Read(t.Context(), x.App, x.c, key, 0); !errors.Is(err, ErrGone) {
		t.Errorf("moved away: %v", err)
	}
}

// A mail whose text blows up the answer, and one that the server cannot read,
// hold up nothing.
func TestJMAPBrokenMails(t *testing.T) {
	t.Parallel()
	x := startJMAPList(t)
	x.drain(t)
	var b strings.Builder
	b.WriteString("From: x@example.net\r\nMessage-ID: <big@example.net>\r\nSubject: Riesig\r\nDate: Mon, 02 Nov 2026 10:00:00 +0100\r\nMIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=b\r\n\r\n")
	for range 125 { // each control character becomes six
		b.WriteString("--b\r\nContent-Type: text/plain\r\n\r\n" + strings.Repeat(strings.Repeat("\x01", 900)+"\r\n", 26) + "\r\n")
	}
	b.WriteString("--b--\r\n")
	now := time.Now().Add(time.Minute)
	x.srv.add("in", b.String(), now)
	x.srv.broken = x.srv.add("in", plain("1", "Kaputt", "Hallo"), now).id
	for i := range 5 {
		x.srv.add("in", mailNo(i), now)
	}
	ai := &judgeAI{say: func(string) (string, error) { return "nothing", nil }, kind: func(string) string { return "mixed" }}
	x.App.Services.SetAI(ai)
	x.Exec(`update channels set judging_since = now(), sifting_since = now() where id = $1`, x.c.ID)
	x.drain(t)
	if got := dbtest.Get[string](x.Env, `select count(*) filter (where problem is null) || ' ' || count(*) filter (where problem = 'unreadable') || ' ' || count(*) filter (where subject = 'Riesig') from mailbox_mails`); got != "6 1 1" {
		t.Errorf("listed, unreadable, big: %s", got)
	}

	// Alone, it may be because of the server.
	x.srv.broken = x.srv.add("in", plain("2", "Allein", "Hallo"), now).id
	if _, err := fetch(t.Context(), x.App, feedtest.Reload(t, x.Server, x.c.ID)); err == nil {
		t.Error("no error")
	}
	x.srv.broken = ""
	x.drain(t)
	if n := dbtest.Get[int](x.Env, `select count(*) from mailbox_mails where subject = 'Allein' and problem is null`); n != 1 {
		t.Errorf("%d listed once the server works", n)
	}
}

// What was in the folder before is never taken without a choice, whatever its date.
func TestJMAPDatedAhead(t *testing.T) {
	t.Parallel()
	x := startJMAPList(t)
	x.srv.add("in", withFile("1", "Rechnung 1", "Hallo", "application/pdf", "r.pdf"), time.Now().AddDate(1, 0, 0))
	x.srv.add("in", withFile("2", "Rechnung 2", "Hallo", "application/pdf", "r.pdf"), time.Now().Add(20*time.Second))
	x.drain(t)
	x.Exec(`update channels set choosing_since = now() where id = $1`, x.c.ID)
	x.drain(t)
	if n := len(x.ing.Taken()); n != 0 {
		t.Errorf("%d taken", n)
	}
}

// The words may be behind the part of the text that we read.
func TestJMAPLongText(t *testing.T) {
	t.Parallel()
	x := startJMAPList(t)
	page := func(id, subject, text string) string {
		return strings.Replace(plain(id, subject, "<html><head><style>"+strings.Repeat(".a{color:#fff}\r\n", 2000)+"</style></head><body>"+text+"</body></html>"), "\r\n\r\n", "\r\nContent-Type: text/html; charset=utf-8\r\n\r\n", 1)
	}
	at := time.Now().Add(-time.Hour)
	x.srv.add("in", page("1", "Bestellung", "Ihre Rechnung vom 3."), at)
	x.srv.add("in", page("2", "Neuigkeiten", "Alles neu"), at.Add(time.Minute))
	x.drain(t)
	if got := x.choices(); got["Bestellung"] != "unsure unclear" || got["Neuigkeiten"] != "leave nothing" {
		t.Error(got)
	}
	if n := dbtest.Get[int](x.Env, `select count(*) from mailbox_mails where unsearched`); n != 0 || x.srv.searched == 0 {
		t.Errorf("%d not searched, %d searches", n, x.srv.searched)
	}
}

// A mailbox that took everything gets a list: it starts anew.
func TestJMAPBecomesList(t *testing.T) {
	t.Parallel()
	x := startJMAP(t, nil)
	old := time.Now().AddDate(0, -3, 0)
	x.srv.add("in", withFile("1", "Rechnung 1", "Hallo", "application/pdf", "r.pdf"), old)
	x.drain(t)
	x.Exec(`update channels set config = config || '{"choose": true, "keyword": "", "sinceDays": 0}', choosing_since = now() where id = $1`, x.c.ID)
	x.drain(t)
	x.srv.add("in", withFile("2", "Rechnung 2", "Hallo", "application/pdf", "r.pdf"), old)
	x.drain(t)
	if got := dbtest.Get[string](x.Env, `select count(*) || ' ' || count(*) filter (where later or taken_at is not null) from mailbox_mails`); got != "2 0" || len(x.ing.Taken()) != 0 {
		t.Errorf("%s, %d taken", got, len(x.ing.Taken()))
	}
}

func TestJMAPNeverKnows(t *testing.T) {
	t.Parallel()
	x := startJMAPList(t)
	x.srv.add("in", mailNo(1), time.Now().Add(-time.Hour))
	x.srv.first = 1 << 30
	x.once(t)
	for range 5 {
		if x.once(t).More {
			t.Fatal("polled without a pause")
		}
	}
}

// Several folders are one list, and what was decided stays when others are chosen.
func TestJMAPSeveralFolders(t *testing.T) {
	t.Parallel()
	x := startJMAP(t, func(c *feed.Config) { c.Choose, c.Keyword, c.SinceDays, c.Folder = true, "", new(int), feed.AllFolders })
	at := time.Now().Add(-time.Hour)
	for _, box := range []string{"in", "up", "done"} {
		x.srv.add(box, withFile(box, "Rechnung "+box, "Hallo", "application/pdf", "r.pdf"), at)
	}
	x.drain(t)
	x.Exec(`update mailbox_mails set decision = 'leave' where subject = 'Rechnung in'`)
	choose := func(folders ...string) error {
		c := feedtest.Reload(t, x.Server, x.c.ID).Config
		in := obj{"url": c.URL, "username": c.Username, "allowLocal": true, "choose": true, "sinceDays": 0, "folders": folders}
		next, wrong := feed.ParseConfig(model.ChannelJMAP, in)
		if len(wrong) > 0 {
			t.Fatal(wrong)
		}
		x.Exec(`update channels set config = $1 where id = $2`, next, x.c.ID)
		_, err := fetch(t.Context(), x.App, feedtest.Reload(t, x.Server, x.c.ID))
		return err
	}
	subjects := func() string {
		return dbtest.Get[string](x.Env, `select string_agg(subject || coalesce(' ' || decision, ''), ', ' order by subject) from mailbox_mails where not away`)
	}
	if err := choose("INBOX", "Belege/Fertig"); err != nil {
		t.Fatal(err)
	}
	x.drain(t)
	if got := subjects(); got != "Rechnung done, Rechnung in leave" {
		t.Errorf("listed: %s", got)
	}
	if p, err := Look(t.Context(), x.App, feedtest.Reload(t, x.Server, x.c.ID)); err != nil || p.Mails != 2 {
		t.Errorf("preview: %+v %v", p, err)
	}
	// New mails come from each of them, and in another order they are the same.
	x.srv.add("done", withFile("new", "Rechnung neu", "Hallo", "application/pdf", "r.pdf"), time.Now())
	x.srv.add("up", withFile("other", "Rechnung woanders", "Hallo", "application/pdf", "r.pdf"), time.Now())
	before := dbtest.Get[string](x.Env, `select state->>'source' from channels where id = $1`, x.c.ID)
	if err := choose("Belege/Fertig", "Posteingang", "INBOX"); err != nil {
		t.Fatal(err)
	}
	x.drain(t)
	if got := subjects(); got != "Rechnung done, Rechnung in leave, Rechnung neu" {
		t.Errorf("after new mails: %s", got)
	}
	if after := dbtest.Get[string](x.Env, `select state->>'source' from channels where id = $1`, x.c.ID); after != before {
		t.Error("the same folders are listed anew")
	}
	if err := choose("INBOX", "Weg"); feed.CodeOf(err) != feed.CodeFolder {
		t.Errorf("a folder that is gone: %v", err)
	}
	for _, c := range []obj{{}, {"choose": true, "moveTo": "Alt"}, {"choose": true, "folders": []string{"A", feed.AllFolders}}, {"choose": true, "folders": []string{"A", " "}}} {
		in := obj{"url": "https://a.example.org", "username": "a", "folders": []string{"A", "B"}}
		maps.Copy(in, c)
		if _, wrong := feed.ParseConfig(model.ChannelJMAP, in); wrong["folders"] == "" {
			t.Errorf("taken: %v", in)
		}
	}
	if c, wrong := feed.ParseConfig(model.ChannelJMAP, obj{"url": "https://a.example.org", "username": "a", "folders": []string{"A", "a"}}); len(wrong) > 0 || c.Folder != "A" || c.Folders != nil {
		t.Errorf("one folder: %+v %v", c, wrong)
	}
}

// All folders but junk with what is in it, and one without the right to read.
func TestJMAPAllFolders(t *testing.T) {
	t.Parallel()
	x := startJMAP(t, func(c *feed.Config) { c.Choose, c.Keyword, c.SinceDays, c.Folder = true, "", new(int), feed.AllFolders })
	x.srv.junk = true
	at := time.Now().Add(-time.Hour)
	mails := map[string]*fakeMail{}
	for _, box := range []string{"in", "up", "done", "junk", "old", "shut"} {
		mails[box] = x.srv.add(box, withFile(box, "Rechnung "+box, "Hallo", "application/pdf", "r.pdf"), at)
	}
	x.drain(t)
	subjects := func() string {
		return dbtest.Get[string](x.Env, `select string_agg(subject, ', ' order by subject) from mailbox_mails where not away`)
	}
	if got := subjects(); got != "Rechnung done, Rechnung in, Rechnung up" {
		t.Errorf("listed: %s", got)
	}
	// Moved around, it is the same mail; out of junk, it is a new one.
	x.srv.change(mails["in"], func() { mails["in"].box = "up" })
	x.srv.change(mails["junk"], func() { mails["junk"].box = "in" })
	x.drain(t)
	if got := subjects(); got != "Rechnung done, Rechnung in, Rechnung junk, Rechnung up" {
		t.Errorf("after the moves: %s", got)
	}
	x.Exec(`update mailbox_mails set decision = 'take', batch = gen_random_uuid() where subject = 'Rechnung done'`)
	x.drain(t)
	if n := len(x.ing.Taken()); n != 1 {
		t.Errorf("%d taken", n)
	}
	if p, err := Look(t.Context(), x.App, feedtest.Reload(t, x.Server, x.c.ID)); err != nil || p.Mails != 4 {
		t.Errorf("preview: %+v %v", p, err)
	}
	for kind, c := range map[model.ChannelKind]obj{model.ChannelIMAP: {"host": "a.example.org", "choose": true}, model.ChannelJMAP: {"url": "https://a.example.org"}} {
		c["username"], c["folder"] = "a", feed.AllFolders
		if _, wrong := feed.ParseConfig(kind, c); wrong["folder"] == "" {
			t.Errorf("%s takes all folders", kind)
		}
	}
}
