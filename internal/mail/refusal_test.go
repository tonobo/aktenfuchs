package mail

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
)

func later() error { return &imap.Error{Type: imap.StatusResponseTypeNo, Text: "Too many requests"} }

// A server that hands out some texts per connection and then refuses without a code.
func TestJudgeThrottledWithoutCode(t *testing.T) {
	t.Parallel()
	x := startList(t)
	x.App.Services.SetAI(&judgeAI{say: func(string) (string, error) { return "bill", nil }})
	for i := range 40 {
		x.add(t, plain(fmt.Sprint(i), fmt.Sprintf("Strom %02d", i), "Rechnung"), time.Now())
	}
	x.all(t)
	x.Exec(`update channels set judging_since = now()`)
	for range 3 { // three polls while the server is busy
		var n atomic.Int32
		x.refuse(func(o *imap.FetchOptions, _ imap.NumSet) error {
			if len(o.BodySection) > 0 && n.Add(1) > 5 {
				return later()
			}
			return nil
		})
		x.ok(t)
	}
	x.refuse(func(*imap.FetchOptions, imap.NumSet) error { return nil })
	x.all(t)
	x.all(t)
	if n := dbtest.Get[int](x.Env, `select count(*) from mailbox_mails where verdict = 'unsure'`); n != 0 {
		t.Errorf("%d of 40 are unsure for ever, the model was never asked about them", n)
	}
}

// A few seconds without service while the list is made.
func TestListShortRefusal(t *testing.T) {
	t.Parallel()
	for _, refused := range []int32{1, 11, 13, 15} {
		x := startList(t)
		for i := range 300 {
			x.add(t, billNo(i), time.Now())
		}
		var n atomic.Int32
		x.refuse(func(*imap.FetchOptions, imap.NumSet) error {
			if n.Add(1) <= refused {
				return later()
			}
			return nil
		})
		for range 5 {
			_, _ = x.poll(t)
			x.later()
		}
		if got := dbtest.Get[int](x.Env, `select count(*) from mailbox_list where problem = 'unreadable'`); got != 0 {
			t.Errorf("%d refusals in a row: %d mails unreadable for ever", refused, got)
		}
	}
}

func TestSearchRefusedForAMoment(t *testing.T) {
	t.Parallel()
	x := startList(t)
	x.refuse(func(*imap.FetchOptions, imap.NumSet) error { return nil })
	x.add(t, plain("1", "Winterschuhe", "bequem auf Rechnung zahlen"), time.Now())
	searchRefusals.Store(x.user, later)
	x.ok(t)
	searchRefusals.Delete(x.user)
	x.all(t)
	x.all(t)
	if got := x.choices()["Winterschuhe"]; got != "unsure unclear" {
		t.Errorf("after the server works again: %s", got)
	}
}

func TestCarryKeepsWhatAnOrderHasLeft(t *testing.T) {
	t.Parallel()
	x := startList(t)
	for i := range 3 {
		x.add(t, billNo(i), time.Now())
	}
	x.all(t)
	x.order()
	x.all(t)
	x.Exec(`update mailbox_mails set undoing = uid = 1, restoring = uid > 1, taken_at = case when uid = 1 then now() end`) // an undo is running
	x.Exec(`update channels set state = jsonb_set(state, '{validity}', '99') where kind = 'imap'`)
	x.Exec(`update mailbox_mails set mail_key = replace(mail_key, ':' || split_part(mail_key, ':', 3) || ':', ':99:')`)
	x.Exec(`update mail_seen set mail_key = replace(mail_key, ':' || split_part(mail_key, ':', 3) || ':', ':99:')`)
	x.all(t)
	if n := dbtest.Get[int](x.Env, `select count(*) from mailbox_mails where batch is not null and (undoing or restoring)`); n != 3 {
		t.Errorf("%d of 3 are still on their way", n)
	}
}

func TestOrderedByTheMailItself(t *testing.T) {
	t.Parallel()
	x := startList(t)
	doc := func(source string) model.ID {
		id := model.NewID()
		x.Exec(`insert into documents (id, tenant_id, channel_id, title, mime, size, original_sha256, source_kind, source) select $1::uuid, tenant_id, id, 'R', 'application/pdf', 1, md5($1::uuid::text) || md5($1::uuid::text), 'mail', $3::jsonb from channels where id = $2`, id, x.c.ID, source)
		return id
	}
	mail := func(key, mid string, ordered bool) {
		x.Exec(`insert into mailbox_mails (tenant_id, channel_id, mail_key, uid, sent_at, sign, message_id, batch, later) select tenant_id, id, $2, 1, now(), 'likely', $3, case when $4 then gen_random_uuid() end, not $4 from channels where id = $1`, x.c.ID, key, mid, ordered)
	}
	mail("a", "", true)
	if got := dbtest.Get[string](x.Env, `select coalesce(app_ordered($1), 'not ordered')`, doc(`{"mailKey":"a"}`)); got != "old" {
		t.Errorf("mail without Message-ID: %s", got)
	}
	mail("b", "same@x", true)
	mail("c", "same@x", false) // came by itself, its document must not count as ordered
	if got := dbtest.Get[string](x.Env, `select coalesce(app_ordered($1), 'not ordered')`, doc(`{"messageId":"same@x","mailKey":"c"}`)); got != "not ordered" {
		t.Errorf("document of the second mail with the same Message-ID: %s", got)
	}
}

type bin struct {
	app.Documents
	back []model.ID
}

func (b *bin) Trash(context.Context, pgx.Tx, model.ID) error { return nil }
func (b *bin) Restore(_ context.Context, _ pgx.Tx, id model.ID) error {
	b.back = append(b.back, id)
	return nil
}

// The person throws a document away by hand. Seconds later a mail that nobody ordered brings the file again.
func TestWhatIsThrownAwayByHandStaysAway(t *testing.T) {
	t.Parallel()
	x := startList(t)
	b := &bin{}
	x.App.Services.SetDocuments(b)
	x.all(t)
	x.Exec(`update channels set choosing_since = now()`)
	x.add(t, billNo(1), time.Now())
	x.all(t)
	id := dbtest.Get[model.ID](x.Env, `select documents[1] from mailbox_mails`)
	x.Exec(`insert into documents (id, tenant_id, channel_id, title, mime, size, original_sha256, source_kind, status, trashed_at, trashed_from) select $1, tenant_id, id, 'R', 'application/pdf', 1, repeat('a', 64), 'mail', 'trashed', now(), 'filed' from channels where id = $2`, id, x.c.ID)
	x.add(t, billNo(1), time.Now())
	x.all(t)
	x.all(t)
	if len(b.back) != 0 {
		t.Errorf("%d back from the trash, orders: %d", len(b.back), dbtest.Get[int](x.Env, `select count(batch) from mailbox_mails`))
	}
}

// Busy for a moment at the end of one poll and at the start of the next, which follows at once.
func TestRefusedInTwoPollsInARow(t *testing.T) {
	t.Parallel()
	x := startList(t)
	for i := range 2100 { // more than one poll
		x.add(t, billNo(i), time.Now())
	}
	var n atomic.Int32
	var again atomic.Bool
	x.refuse(func(*imap.FetchOptions, imap.NumSet) error {
		if n.Add(1) <= 12 && !again.Load() || again.Load() && n.Load() <= 2 {
			return later()
		}
		return nil
	})
	x.ok(t)
	n.Store(0)
	again.Store(true)
	x.all(t)
	x.later()
	x.all(t)
	if got := dbtest.Get[int](x.Env, `select count(*) from mailbox_list`); got != 2100 {
		t.Errorf("%d of 2100 listed", got)
	}
	if got := dbtest.Get[int](x.Env, `select count(*) from mailbox_list where problem = 'unreadable'`); got != 0 {
		t.Errorf("%d healthy mails unreadable for ever", got)
	}
}

// A server that never searches texts.
func TestWithoutTextSearchNothingGoesToTheAI(t *testing.T) {
	t.Parallel()
	x := startList(t)
	x.refuse(func(*imap.FetchOptions, imap.NumSet) error { return nil })
	searchRefusals.Store(x.user, later)
	x.add(t, plain("1", "Liebe Anna", "Hallo"), time.Now())
	ai := &judgeAI{say: func(string) (string, error) { return "nothing", nil }}
	x.App.Services.SetAI(ai)
	x.Exec(`update channels set judging_since = now()`)
	x.all(t)
	if len(ai.prompts) != 0 {
		t.Errorf("a private mail without any sign went to the AI: %d", len(ai.prompts))
	}
}
