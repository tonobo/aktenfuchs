package mail

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/channels/feed"
	"aktenfuchs/internal/db"
	"aktenfuchs/internal/events"
	"aktenfuchs/internal/model"
)

const (
	listStep  = 500 // mails whose head is fetched at once
	listSteps = 4   // per poll
	maxNames  = 20  // attachments of a mail that are listed
	maxText   = 300 // characters of a subject or name
	maxDoubt  = 3   // mails in a row that cannot be listed, before others are tried
	tryAgain  = 5 * time.Minute
)

// listState is where the list of a mailbox stands. New mails are listed upwards
// from the start, old ones downwards, so that the latest are there first.
type listState struct {
	progress
	State    string `json:"state,omitempty"` // JMAP: of Email at the server; empty: list the folder
	Next     string `json:"next,omitempty"`  // JMAP: State once the folder is listed
	Validity uint32 `json:"validity"`
	Baseline uint32 `json:"baseline"`        // the highest when the mailbox was connected
	Up       uint32 `json:"up"`              // all from Baseline to here are listed
	Down     uint32 `json:"down"`            // all from here to Baseline are listed
	Waits    string `json:"waits,omitempty"` // why the AI judges no mails now
	// Until is when all new mails were listed last. After the server has
	// renumbered, After is what Until was: later mails were not there before.
	Until time.Time `json:"until,omitzero"`
	After time.Time `json:"after,omitzero"`
	// Again are mails that could not be listed. The next poll tries them once more
	// before they count as unreadable.
	Again []again `json:"again,omitempty"`
}

type again struct {
	UID   uint32    `json:"uid"`
	Up    bool      `json:"up,omitempty"`
	Tried time.Time `json:"tried"`
}

// box is an open folder of either protocol. Mails are named by their id at the
// server, which is the end of their key.
type box interface {
	// list adds what is new, and a part of what is old.
	list(ctx context.Context, t *taker, st *listState) (more bool, err error)
	// fetch hands a mail to the taker, or reports that it is gone.
	fetch(ctx context.Context, t *taker, l letter) (found bool, err error)
	// beginnings returns the first lines that a person would see, by id. What is
	// missing has to be asked for alone.
	beginnings(ctx context.Context, ids []string) (map[string]string, error)
	beginning(ctx context.Context, id string) (string, error)
	// personal returns those that come from no list, see readHeads.
	personal(ctx context.Context, ids []string) ([]string, error)
	// refused reports whether err is about one mail and not about the server.
	refused(err error) bool
	mark(ctx context.Context, c feed.Channel, st *progress) (note string, err error)
}

func idOf(key string) string { return key[strings.LastIndex(key, ":")+1:] }

// choose lists what is new and takes what was chosen.
func (b *imapBox) choose(ctx context.Context, a *app.App, c feed.Channel) (feed.Result, error) {
	st := &listState{}
	if err := readState(c, st); err != nil {
		return feed.Result{}, err
	}
	src := imapSource(c)
	if st.Source != src || st.Validity != b.data.UIDValidity {
		high, err := b.highest()
		if err != nil {
			return feed.Result{}, err
		}
		next := &listState{progress: started(c, src), Validity: b.data.UIDValidity, Baseline: high, Up: high, Down: high + 1}
		if st.Source == src {
			next.Since, next.After = st.Since, st.Until
		}
		st = next
		if err := setAside(ctx, a, c, st); err != nil {
			return feed.Result{}, err
		}
	} else if st.reachBack(c) {
		st.Down = st.Baseline + 1 // what is listed already stays as it is
	}
	return choose(ctx, a, c, b, st)
}

// setAside begins with another folder, or with other numbers. The mails are set
// aside until they are found again by key or Message-ID, see carry.
func setAside(ctx context.Context, a *app.App, c feed.Channel, st *listState) error {
	return a.DB.Tx(c.Acting(ctx), func(ctx context.Context, tx pgx.Tx) error {
		if err := c.SaveState(ctx, tx, st); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update mailbox_mails set away = true where channel_id = $1`, c.ID)
		return err
	})
}

func choose(ctx context.Context, a *app.App, c feed.Channel, b box, st *listState) (feed.Result, error) {
	t := newTaker(a, c, &st.progress, st)
	t.closed = t.noted
	if err := a.DB.Tx(c.Acting(ctx), func(ctx context.Context, tx pgx.Tx) error {
		var left bool // of an order whose job is gone
		if err := tx.QueryRow(ctx, `select exists (select 1 from mailbox_mails where channel_id = $1 and (undoing or restoring))`, c.ID).Scan(&left); err != nil || !left {
			return err
		}
		return c.FinishOrders(ctx, tx, time.Now().Add(time.Minute))
	}); err != nil {
		return feed.Result{}, err
	}
	more, err := b.list(ctx, t, st)
	if err != nil {
		return feed.Result{}, err
	}
	left, err := t.takeChosen(ctx, b, st)
	if err == nil && !more && !left { // people wait for the list and for what they have ordered
		if left, err = t.judge(ctx, b, st); err == nil && st.Waits == "" {
			var unnamed bool
			unnamed, err = t.name(ctx, st)
			left = left || unnamed
			if err == nil && !left && st.Waits == "" {
				left, err = t.sift(ctx, b, st)
			}
		}
	}
	if err == nil {
		err = t.settle(ctx)
	}
	if err != nil {
		return feed.Result{}, err
	}
	note, err := b.mark(ctx, c, &st.progress)
	if err != nil {
		return feed.Result{}, err
	}
	if err := t.save(ctx); err != nil {
		return feed.Result{}, err
	}
	if t.first != nil {
		return feed.Result{}, t.first
	}
	res := st.result(more || left)
	res.Note = cmp.Or(note, res.Note)
	return res, nil
}

func (b *imapBox) list(ctx context.Context, t *taker, st *listState) (more bool, err error) {
	if err := b.listAgain(ctx, t, st); err != nil {
		return false, err
	}
	begun := time.Now().UTC()
	fresh, err := b.search(st.Up+1, 0, time.Time{})
	if err != nil {
		return false, err
	}
	slices.Sort(fresh)
	var old []imap.UID
	if st.Down > 1 {
		if old, err = b.search(1, st.Down-1, st.Since); err != nil {
			return false, err
		}
		slices.Sort(old)
	}
	for range listSteps {
		switch {
		case len(fresh) > 0:
			step := fresh[:min(len(fresh), listStep)]
			fresh = fresh[len(step):]
			err = b.listAll(ctx, t, st, step, true)
		case len(old) > 0:
			step := old[max(0, len(old)-listStep):]
			old = old[:len(old)-len(step)]
			err = b.listAll(ctx, t, st, step, false)
		}
		if err != nil {
			return false, err
		}
	}
	if len(fresh) == 0 {
		st.Until = begun
	}
	if err := b.settleDoubt(ctx, t, st); err != nil {
		return false, err
	}
	left, err := b.searchAgain(ctx, t)
	if err != nil {
		return false, err
	}
	if len(fresh)+len(old) > 0 {
		return true, nil
	}
	st.Down = min(st.Down, 1)
	return left, nil
}

// searchAgain makes up for searches that the server has refused.
func (b *imapBox) searchAgain(ctx context.Context, t *taker) (more bool, err error) {
	var uids []int64
	if err := t.app.DB.Tx(t.c.Acting(ctx), func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select uid from mailbox_mails where channel_id = $1 and unsearched and not away order by uid desc limit $2`, t.c.ID, listStep)
		if err != nil {
			return err
		}
		uids, err = pgx.CollectRows(rows, pgx.RowTo[int64])
		return err
	}); err != nil || len(uids) == 0 {
		return false, err
	}
	var set imap.UIDSet
	for _, uid := range uids {
		set.AddNum(imap.UID(uid))
	}
	found, err := b.withWords(set)
	if err != nil || found == nil {
		return false, err
	}
	have := []int64{}
	for uid := range found {
		have = append(have, int64(uid))
	}
	return len(uids) == listStep, t.keep(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update mailbox_mails set unsearched = false, sign = case when sign = 'nothing' and uid = any ($3::bigint[]) and sender !~ $4 then 'unclear' else sign end
			where channel_id = $1 and uid = any ($2::bigint[]) and not away`, t.c.ID, uids, have, bulkSender.String())
		return err
	})
}

// listAll lists some mails. If that fails, it goes on in halves, so that one
// mail that cannot be read, by us or the library, holds up only itself. It is
// marked only once another one could be listed: when nothing works, it is not
// because of the mails. An error leaves the stored state as it was.
func (b *imapBox) listAll(ctx context.Context, t *taker, st *listState, uids []imap.UID, up bool) error {
	up0, down0 := st.Up, st.Down
	if up {
		st.Up = uint32(uids[len(uids)-1])
	} else {
		st.Down = uint32(uids[0])
	}
	err := b.listStep(ctx, t, st, uids)
	if err == nil || ctx.Err() != nil || errors.Is(err, feed.ErrNoChannel) || busy(err) {
		return err
	}
	up1, down1 := st.Up, st.Down
	st.Up, st.Down = up0, down0
	if err := b.reopen(ctx, t); err != nil {
		return err
	}
	if n := len(uids) / 2; n > 0 {
		first, second := uids[:n], uids[n:]
		if !up {
			first, second = second, first
		}
		if err := b.listAll(ctx, t, st, first, up); err != nil {
			return err
		}
		return b.listAll(ctx, t, st, second, up)
	}
	st.Up, st.Down = up1, down1
	if err = b.listStep(ctx, t, st, uids); err == nil || ctx.Err() != nil || errors.Is(err, feed.ErrNoChannel) || busy(err) {
		return err
	}
	t.doubt = append(t.doubt, doubtful{uids[0], up, err})
	if err := b.reopen(ctx, t); err != nil || len(t.doubt) < maxDoubt {
		return err
	}
	return b.settleDoubt(ctx, t, st)
}

// listAgain tries once more what could not be listed in an earlier poll.
func (b *imapBox) listAgain(ctx context.Context, t *taker, st *listState) error {
	for _, a := range slices.Clone(st.Again) {
		if time.Since(a.Tried) < tryAgain {
			continue // the server may still be busy
		}
		uid := imap.UID(a.UID)
		var err error
		for range 2 {
			before := st.Again
			st.Again = slices.DeleteFunc(slices.Clone(before), func(o again) bool { return o.UID == a.UID })
			if err = b.listStep(ctx, t, st, []imap.UID{uid}); err == nil {
				break
			}
			st.Again = before
			if ctx.Err() != nil || errors.Is(err, feed.ErrNoChannel) || busy(err) {
				return err
			}
			if err := b.reopen(ctx, t); err != nil {
				return err
			}
		}
		if err != nil {
			t.doubt = append(t.doubt, doubtful{uid, a.Up, err})
		}
	}
	return b.settleDoubt(ctx, t, st)
}

// doubtful is a mail that could not be listed.
type doubtful struct {
	uid imap.UID
	up  bool
	err error
}

// keepDoubt is keep once it is known that the server lists other mails. What it
// could not list goes on the list of the next poll, or is marked if it comes from
// there.
func (t *taker) keepDoubt(ctx context.Context, st *listState, also func(ctx context.Context, tx pgx.Tx) error) error {
	before := st.Again
	st.Again = slices.Clone(before)
	var unreadable []doubtful
	for _, d := range t.doubt {
		a := again{uint32(d.uid), d.up, time.Now().UTC()}
		if i := slices.IndexFunc(st.Again, func(o again) bool { return o.UID == a.UID }); i >= 0 {
			st.Again = slices.Delete(st.Again, i, i+1)
			unreadable = append(unreadable, d)
		} else {
			st.Again = append(st.Again, a)
		}
	}
	err := t.keep(ctx, func(ctx context.Context, tx pgx.Tx) error {
		for _, d := range unreadable {
			t.app.Log.Warn("a mail cannot be listed", "channel", t.c.ID, "uid", d.uid, "err", d.err)
			if _, err := tx.Exec(ctx, `insert into mailbox_mails (tenant_id, channel_id, mail_key, uid, sent_at, later, sign, problem) values ($1, $2, $3, $4, now(), $5, 'unclear', 'unreadable')
				on conflict (channel_id, mail_key) do update set away = false`, t.c.Tenant, t.c.ID, imapKey(st.Source, st.Validity, d.uid), int64(d.uid), d.up); err != nil {
				return err
			}
		}
		return also(ctx, tx)
	})
	if err != nil {
		st.Again = before
		return err
	}
	t.doubt = nil
	return nil
}

// settleDoubt decides about mails that failed after the last one that worked, by
// asking for one that has worked before, or if there is none for some others.
func (b *imapBox) settleDoubt(ctx context.Context, t *taker, st *listState) error {
	if len(t.doubt) == 0 {
		return nil
	}
	var known int64
	err := t.app.DB.Tx(t.c.Acting(ctx), func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select uid from mailbox_mails where channel_id = $1 and not away and problem is null order by uid desc limit 1`, t.c.ID).Scan(&known)
	})
	try := []imap.UID{imap.UID(known)}
	if errors.Is(err, pgx.ErrNoRows) {
		all, err := b.search(1, 0, time.Time{})
		if err != nil {
			return err
		}
		all = slices.DeleteFunc(all, func(uid imap.UID) bool {
			return slices.ContainsFunc(t.doubt, func(d doubtful) bool { return d.uid == uid })
		})
		if try = nil; len(all) > 0 {
			slices.Sort(all)
			try = slices.Compact([]imap.UID{all[0], all[len(all)/2], all[len(all)-1]})
		}
	} else if err != nil {
		return err
	}
	works := false
	for _, uid := range try {
		if _, err := b.heads(imap.UIDSetNum(uid)); err == nil {
			works = true
			break
		} else if busy(err) {
			return err
		}
		if err := b.reopen(ctx, t); err != nil {
			return err
		}
	}
	if !works {
		return t.doubt[0].err
	}
	return t.keepDoubt(ctx, st, func(context.Context, pgx.Tx) error { return nil })
}

// busy reports whether the server asks us to come back later.
func busy(err error) bool {
	var no *imap.Error
	return errors.As(err, &no) && slices.Contains([]imap.ResponseCode{"THROTTLED", "OVERQUOTA", "LIMIT", "UNAVAILABLE", "INUSE", "SERVERBUG"}, no.Code)
}

// reopen connects again if the connection has ended.
func (b *imapBox) reopen(ctx context.Context, t *taker) error {
	if b.Noop().Wait() == nil {
		return nil
	}
	b.close()
	n, err := openIMAP(ctx, t.app, t.c)
	if err != nil {
		return err
	}
	validity := b.data.UIDValidity
	if *b = *n; b.data.UIDValidity != validity {
		return errors.New("the server has renumbered the mailbox")
	}
	return nil
}

type listed struct {
	Key        string    `json:"key"`
	UID        uint32    `json:"uid"`
	Sender     string    `json:"sender"`
	SenderName string    `json:"name"`
	Subject    string    `json:"subject"`
	Sent       time.Time `json:"sent"`
	Files      []string  `json:"files"`
	Size       int64     `json:"size"`
	Later      bool      `json:"later"`
	Sign       string    `json:"sign"`
	MessageID  string    `json:"message_id"`
	Unsearched bool      `json:"unsearched"`
}

func (b *imapBox) listStep(ctx context.Context, t *taker, st *listState, uids []imap.UID) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	set := imap.UIDSetNum(uids...)
	inText, err := b.withWords(set)
	if err != nil {
		return err
	}
	mails, err := b.heads(set)
	if err != nil {
		return err
	}
	rows, own := make([]listed, 0, len(mails)), feed.OwnAddresses(t.c.Config.Username)
	for _, m := range mails {
		if m.Envelope == nil || !slices.Contains(uids, m.UID) {
			continue
		}
		rows = append(rows, st.row(m, own, inText[m.UID], inText == nil))
	}
	insert := func(ctx context.Context, tx pgx.Tx) error { return t.insert(ctx, tx, rows) }
	if len(rows) == 0 { // proves nothing about the server
		return t.keep(ctx, insert)
	}
	return t.keepDoubt(ctx, st, insert)
}

// insert puts mails on the list.
func (t *taker) insert(ctx context.Context, tx pgx.Tx, rows []listed) error {
	tag, err := tx.Exec(ctx, `insert into mailbox_mails (tenant_id, channel_id, mail_key, uid, sender, sender_name, subject, sent_at, files, size, later, sign, message_id, unsearched, taken_at, company)
			select $1, $2, x.key, x.uid, x.sender, x.name, x.subject, x.sent, coalesce(x.files, '{}'), x.size, x.later,
				x.sign, x.message_id, x.unsearched, (select s.seen_at from mail_seen s where s.channel_id = $2 and s.mail_key = x.key),
				(select k.company from mailbox_mails k where k.channel_id = $2 and k.sender = x.sender and k.sender_name = x.name and k.company is not null limit 1)
			from jsonb_to_recordset($3::jsonb) as x (key text, uid bigint, sender text, name text, subject text, sent timestamptz, files text[], size bigint, later boolean, sign text, message_id text, unsearched boolean)
			on conflict (channel_id, mail_key) do update set away = false, sender = excluded.sender, sender_name = excluded.sender_name, company = excluded.company, subject = excluded.subject,
				sent_at = excluded.sent_at, files = excluded.files, size = excluded.size, sign = excluded.sign, message_id = excluded.message_id, unsearched = excluded.unsearched,
				problem = nullif(mailbox_mails.problem, 'unreadable')
				where mailbox_mails.away or mailbox_mails.problem = 'unreadable'`, t.c.Tenant, t.c.ID, db.JSON(rows))
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	if err := t.carry(ctx, tx, rows); err != nil {
		return err
	}
	return events.Publish(ctx, tx, events.Event{Type: events.TypeChannel, Tenant: t.c.Tenant, Data: map[string]model.ID{"id": t.c.ID}})
}

func (b *imapBox) heads(set imap.UIDSet) ([]*imapclient.FetchMessageBuffer, error) {
	return b.Fetch(set, &imap.FetchOptions{UID: true, Envelope: true, InternalDate: true, RFC822Size: true, BodyStructure: &imap.FetchItemBodyStructure{Extended: true}}).Collect()
}

// carry hands on what is known of mails that were set aside and are found again
// under another key.
func (t *taker) carry(ctx context.Context, tx pgx.Tx, rows []listed) error {
	names := make([]string, len(rows))
	for i, r := range rows {
		names[i] = r.Key
	}
	if _, err := tx.Exec(ctx, `with old as (delete from mailbox_mails o using mailbox_mails n
				where o.channel_id = $1 and n.channel_id = $1 and o.away and n.mail_key = any ($2) and not n.away and o.message_id <> '' and n.message_id = o.message_id
					and n.decision is null and n.batch is null and n.taken_at is null
				returning o.*, n.mail_key as now_key)
			update mailbox_mails m set decision = o.decision, verdict = o.verdict, asked = o.asked, batch = o.batch, taken_at = o.taken_at,
				documents = o.documents, known = o.known, problem = o.problem, later = m.later or o.later,
				undoing = o.undoing, restoring = o.restoring, undone_at = o.undone_at
			from old o where m.channel_id = $1 and m.mail_key = o.now_key`, t.c.ID, names); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `insert into mail_seen (tenant_id, channel_id, mail_key) select tenant_id, channel_id, mail_key from mailbox_mails
		where channel_id = $1 and mail_key = any ($2) and taken_at is not null on conflict do nothing`, t.c.ID, names)
	return err
}

// withWords asks the server which of these mails have one of the words. A server
// that does not search now, or never, is no reason to stop: subject and
// attachments remain. Then nil says that nobody has looked at the text.
func (b *imapBox) withWords(set imap.UIDSet) (map[imap.UID]bool, error) {
	for _, words := range [][]string{textWords, ascii(textWords)} {
		or := anyOf(words)
		c := imap.SearchCriteria{UID: []imap.UIDSet{set}}
		c.And(&or)
		data, err := b.UIDSearch(&c, nil).Wait()
		var no *imap.Error
		if errors.As(err, &no) && !busy(err) {
			continue // perhaps it knows no umlauts
		}
		if err != nil {
			return nil, err
		}
		found := map[imap.UID]bool{}
		for _, uid := range data.AllUIDs() {
			found[uid] = true
		}
		return found, nil
	}
	return nil, nil
}

func (st *listState) row(m *imapclient.FetchMessageBuffer, own []string, inText, unsearched bool) listed {
	r := listed{Key: imapKey(st.Source, st.Validity, m.UID), UID: uint32(m.UID), Subject: m.Envelope.Subject, Sent: m.Envelope.Date, Size: m.RFC822Size, Unsearched: unsearched, Later: uint32(m.UID) > st.Baseline || !st.After.IsZero() && m.InternalDate.After(st.After),
		MessageID: m.Envelope.MessageID}
	if len(m.Envelope.From) > 0 {
		r.Sender, r.SenderName = m.Envelope.From[0].Addr(), m.Envelope.From[0].Name
	}
	return r.complete(m.InternalDate, partsOf(m.BodyStructure), own, inText)
}

// complete cleans what the server says of a mail and adds its sign.
func (r listed) complete(received time.Time, parts []attached, own []string, inText bool) listed {
	// In UTC, because a mail may name a time zone that neither JSON nor Postgres takes.
	// A date of its own that cannot be true is worth less than that of the server.
	if r.Sent = r.Sent.UTC(); r.Sent.Year() < 1980 || r.Sent.After(time.Now().AddDate(0, 0, 2)) {
		r.Sent = received.UTC()
	}
	subject := r.Subject
	r.Subject, r.MessageID = short(subject), short(strings.Trim(strings.TrimSpace(r.MessageID), "<>"))
	r.Sender, r.SenderName = strings.ToLower(short(r.Sender)), short(r.SenderName)
	if slices.Contains(own, r.Sender) {
		r.Sign, r.Files = signOfOwn(subject, parts)
		r.Unsearched = false
	} else {
		r.Sign, r.Files = signOf(subject, parts, r.Sender, inText)
	}
	r.Files = r.Files[:min(len(r.Files), maxNames)]
	for i, name := range r.Files {
		r.Files[i] = short(name)
	}
	return r
}

func short(s string) string {
	r := []rune(feed.Clean(s))
	return string(r[:min(len(r), maxText)])
}

// due are the mails to fetch, of mailbox_list l and channels c.
const due = ` l.taken_at is null and not l.restoring and not l.undoing and l.problem is null and l.choice = 'take' and (l.batch is not null or l.later and c.choosing_since is not null)`

// wanted reports whether a mail is still to be fetched. The person may have
// changed their mind since the poll began or since the last try.
func (t *taker) wanted(ctx context.Context, tx pgx.Tx, key string) (ok bool, err error) {
	err = tx.QueryRow(ctx, `select exists (select 1 from mailbox_list l join channels c on c.id = l.channel_id where l.channel_id = $1 and l.mail_key = $2 and`+due+`)`, t.c.ID, key).Scan(&ok)
	return ok, err
}

// noted is told what became of a mail.
func (t *taker) noted(ctx context.Context, tx pgx.Tx, l letter, code string) error {
	if code != "" {
		// Of one that was here before, what is left of it stays.
		_, err := tx.Exec(ctx, `update mailbox_mails set problem = case when documents = '{}' then $3 end, taken_at = case when documents <> '{}' then now() end where channel_id = $1 and mail_key = $2`, t.c.ID, l.key, code)
		return err
	}
	// Whoever undoes an order waits for the lock on the channel, or has been here before.
	ok, err := t.wanted(ctx, tx, l.key)
	if err != nil {
		return err
	}
	// What an interrupted try has stored since the order is new because of it, too.
	rows, err := tx.Query(ctx, `select d.id from documents d, mailbox_mails m where m.channel_id = $1 and m.mail_key = $2 and d.id = any ($3::uuid[]) and d.channel_id = $1
		and uuid_extract_timestamp(d.id) >= uuid_extract_timestamp(m.batch) and not exists (select 1 from mailbox_mails o where o.channel_id = $1 and o.documents @> array[d.id])`,
		t.c.ID, l.key, append([]model.ID{}, l.got.Known...))
	if err != nil {
		return err
	}
	again, err := pgx.CollectRows(rows, pgx.RowTo[model.ID])
	if err != nil {
		return err
	}
	l.got.Made = append(l.got.Made, again...)
	if _, err := tx.Exec(ctx, `update mailbox_mails set taken_at = case when $3 then now() end, documents = documents || $4::uuid[], known = known || $5::uuid[]
		where channel_id = $1 and mail_key = $2`, t.c.ID, l.key, ok, append([]model.ID{}, l.got.Made...), append([]model.ID{}, l.got.Known...)); err != nil {
		return err
	}
	if ok { // an undo may have put one that was there already into the trash just now
		rows, err := tx.Query(ctx, `select d.id from documents d where d.id = any ($1::uuid[]) and d.tenant_id = $2 and d.status = 'trashed'
			and exists (select 1 from mailbox_mails o where o.channel_id = $3 and o.undone_at > $4 and o.undone_at = d.trashed_at and o.documents || o.known @> array[d.id])
			and exists (select 1 from mailbox_mails m where m.channel_id = $3 and m.mail_key = $5 and m.batch is not null) for update of d`,
			append([]model.ID{}, l.got.Known...), t.c.Tenant, t.c.ID, l.from, l.key)
		if err != nil {
			return err
		}
		back, err := pgx.CollectRows(rows, pgx.RowTo[model.ID])
		if err != nil {
			return err
		}
		for _, id := range back {
			if err := t.app.Services.Documents().Restore(ctx, tx, id); err != nil {
				return err
			}
		}
		return nil
	}
	for _, id := range l.got.Made { // as if it had been undone a moment later
		if err := t.app.Services.Documents().Trash(ctx, tx, id); err != nil {
			return err
		}
	}
	return nil
}

// takeChosen takes what the person has chosen, and of the mails that arrived
// since then what the rules and signs choose.
func (t *taker) takeChosen(ctx context.Context, b box, st *listState) (more bool, err error) {
	var keys, waiting []string
	err = t.app.DB.Tx(t.c.Acting(ctx), func(ctx context.Context, tx pgx.Tx) error {
		tries := append([]string{}, sortedKeys(st.Tries)...)
		rows, err := tx.Query(ctx, `select l.mail_key from mailbox_list l join channels c on c.id = l.channel_id
			where l.channel_id = $1 and reverse(split_part(reverse(l.mail_key), ':', 1)) <> all ($2::text[]) and`+due+`
			order by l.uid desc limit $3`, t.c.ID, tries, batch+1)
		if err != nil {
			return err
		}
		if keys, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil || len(tries) == 0 {
			return err
		}
		rows, err = tx.Query(ctx, `select mail_key from mailbox_mails where channel_id = $1 and reverse(split_part(reverse(mail_key), ':', 1)) = any ($2::text[]) and not away order by uid`, t.c.ID, tries)
		if err != nil {
			return err
		}
		waiting, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	if err != nil {
		return false, err
	}
	for id := range st.Tries { // no longer on the list
		if !slices.ContainsFunc(waiting, func(key string) bool { return idOf(key) == id }) {
			delete(st.Tries, id)
		}
	}
	if more = len(keys) > batch; more {
		keys = keys[:batch]
	}
	if st.full() {
		keys, more = nil, false
	}
	for _, key := range append(keys, waiting...) {
		l := letter{id: idOf(key), key: key}
		ok := false
		if err := t.app.DB.Tx(t.c.Acting(ctx), func(ctx context.Context, tx pgx.Tx) (err error) {
			ok, err = t.wanted(ctx, tx, l.key)
			return err
		}); err != nil {
			return false, err
		}
		if !ok {
			delete(st.Tries, l.id)
			continue
		}
		found, err := b.fetch(ctx, t, l)
		if err == nil && !found { // moved or deleted meanwhile
			delete(st.Tries, l.id)
			err = t.keep(ctx, func(ctx context.Context, tx pgx.Tx) error { return t.closed(ctx, tx, l, "gone") })
		}
		if err != nil {
			return false, err
		}
	}
	return more, nil
}
