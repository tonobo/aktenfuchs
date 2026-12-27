package mail

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/channels/feed"
	"aktenfuchs/internal/channels/feed/feedtest"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
	"aktenfuchs/migrations"
)

// withFile is a mail with a file.
func withFile(id, subject, text, kind, name string) string {
	return strings.ReplaceAll(fmt.Sprintf(`From: Laden <Laden@example.org>
Message-ID: <%s@example.org>
Subject: %s
Date: Mon, 02 Nov 2026 10:00:00 +0100
MIME-Version: 1.0
Content-Type: multipart/mixed; boundary=b

--b
Content-Type: text/plain; charset=utf-8

%s
--b
Content-Type: %s; name="%s"
Content-Disposition: attachment; filename="%s"

x
--b--
`, id, subject, text, kind, name, name), "\n", "\r\n")
}

// withScan has a picture that is larger than a logo.
func withScan(id, subject string) string {
	return strings.Replace(withFile(id, subject, "Hallo", "image/jpeg", "img-0001.jpg"), "\r\n\r\nx\r\n", "\r\n\r\n"+strings.Repeat(strings.Repeat("x", 70)+"\r\n", 2000), 1)
}

func plain(id, subject, text string) string {
	return strings.Replace(message(id+"@example.org", subject), "\r\n\r\n", "\r\n\r\n"+text+"\r\n", 1)
}

func startList(t *testing.T) *imapTest {
	return startIMAP(t, func(c *feed.Config) { c.Choose, c.Keyword, c.SinceDays = true, "", new(int) })
}

// all polls until nothing is left to do.
func (x *imapTest) all(t *testing.T) {
	t.Helper()
	for range 200 {
		if !x.ok(t).More {
			return
		}
	}
	t.Fatal("does not come to an end")
}

// later lets the time pass after which a mail is tried again.
func (x *imapTest) later() {
	x.Exec(`update channels set state = regexp_replace(state::text, '"tried": "[^"]*"', '"tried": "2020-01-01T00:00:00Z"', 'g')::jsonb where id = $1`, x.c.ID)
}

func (x *imapTest) choices() map[string]string {
	out := map[string]string{}
	for _, s := range dbtest.Get[[]string](x.Env, `select array_agg(subject || '|' || app_mail_choice(m, (select action from mailbox_rules r where r.channel_id = m.channel_id and r.sender = m.sender)) || ' ' || sign) from mailbox_mails m`) {
		subject, choice, _ := strings.Cut(s, "|")
		out[subject] = choice
	}
	return out
}

func TestMailboxList(t *testing.T) {
	t.Parallel()
	x := startList(t)
	now := time.Now()
	for _, m := range []string{
		withFile("1", "Ihre Rechnung Nr. 4711", "Hallo", "application/pdf", "r.pdf"),
		plain("2", "Winterschuhe", "bequem auf Rechnung zahlen"),
		withFile("3", "Protokoll", "Anbei.", "application/pdf", "protokoll.pdf"),
		withFile("4", "Gruss", "Hallo", "image/jpeg", "strand.jpg"),
		withScan("6", "Dell"),
		strings.Replace(withScan("7", "Mode"), "Laden@", "newsletter@", 1),
		plain("5", "Your invoice", "Hello"),
	} {
		x.add(t, m, now)
	}
	x.all(t)
	want := map[string]string{"Ihre Rechnung Nr. 4711": "take likely", "Winterschuhe": "unsure unclear", "Protokoll": "unsure unclear", "Gruss": "leave nothing", "Dell": "unsure unclear", "Mode": "leave nothing", "Your invoice": "unsure unclear"}
	if got := x.choices(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("list: %v", got)
	}
	if got := x.subjects(); len(got) != 0 {
		t.Errorf("taken before anybody has chosen: %v", got)
	}
	if got := dbtest.Get[string](x.Env, `select sender || ' ' || files::text from mailbox_mails where subject = 'Protokoll'`); got != "laden@example.org {protokoll.pdf}" {
		t.Errorf("row: %s", got)
	}

	// The person takes one, then new mails come by themselves if they fit.
	x.Exec(`update mailbox_mails set decision = 'take', batch = gen_random_uuid() where subject = 'Protokoll'`)
	x.Exec(`update channels set choosing_since = now() where id = $1`, x.c.ID)
	x.add(t, withFile("6", "Rechnung 2", "Hallo", "application/pdf", "r.pdf"), now)
	x.add(t, plain("7", "Newsletter", "Neues"), now)
	x.all(t)
	x.all(t)
	if got := x.subjects(); !slices.Equal(got, []string{"Rechnung 2", "Protokoll"}) {
		t.Errorf("taken: %v", got)
	}
	if n := dbtest.Get[int](x.Env, `select count(*) from mailbox_mails where taken_at is not null and problem is null`); n != 2 {
		t.Errorf("%d noted as taken", n)
	}
	if n := x.count(t, "INBOX"); n != 9 {
		t.Errorf("%d mails in the mailbox", n)
	}
}

func TestLargeMailboxList(t *testing.T) {
	t.Parallel()
	x := startList(t)
	const n = 6000
	for i := range n {
		x.add(t, mailNo(i), time.Now())
	}
	x.ok(t) // the latest first
	if low := dbtest.Get[int](x.Env, `select min(uid) from mailbox_mails`); low != n-listStep*listSteps+1 {
		t.Errorf("the first poll lists down to %d", low)
	}
	start := time.Now()
	x.all(t)
	t.Logf("%d mails in %s", n, time.Since(start))
	if got := dbtest.Get[int](x.Env, `select count(*) from mailbox_mails`); got != n {
		t.Errorf("%d of %d listed", got, n)
	}
}

// Anybody can send a mail with an impossible time zone. It must not stop the list.
func TestListOddDates(t *testing.T) {
	t.Parallel()
	x := startList(t)
	zones := []string{"+0100", "+1800", "-1600", "+2400", "+0099"}
	for i, zone := range zones {
		m := withFile(fmt.Sprint(i), fmt.Sprintf("Rechnung %d", i), "Hallo", "application/pdf", "r.pdf")
		x.add(t, strings.Replace(m, "+0100", zone, 1), time.Now())
	}
	x.all(t)
	if n := dbtest.Get[int](x.Env, `select count(*) from mailbox_mails`); n != len(zones) {
		t.Errorf("%d of %d listed", n, len(zones))
	}
}

// The page says that the list is being made until the state says otherwise.
func TestListEndsWithTheLastRound(t *testing.T) {
	t.Parallel()
	x := startIMAP(t, func(c *feed.Config) { c.Choose, c.Keyword, c.SinceDays = true, "", new(30) })
	x.add(t, mailNo(0), time.Now().AddDate(-1, 0, 0))
	for i := range (listSteps-1)*listStep + 1 {
		x.add(t, mailNo(i+1), time.Now())
	}
	if x.ok(t).More {
		t.Error("something is left over")
	}
	if down := dbtest.Get[int](x.Env, `select (state ->> 'down')::int from channels where kind = 'imap'`); down != 1 {
		t.Errorf("down = %d", down)
	}
}

func TestJudgeGivesUpUselessAnswers(t *testing.T) {
	t.Parallel()
	x := startList(t)
	ai := &judgeAI{say: func(string) (string, error) { return "", fmt.Errorf("model: %w", app.ErrAIUseless) }}
	x.App.Services.SetAI(ai)
	x.add(t, plain("1", "Defekt", "Rechnung"), time.Now())
	x.Exec(`update channels set judging_since = now()`)
	for range maxAsked + 3 {
		x.ok(t)
	}
	if len(ai.prompts) != maxAsked {
		t.Errorf("asked %d times", len(ai.prompts))
	}
	// An outage counts against no mail.
	y := startList(t)
	y.App.Services.SetAI(&judgeAI{say: func(string) (string, error) { return "", errors.New("no connection") }})
	y.add(t, plain("1", "Defekt", "Rechnung"), time.Now())
	y.Exec(`update channels set judging_since = now()`)
	for range maxAsked + 1 {
		y.ok(t)
	}
	if n := dbtest.Get[int](y.Env, `select asked from mailbox_mails`); n != 0 {
		t.Errorf("an outage counted %d times", n)
	}
}

func billNo(i int) string {
	return withFile(fmt.Sprint(i), fmt.Sprintf("Rechnung %d", i), fmt.Sprint("Text ", i), "application/pdf", "r.pdf")
}

// order is what the button for taking does.
func (x *imapTest) order() {
	x.Exec(`update channels set choosing_since = now()`)
	x.Exec(`update mailbox_mails m set batch = '00000000-0000-7000-8000-000000000001' from mailbox_list l where l.mail_key = m.mail_key and l.choice = 'take' and m.taken_at is null`)
}

func (x *imapTest) listed() string {
	return dbtest.Get[string](x.Env, `select coalesce(string_agg(subject || ' ' || choice || case when taken_at is null then '' else ' taken' end || coalesce(' ' || problem, ''), ', ' order by subject), '') from mailbox_list`)
}

type trash struct {
	app.Documents
	ids []model.ID
}

func (d *trash) Trash(_ context.Context, _ pgx.Tx, id model.ID) error {
	d.ids = append(d.ids, id)
	return nil
}

func TestUndoWhileFetching(t *testing.T) {
	t.Parallel()
	x := startList(t)
	bin := &trash{}
	x.App.Services.SetDocuments(bin)
	for i := range 5 {
		x.add(t, billNo(i), time.Now())
	}
	x.all(t)
	x.order()
	x.ing.Answer = func(feedtest.Taken) (string, error) {
		x.Exec(`update mailbox_mails set batch = null, decision = 'leave' where taken_at is null`)
		return "", nil
	}
	x.all(t)
	if n := len(x.subjects()); n != 1 || len(bin.ids) != 1 {
		t.Errorf("%d fetched, %d of them in the trash", n, len(bin.ids))
	}
	if n := dbtest.Get[int](x.Env, `select count(*) from mailbox_mails where taken_at is not null`); n != 0 {
		t.Errorf("%d noted as taken", n)
	}
}

func TestNoAfterAFailure(t *testing.T) {
	t.Parallel()
	x := startList(t)
	x.add(t, billNo(1), time.Now())
	x.all(t)
	x.order()
	x.ing.Answer = func(feedtest.Taken) (string, error) { return "", errors.New("disk full") }
	if _, err := x.poll(t); err == nil {
		t.Fatal("no error")
	}
	x.Exec(`update mailbox_mails set batch = null, decision = 'leave'`)
	x.ing.Answer = nil
	x.all(t)
	if got := x.subjects(); len(got) != 0 {
		t.Errorf("fetched although the person said no: %v", got)
	}
}

func TestLeftDuringAPoll(t *testing.T) {
	t.Parallel()
	x := startList(t)
	for i := range 3 {
		x.add(t, billNo(i), time.Now())
	}
	x.Exec(`update channels set connected_by = (select id from users limit 1) where kind = 'imap'`)
	x.all(t)
	x.order()
	x.ing.Answer = func(feedtest.Taken) (string, error) {
		x.Exec(`update channels set connected_by = null, secret = null where kind = 'imap'`)
		return "", nil
	}
	if _, err := x.poll(t); !errors.Is(err, feed.ErrNoChannel) {
		t.Errorf("the poll goes on: %v", err)
	}
	if n := len(x.subjects()); n != 1 {
		t.Errorf("%d fetched", n)
	}
	if got := dbtest.Get[string](x.Env, `select state::text from channels where kind = 'imap'`); got != "{}" {
		t.Errorf("state for the next person: %s", got)
	}
}

// What the person said holds also in another folder and after the server has renumbered.
func TestDecisionsStay(t *testing.T) {
	t.Parallel()
	x := startList(t)
	for i := range 4 {
		x.add(t, billNo(i), time.Now())
	}
	x.all(t)
	x.Exec(`update mailbox_mails set decision = 'leave' where subject = 'Rechnung 0'`)
	x.ing.Answer = func(k feedtest.Taken) (string, error) {
		if strings.HasSuffix(k.Source.Subject, "1") {
			return "too_large", nil
		}
		return "", nil
	}
	x.order()
	x.all(t)
	x.Exec(`update mailbox_mails set taken_at = null, batch = null where subject = 'Rechnung 2'`) // undone
	want := "Rechnung 0 leave, Rechnung 1 take too_large, Rechnung 2 take, Rechnung 3 take taken"
	if got := x.listed(); got != want {
		t.Fatalf("before: %s", got)
	}
	folder := func(name string) {
		t.Helper()
		x.Exec(`update channels set config = jsonb_set(config, '{folder}', to_jsonb($1::text)) where kind = 'imap'`, name)
		x.all(t)
	}
	folder("Fertig")
	if got := x.listed(); got != "Rechnung 3 take taken" {
		t.Errorf("in another folder: %s", got)
	}
	folder("INBOX")
	if got := x.listed(); got != want {
		t.Errorf("back again: %s", got)
	}

	x.Exec(`update channels set state = jsonb_set(state, '{validity}', '99') where kind = 'imap'`)
	x.Exec(`update mailbox_mails set mail_key = replace(mail_key, ':' || split_part(mail_key, ':', 3) || ':', ':99:')`)
	x.Exec(`update mail_seen set mail_key = replace(mail_key, ':' || split_part(mail_key, ':', 3) || ':', ':99:')`)
	n := len(x.subjects())
	x.all(t)
	if got := x.listed(); got != want || len(x.subjects()) != n {
		t.Errorf("renumbered: %s", got)
	}
	if n := dbtest.Get[int](x.Env, `select count(*) from mailbox_mails where away or mail_key like '%:99:%'`); n != 0 {
		t.Errorf("%d old rows", n)
	}
}

// The database refuses one mail. It alone is marked, and no text of others gets into the error.
func TestListGoesOnAfterABadMail(t *testing.T) {
	t.Parallel()
	x := startList(t)
	for i := range 9 {
		x.add(t, billNo(i), time.Now())
	}
	x.Exec(`alter table mailbox_mails add check (subject <> 'Rechnung 4')`)
	x.all(t)
	if n := dbtest.Get[int](x.Env, `select count(*) from mailbox_mails where problem is not null`); n != 0 {
		t.Errorf("%d given up after the first try", n)
	}
	x.later()
	x.all(t)
	if n := dbtest.Get[int](x.Env, `select count(*) from mailbox_list where problem is null`); n != 8 {
		t.Errorf("%d listed", n)
	}
	if n := dbtest.Get[int](x.Env, `select count(*) from mailbox_list where problem = 'unreadable'`); n != 1 {
		t.Errorf("%d unreadable", n)
	}
}

// A server that refuses for a while is no reason to give up a single mail.
func TestListWaitsForABusyServer(t *testing.T) {
	t.Parallel()
	for name, code := range map[string]imap.ResponseCode{"throttled": "THROTTLED", "without a reason": ""} {
		x := startList(t)
		for i := range 30 {
			if x.add(t, billNo(i), time.Now()); i == 5 {
				x.all(t)
			}
		}
		x.refuse(func(*imap.FetchOptions, imap.NumSet) error {
			return &imap.Error{Type: imap.StatusResponseTypeNo, Code: code, Text: "Later"}
		})
		if _, err := x.poll(t); err == nil {
			t.Errorf("%s: no error", name)
		}
		x.refuse(func(*imap.FetchOptions, imap.NumSet) error { return nil })
		x.all(t)
		if n := dbtest.Get[int](x.Env, `select count(*) from mailbox_list where problem is null and subject <> ''`); n != 30 {
			t.Errorf("%s: %d of 30 listed", name, n)
		}
	}
}

// The latest mail cannot be listed, and no other one follows. One that is there already shows that the server works.
func TestListMarksTheOnlyNewMail(t *testing.T) {
	t.Parallel()
	x := startList(t)
	x.add(t, billNo(1), time.Now())
	x.all(t)
	x.add(t, billNo(2), time.Now())
	x.refuse(func(_ *imap.FetchOptions, uids imap.NumSet) error {
		if set, ok := uids.(imap.UIDSet); ok && set.Contains(2) {
			return &imap.Error{Type: imap.StatusResponseTypeNo, Text: "broken"}
		}
		return nil
	})
	x.all(t)
	x.later()
	x.all(t)
	if got := x.listed(); got != " unsure unreadable, Rechnung 1 take" {
		t.Errorf("list: %q", got)
	}
}

func TestJudgeGoesOnAfterARefusedText(t *testing.T) {
	t.Parallel()
	x := startList(t)
	x.App.Services.SetAI(&judgeAI{say: func(string) (string, error) { return "bill", nil }})
	for i := range 3 {
		x.add(t, plain(fmt.Sprint(i), fmt.Sprint("Strom ", i), "Rechnung"), time.Now())
	}
	x.refuse(func(o *imap.FetchOptions, uids imap.NumSet) error {
		if set, ok := uids.(imap.UIDSet); ok && len(o.BodySection) > 0 && set.Contains(3) {
			return &imap.Error{Type: imap.StatusResponseTypeNo, Text: "broken"}
		}
		return nil
	})
	x.Exec(`update channels set judging_since = now()`)
	x.all(t)
	if got := x.verdicts(); got != "Strom 0=bill Strom 1=bill Strom 2=?" {
		t.Errorf("verdicts: %s", got)
	}
}

// The program ended after a mail was stored and before that was noted. The
// document still belongs to the order.
func TestTakenTwiceBelongsToTheOrder(t *testing.T) {
	t.Parallel()
	x := startList(t)
	x.add(t, billNo(1), time.Now())
	x.all(t)
	x.Exec(`update channels set choosing_since = now()`)
	x.Exec(`update mailbox_mails set batch = $1`, model.NewID())
	x.all(t)
	id := dbtest.Get[model.ID](x.Env, `select documents[1] from mailbox_mails`)
	x.Exec(`insert into documents (id, tenant_id, channel_id, title, mime, size, original_sha256, source_kind) select $1, tenant_id, id, 'Rechnung', 'application/pdf', 1, repeat('a', 64), 'mail' from channels where id = $2`, id, x.c.ID)
	x.Exec(`update mailbox_mails set documents = '{}', taken_at = null`)
	x.Exec(`delete from mail_seen`)
	x.all(t)
	if got := dbtest.Get[int](x.Env, `select cardinality(documents) from mailbox_mails where taken_at is not null`); got != 1 {
		t.Errorf("%d documents of the order", got)
	}
}

// Several mails in a row cannot be listed, at the end, or before any other was.
func TestListPassesMailsInARowThatFail(t *testing.T) {
	t.Parallel()
	for name, first := range map[string]int{"after others": 2, "the latest of all": 0} {
		x := startList(t)
		for i := range 8 {
			if x.add(t, billNo(i), time.Now()); i+1 == first {
				x.all(t)
			}
		}
		x.refuse(func(_ *imap.FetchOptions, uids imap.NumSet) error {
			for uid := imap.UID(4); uid <= 8; uid++ {
				if set, ok := uids.(imap.UIDSet); ok && set.Contains(uid) {
					return &imap.Error{Type: imap.StatusResponseTypeNo, Text: "broken"}
				}
			}
			return nil
		})
		x.all(t)
		x.later()
		x.all(t)
		if good, bad := dbtest.Get[int](x.Env, `select count(*) from mailbox_mails where problem is null`), dbtest.Get[int](x.Env, `select count(*) from mailbox_mails where problem = 'unreadable'`); good != 3 || bad != 5 {
			t.Errorf("%s: %d listed, %d unreadable", name, good, bad)
		}
	}
}

func TestJudgeEndsWhenOnlyRefusedTextsAreLeft(t *testing.T) {
	t.Parallel()
	x := startList(t)
	x.App.Services.SetAI(&judgeAI{say: func(string) (string, error) { return "bill", nil }})
	x.add(t, billNo(1), time.Now())
	x.add(t, plain("a", "Strom", "Rechnung"), time.Now())
	x.refuse(func(o *imap.FetchOptions, uids imap.NumSet) error {
		if set, ok := uids.(imap.UIDSet); ok && len(o.BodySection) > 0 && set.Contains(2) {
			return &imap.Error{Type: imap.StatusResponseTypeNo, Text: "broken"}
		}
		return nil
	})
	x.Exec(`update channels set judging_since = now()`)
	for range maxAsked + 1 {
		x.all(t)
	}
	if got := x.verdicts(); got != "Strom=unsure" {
		t.Errorf("verdicts: %s", got)
	}
}

// What people have sent themselves is left out, but they can change that.
// What people have sent themselves comes only if the AI or they say so.
func TestOwnMails(t *testing.T) {
	t.Parallel()
	for login, want := range map[string][]string{" Ben@GoogleMail.com": {"ben@gmail.com", "ben@googlemail.com"}, "Ben@example.org": {"ben@example.org"}, "ben": nil} {
		if got := feed.OwnAddresses(login); !slices.Equal(got, want) {
			t.Errorf("%s: %v", login, got)
		}
	}
	x := startList(t)
	own := func(mail string) string {
		return regexp.MustCompile(`(?m)^From: .*$`).ReplaceAllString(mail, "From: "+mailLogin+"\r")
	}
	x.add(t, own(withFile("1", "Rechnung 1", "Hallo", "application/pdf", "r.pdf")), time.Now())
	x.add(t, own(withFile("2", "Foto", "Hallo", "image/jpeg", "scan.jpg")), time.Now())
	x.add(t, own(plain("3", "Re: Frage", "Der Vertrag ist da")), time.Now())
	x.add(t, own(plain("4", "Kündigung", "Hiermit kündige ich")), time.Now())
	x.add(t, withFile("5", "Rechnung 5", "Hallo", "application/pdf", "r.pdf"), time.Now())
	x.all(t)
	if got := x.choices(); got["Rechnung 1"] != "unsure unclear" || got["Foto"] != "unsure unclear" || got["Re: Frage"] != "leave nothing" || got["Kündigung"] != "unsure unclear" || got["Rechnung 5"] != "take likely" {
		t.Error(got)
	}
}

// A word in the text of a newsletter says nothing, one in its subject does.
func TestNewsletters(t *testing.T) {
	t.Parallel()
	x := startList(t)
	from := func(sender, mail string) string {
		return regexp.MustCompile(`(?m)^From: .*$`).ReplaceAllString(mail, "From: "+sender+"\r")
	}
	x.add(t, from("news@shop.example", plain("1", "Winterschuhe", "auf Rechnung")), time.Now())
	x.add(t, from("news@shop.example", plain("2", "Ihre Rechnung", "Hallo")), time.Now())
	x.add(t, from("info@newsome.example", plain("3", "Hallo", "Ihr Vertrag")), time.Now())
	x.all(t)
	if got := x.choices(); got["Winterschuhe"] != "leave nothing" || got["Ihre Rechnung"] != "unsure unclear" || got["Hallo"] != "unsure unclear" {
		t.Error(got)
	}
}

// 0044 looks once more at mails with large pictures, which were sorted out.
func TestPicturesAreNotSortedOut(t *testing.T) {
	t.Parallel()
	x := startList(t)
	for _, m := range []string{withScan("1", "Dell"), withFile("2", "Gruss", "Hallo", "image/jpeg", "logo.jpg"), strings.Replace(withScan("3", "Mode"), "Laden@", "newsletter@", 1), plain("4", "Hallo", "Hallo")} {
		x.add(t, m, time.Now())
	}
	x.all(t)
	x.Exec(`update mailbox_mails set sign = 'nothing'`)
	sql, err := fs.ReadFile(migrations.Files, "0044_pictures.sql")
	if err != nil {
		t.Fatal(err)
	}
	x.Exec(string(sql))
	if got := dbtest.Get[string](x.Env, `select string_agg(subject, ', ') from mailbox_mails where sign = 'unclear'`); got != "Dell" {
		t.Errorf("open again: %s", got)
	}
}
