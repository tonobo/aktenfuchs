package channels_test

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/channels"
	"aktenfuchs/internal/channels/feed"
	"aktenfuchs/internal/channels/feed/feedtest"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
)

const (
	orderA = model.ID("00000000-0000-7000-8000-00000000000a")
	orderB = model.ID("00000000-0000-7000-8000-00000000000b")
	doc1   = "00000000-0000-7000-9000-000000000001"

	// Shown as taken, though the document is in the trash.
	lost = `select count(*) from mailbox_mails m where taken_at is not null and exists (select 1 from documents d where d.id = any (m.documents || m.known) and d.status = 'trashed')`
	left = `select count(*) from mailbox_mails where undoing or restoring`
)

type orders struct {
	*feedtest.Whole
	anna dbtest.Person
	a    *apptest.Client
	c    feed.Channel
}

func startOrders(t *testing.T) *orders {
	s := feedtest.Start(t, channels.Register, nil)
	o := &orders{Whole: s, anna: s.User("Anna")}
	o.a = s.As(o.anna)
	conf, wrong := feed.ParseConfig(model.ChannelIMAP, map[string]any{"host": "mail.example.org", "port": 993, "username": "anna", "choose": true, "sinceDays": 0})
	if len(wrong) > 0 {
		t.Fatal(wrong)
	}
	o.c = feedtest.Channel(t, s.Server, o.anna, model.ChannelIMAP, conf, "x")
	s.Exec(`update channels set connected_by = $2 where id = $1`, o.c.ID, o.anna.ID)
	return o
}

// taken adds mails 1 to n of orderA, each with a document of its own.
func (o *orders) taken(n int) {
	o.Exec(`insert into documents (id, tenant_id, channel_id, title, mime, size, original_sha256, source_kind, status, filed_at)
		select ('00000000-0000-7000-9000-' || lpad(g::text, 12, '0'))::uuid, $1::uuid, $2::uuid, 'R', 'application/pdf', 1, md5(g::text) || md5(g::text), 'mail', 'filed', now() from generate_series(1, $3::int) g`, o.anna.Tenant, o.c.ID, n)
	o.Exec(`insert into mailbox_mails (tenant_id, channel_id, mail_key, uid, sender, sent_at, sign, batch, taken_at, documents)
		select $1::uuid, $2::uuid, 'k' || lpad(g::text, 6, '0'), g, 'a@example.org', now(), 'likely', $4::uuid, now(), array[('00000000-0000-7000-9000-' || lpad(g::text, 12, '0'))::uuid] from generate_series(1, $3::int) g`, o.anna.Tenant, o.c.ID, n, orderA)
	o.Exec(`insert into mail_seen (tenant_id, channel_id, mail_key) select tenant_id, channel_id, mail_key from mailbox_mails`)
}

func (o *orders) do(t *testing.T, path string, body object, out any) {
	t.Helper()
	if status, code := o.a.JSON("POST", "/channels/"+string(o.c.ID)+"/mails"+path, body, out); status >= 300 {
		t.Fatal(path, status, code)
	}
}

func (o *orders) is(t *testing.T, what, query string, want int) {
	t.Helper()
	if n := dbtest.Get[int](o.Env, query); n != want {
		t.Errorf("%s: %d, want %d", what, n, want)
	}
}

const trashed = `select count(*) from documents where status = 'trashed'`

// The program stopped in the middle of an undo and of an order. The worker does the rest.
func TestOrdersAreFinishedByTheWorker(t *testing.T) {
	o := startOrders(t)
	o.taken(120)
	var order struct {
		Batch model.ID
		Mails int
	}
	o.do(t, "/undo", object{"batch": orderA}, nil)
	o.is(t, "undone", trashed, 120)
	o.Exec(`update mailbox_mails set batch = $1, taken_at = now(), undoing = true where uid <= 60`, orderA)
	o.Exec(`update documents set status = 'filed', trashed_at = null, trashed_from = null where id in (select documents[1] from mailbox_mails where undoing)`)
	o.Exec(`update mailbox_mails set batch = $1, restoring = true where uid > 60`, orderB)
	o.Exec(`update jobs set run_at = now()`)

	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- o.App.Serve(ctx, []app.Role{app.RoleWorker}, nil) }()
	t.Cleanup(func() {
		stop()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	eventually(t, "finished", func() bool { return dbtest.Get[int](o.Env, left) == 0 })
	o.is(t, "taken", `select count(*) from mailbox_mails where taken_at is not null and uid > 60`, 60)
	o.is(t, "in the trash", trashed, 60)
	o.is(t, "lost", lost, 0)
	o.do(t, "/take", object{}, &order)
	if order.Mails != 60 {
		t.Errorf("the rest: %+v", order)
	}
	o.is(t, "all back", trashed, 0)
}

func TestTakeWhileAnUndoRuns(t *testing.T) {
	o := startOrders(t)
	o.taken(400)
	var wg sync.WaitGroup
	wg.Go(func() {
		_, _ = o.a.JSON("POST", "/channels/"+string(o.c.ID)+"/mails/undo", object{"batch": orderA}, nil)
	})
	eventually(t, "undo began", func() bool { return dbtest.Get[int](o.Env, trashed) > 0 })
	for range 2 {
		wg.Go(func() { _, _ = o.a.JSON("POST", "/channels/"+string(o.c.ID)+"/mails/take", object{}, nil) })
	}
	wg.Wait()
	o.is(t, "left", left, 0)
	o.is(t, "in the trash", trashed, 0)
	o.is(t, "taken", `select count(*) from mailbox_mails where taken_at is not null`, 400)
}

// An order can be undone while its documents are still on their way back.
func TestUndoOfAnOrderOnItsWay(t *testing.T) {
	o := startOrders(t)
	o.taken(4)
	o.do(t, "/undo", object{"batch": orderA}, nil)
	o.Exec(`update mailbox_mails set batch = $1, restoring = uid > 2, taken_at = case when uid <= 2 then now() end`, orderB)
	o.Exec(`update documents set status = 'filed', trashed_at = null, trashed_from = null where id in (select documents[1] from mailbox_mails where uid <= 2)`)
	o.do(t, "/undo", object{"batch": orderB}, nil)
	o.is(t, "in the trash", trashed, 4)
	o.is(t, "ordered", `select count(*) from mailbox_mails where batch is not null or taken_at is not null or restoring`, 0)
}

func TestOrderWithADocumentElsewhere(t *testing.T) {
	o := startOrders(t)
	o.taken(3)
	other := o.Tenant("business", "Laden")
	o.Member(other, o.anna.ID, "viewer", "active")
	o.Exec(`update documents set tenant_id = $1, channel_id = null, status = 'trashed', trashed_at = now(), trashed_from = 'filed' where id = $2`, other, doc1)
	o.do(t, "/undo", object{"batch": orderA}, nil)
	o.do(t, "/take", object{}, nil)
	o.is(t, "taken", `select count(*) from mailbox_mails where taken_at is not null`, 3)
	o.is(t, "in the trash", trashed, 1)
}

// A mail brought two documents, and one of them has left the trash for good.
func TestOrderFetchesWhatIsGone(t *testing.T) {
	o := startOrders(t)
	o.taken(2)
	o.Exec(`update mailbox_mails set known = array['00000000-0000-7000-9000-000000000002'::uuid] where uid = 1`)
	o.Exec(`update mailbox_mails set batch = $1 where uid = 2`, orderB)
	o.do(t, "/undo", object{"batch": orderA}, nil)
	o.is(t, "in the trash", trashed, 1)
	o.Exec(`delete from documents where status = 'trashed'`)
	o.do(t, "/take", object{}, nil)
	if got := dbtest.Get[string](o.Env, `select concat_ws(' ', taken_at is not null, batch is not null, restoring, documents::text, cardinality(known), (select count(*) from mail_seen s where s.mail_key = m.mail_key)) from mailbox_mails m where uid = 1`); got != "f t f {} 1 0" {
		t.Errorf("not fetched again: %s", got)
	}
}

func TestDecideWhileAnUndoRuns(t *testing.T) {
	o := startOrders(t)
	o.taken(2)
	o.Exec(`update mailbox_mails set undoing = true where uid = 1`)
	o.Exec(`update mailbox_mails set batch = $1, known = array[$2::uuid] where uid = 2`, orderB, doc1)
	o.do(t, "/decide", object{"keys": []string{"k000001"}, "decision": "leave"}, nil)
	if got := dbtest.Get[string](o.Env, `select concat_ws(' ', decision, undoing, batch is not null) from mailbox_mails where uid = 1`); got != "leave t t" {
		t.Errorf("decided: %s", got)
	}
	o.do(t, "/undo", object{"batch": orderB}, nil)
	o.is(t, "in the trash", trashed, 2)
	o.is(t, "lost", lost, 0)
	if status, _ := o.a.JSON("POST", "/channels/"+string(o.c.ID)+"/mails/undo", object{"batch": orderB}, nil); status != http.StatusNotFound {
		t.Errorf("undone twice: %d", status)
	}
}

// Take, undo and decide lock in the same order.
func TestOrdersDoNotLockEachOther(t *testing.T) {
	o := startOrders(t)
	o.Exec(`insert into mailbox_mails (tenant_id, channel_id, mail_key, uid, sender, sent_at, sign) select $1::uuid, $2::uuid, 'k' || lpad((1000 - g)::text, 6, '0'), g, 'a@example.org', now(), 'likely' from generate_series(1, 500) g`, o.anna.Tenant, o.c.ID)
	keys := dbtest.Get[[]string](o.Env, `select array_agg(mail_key) from mailbox_mails`)
	var wg sync.WaitGroup
	for path, body := range map[string]object{"/take": {}, "/decide": {"keys": keys, "decision": "take"}, "/rule": {"sender": "a@example.org", "action": "always"}} {
		wg.Go(func() {
			for range 25 {
				if status, code := o.a.JSON("POST", "/channels/"+string(o.c.ID)+"/mails"+path, body, nil); status >= 300 {
					t.Errorf("%s: %d %s", path, status, code)
				}
			}
		})
	}
	wg.Wait()
}

// As the old version leaves it when it is stopped in the middle, or a dead job.
func TestAnUndoCanBeAskedForAgain(t *testing.T) {
	o := startOrders(t)
	o.taken(3)
	o.Exec(`update mailbox_mails set undoing = true`)
	base := "/channels/" + string(o.c.ID) + "/mails"
	status, code := o.a.JSON("POST", base+"/undo", object{"batch": orderA}, nil)
	if status != http.StatusOK {
		t.Errorf("%d %s", status, code)
	}
	o.is(t, "in the trash", trashed, 3)
	o.is(t, "left", left, 0)
}

// Two documents of one mail, one deleted for good. Ordered again, undone before the mail is fetched.
func TestUndoBeforeAMailIsFetchedAgain(t *testing.T) {
	o := startOrders(t)
	o.taken(2)
	o.Exec(`delete from mailbox_mails where uid = 2`)
	o.Exec(`update mailbox_mails set documents = array(select id from documents)`)
	o.do(t, "/undo", object{"batch": orderA}, nil)
	o.is(t, "in the trash", trashed, 2)
	o.Exec(`delete from documents where id = $1`, doc1)
	var out struct{ Batch model.ID }
	o.do(t, "/take", object{}, &out)
	o.do(t, "/undo", object{"batch": out.Batch}, nil)
	o.is(t, "in the trash after the undo", trashed, 1)
}

// Ben signs in to the mailbox while Anna's click waits for the lock.
func TestAMailboxChangesHandsDuringAClick(t *testing.T) {
	for _, path := range []string{"/judge", "/take"} {
		o := startOrders(t)
		ben := o.User("Ben")
		tx, err := o.Super.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(t.Context(), `update channels set connected_by = $2 where id = $1`, o.c.ID, ben.ID); err != nil {
			t.Fatal(err)
		}
		done := make(chan int)
		go func() {
			status, _ := o.a.JSON("POST", "/channels/"+string(o.c.ID)+"/mails"+path, object{"on": true}, nil)
			done <- status
		}()
		time.Sleep(500 * time.Millisecond)
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		status := <-done
		if got := dbtest.Get[string](o.Env, `select concat_ws(' ', connected_by = $1, judging_since is not null, choosing_since is not null) from channels where kind = 'imap'`, ben.ID); got != "t f f" {
			t.Errorf("%s: %d; Ben's, judging, new mails come: %s", path, status, got)
		}
	}
}

// The same for "never" and for a single mail.
func TestLeavingAMailThatIsFetchedAgain(t *testing.T) {
	for path, body := range map[string]object{"/rule": {"sender": "a@example.org", "action": "never"}, "/decide": {"keys": []string{"k000001"}, "decision": "leave"}} {
		o := startOrders(t)
		o.taken(1)
		o.Exec(`update mailbox_mails set taken_at = null`)
		o.do(t, path, body, nil)
		o.is(t, path+": undoing", `select count(*) from mailbox_mails where undoing and batch is not null`, 1)
		o.is(t, path+": jobs", `select count(*) from jobs where kind = 'channels.order'`, 1)
	}
}
