package mail

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-message/mail"

	"aktenfuchs/internal/channels/feed"
	"aktenfuchs/internal/channels/feed/feedtest"
	"aktenfuchs/internal/dbtest"
)

// head is what a server says of a mail in Email/get.
func (m *fakeMail) head() obj {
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
			out["attachments"] = append(out["attachments"].([]obj), obj{"partId": id, "name": name, "type": kind})
			continue
		}
		kind, _, _ := p.Header.(*mail.InlineHeader).ContentType()
		var b bytes.Buffer
		_, _ = b.ReadFrom(p.Body)
		out["textBody"] = append(out["textBody"].([]obj), obj{"partId": id, "name": nil, "type": kind})
		out["bodyValues"].(obj)[id] = obj{"value": b.String()}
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
	x.srv.add("up", plain("5", "Rechnung woanders", "Hallo"), old)
	x.drain(t)
	want := map[string]string{"Ihre Rechnung Nr. 4711": "take likely", "Winterschuhe": "unsure unclear", "Protokoll": "unsure unclear", "Gruss": "leave nothing"}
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
	if n := dbtest.Get[int](x.Env, `select count(*) from mailbox_mails`); n != 6 {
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
	if n := dbtest.Get[int](x.Env, `select count(*) from mailbox_mails where not away`); n != 7 {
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
