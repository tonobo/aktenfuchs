package mail

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/emersion/go-sasl"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/channels/feed"
	"aktenfuchs/internal/channels/signin"
)

const (
	imapStartTLSPort = 143
	imapGreeting     = 30 * time.Second
	checkTimeout     = 45 * time.Second
)

// imapState is where fetching stands. Mails are numbered by UID, upwards, and
// the numbers hold as long as UIDValidity stays the same.
type imapState struct {
	progress
	Validity uint32 `json:"validity"`
	Last     uint32 `json:"last"`     // all up to here are done or in Tries
	Baseline uint32 `json:"baseline"` // the highest at the start
	// Recheck: the server has renumbered, so mails up to Baseline may be known.
	Recheck bool `json:"recheck,omitempty"`
}

type imapBox struct {
	*imapclient.Client
	data *imap.SelectData
	stop func() bool
}

func (b *imapBox) close() {
	b.stop()
	_ = b.Close()
}

// openIMAP connects, logs in and opens the folder. The password is never sent
// without TLS: port 143 upgrades, all others speak TLS from the start.
func openIMAP(ctx context.Context, a *app.App, c feed.Channel) (*imapBox, error) {
	b, err := enterIMAP(ctx, a, c)
	if err != nil {
		return nil, err
	}
	if err := b.open(c.Config.Folder, c.Config.Choose && c.Config.Keyword == "" && c.Config.MoveTo == ""); err != nil {
		return nil, err
	}
	return b, nil
}

// enterIMAP connects and logs in, with a password or a token.
func enterIMAP(ctx context.Context, a *app.App, c feed.Channel) (*imapBox, error) {
	upgrade := c.Config.Port == imapStartTLSPort
	if c.Config.Auth == "" {
		return openBox(ctx, c, upgrade, passwordLogin(c))
	}
	token, fresh, err := signin.Access(ctx, a, c, false)
	if err != nil {
		return nil, err
	}
	b, err := openBox(ctx, c, upgrade, tokenLogin(c, token))
	if feed.CodeOf(err) != feed.CodeMailboxRefused || fresh || c.Trial {
		return b, err
	}
	// The token may have been withdrawn before its time.
	if token, _, err = signin.Access(ctx, a, c, true); err != nil {
		return nil, err
	}
	return openBox(ctx, c, upgrade, tokenLogin(c, token))
}

func openBox(ctx context.Context, c feed.Channel, upgrade bool, login func(*imapBox) error) (*imapBox, error) {
	var client *imapclient.Client
	var raw net.Conn
	var err error
	if upgrade {
		if raw, err = c.Config.Dialer().DialContext(ctx, "tcp", c.Config.HostPort()); err != nil {
			return nil, err
		}
		stop := time.AfterFunc(imapGreeting, func() { _ = raw.Close() })
		client, err = imapclient.NewStartTLS(raw, &imapclient.Options{TLSConfig: c.Config.TLS(c.Config.Host)})
		stop.Stop()
		var refused *imap.Error
		if errors.As(err, &refused) {
			return nil, feed.Problem("The server offers no encryption on port 143. Use port 993.")
		}
		if err != nil {
			return nil, fmt.Errorf("starttls: %w", err)
		}
	} else {
		if raw, err = c.Config.DialTLS(ctx, c.Config.HostPort()); err != nil {
			return nil, err
		}
		client = imapclient.New(raw, nil)
	}
	b := &imapBox{Client: client, stop: context.AfterFunc(ctx, func() { _ = client.Close() })}
	if err = b.WaitGreeting(); err == nil {
		err = login(b)
	}
	if err != nil {
		b.close()
		return nil, err
	}
	return b, nil
}

// open selects a folder. If that fails, the connection is closed.
func (b *imapBox) open(folder string, readOnly bool) (err error) {
	b.data, err = b.Select(folder, &imap.SelectOptions{ReadOnly: readOnly}).Wait()
	if err == nil {
		return nil
	}
	b.close()
	var no *imap.Error
	if errors.As(err, &no) && no.Type == imap.StatusResponseTypeNo {
		return feed.Coded{Code: feed.CodeFolder, Text: feed.Problemf("The folder “%s” does not exist or cannot be opened.", folder)}
	}
	return err
}

var errNobody = feed.Coded{Code: feed.CodeLoginRefused, Text: "Nobody is signed in to this mailbox any more. Sign in again."}

func passwordLogin(c feed.Channel) func(*imapBox) error {
	return func(b *imapBox) error {
		if c.Password == "" { // see app_check_mailboxes
			return errNobody
		}
		var err error
		if caps := b.Caps(); caps.Has(imap.AuthCap(sasl.Plain)) {
			err = b.Authenticate(sasl.NewPlainClient("", c.Config.Username, c.Password))
		} else {
			err = b.Login(c.Config.Username, c.Password).Wait()
		}
		return refusedLogin(err, feed.Coded{Code: feed.CodeLoginRefused, Text: "The mail server refused user name or password."})
	}
}

func tokenLogin(c feed.Channel, token string) func(*imapBox) error {
	return func(b *imapBox) error {
		return refusedLogin(b.Authenticate(&xoauth2{c.Config.Username, token}),
			feed.Coded{Code: feed.CodeMailboxRefused, Text: "The sign-in is good, but the mail server does not open this mailbox with it."})
	}
}

func refusedLogin(err error, refused feed.Coded) error {
	var no *imap.Error
	if !errors.As(err, &no) {
		return err
	}
	if no.Code == imap.ResponseCodeUnavailable {
		return feed.Problem("The mail server is not available right now.")
	}
	return refused
}

// xoauth2 is the SASL mechanism that Google and Microsoft both speak.
type xoauth2 struct{ user, token string }

func (x *xoauth2) Start() (mech string, first []byte, err error) {
	return "XOAUTH2", []byte("user=" + x.user + "\x01auth=Bearer " + x.token + "\x01\x01"), nil
}

// Next gets the reason of a refusal. The refusal itself follows on an empty
// answer.
func (x *xoauth2) Next([]byte) ([]byte, error) { return nil, nil }

func imapSource(c feed.Channel) string {
	return source(c.Config.Host, strconv.Itoa(c.Config.Port), c.Config.Username, c.Config.Folder)
}

func fetchIMAP(ctx context.Context, a *app.App, c feed.Channel) (feed.Result, error) {
	st := &imapState{}
	if err := readState(c, st); err != nil {
		return feed.Result{}, err
	}
	b, err := openIMAP(ctx, a, c)
	if err != nil {
		return feed.Result{}, err
	}
	defer b.close()
	if c.Config.Choose {
		return b.choose(ctx, a, c)
	}

	src := imapSource(c)
	if st.Source != src || st.Validity != b.data.UIDValidity {
		fresh := &imapState{progress: started(c, src), Validity: b.data.UIDValidity}
		if st.Source == src {
			fresh.Recheck, fresh.Since = true, st.Since
			fresh.Skipped, fresh.SkippedAt = st.Skipped, st.SkippedAt
			a.Log.Warn("the server has renumbered a mailbox", "channel", c.ID)
		}
		if fresh.Baseline, err = b.highest(); err != nil {
			return feed.Result{}, err
		}
		st = fresh
	}
	if st.reachBack(c) {
		st.Last = 0
	}
	t := newTaker(a, c, &st.progress, st)

	uids, err := b.news(st)
	if err != nil {
		return feed.Result{}, err
	}
	todo := waiting(st.Tries)
	more := len(uids) > batch
	if more {
		uids = uids[:batch]
	}
	full := st.full()
	if full {
		uids, more = nil, false
	}
	// The old failures last, so that a mail that always fails holds up nobody.
	for i, uid := range append(uids, todo...) {
		if i < len(uids) {
			st.Last = uint32(uid)
		}
		if err := b.take(ctx, t, st, uid); err != nil {
			return feed.Result{}, err
		}
	}
	if err := t.settle(ctx); err != nil {
		return feed.Result{}, err
	}
	if !more && !full {
		st.Last = max(st.Last, st.Baseline)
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
	res := st.result(more)
	if note != "" {
		res.Note = note
	}
	return res, nil
}

// highest returns the highest UID there is.
func (b *imapBox) highest() (uint32, error) {
	if b.data.UIDNext > 0 {
		return uint32(b.data.UIDNext) - 1, nil
	}
	if b.data.NumMessages == 0 {
		return 0, nil
	}
	all, err := b.search(1, 0, time.Time{}) // a very old server that does not say
	if err != nil || len(all) == 0 {
		return 0, err
	}
	return uint32(slices.Max(all)), nil
}

// news lists the mails to fetch, in order: from before the start only the
// recent ones, then all.
func (b *imapBox) news(st *imapState) ([]imap.UID, error) {
	var uids []imap.UID
	if st.Last < st.Baseline {
		old, err := b.search(st.Last+1, st.Baseline, st.Since)
		if err != nil {
			return nil, err
		}
		uids = old
	}
	recent, err := b.search(max(st.Last, st.Baseline)+1, 0, time.Time{})
	if err != nil {
		return nil, err
	}
	uids = append(uids, recent...)
	slices.Sort(uids)
	return slices.Compact(uids), nil
}

// search returns UIDs from first to last; last 0 is open. "n:*" always finds the
// last mail, even below n, hence the filter.
func (b *imapBox) search(first, last uint32, since time.Time) ([]imap.UID, error) {
	var set imap.UIDSet
	set.AddRange(imap.UID(first), imap.UID(last))
	data, err := b.UIDSearch(&imap.SearchCriteria{UID: []imap.UIDSet{set}, Since: since}, nil).Wait()
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(data.AllUIDs(), func(u imap.UID) bool {
		return uint32(u) < first || last != 0 && uint32(u) > last
	}), nil
}

func (b *imapBox) take(ctx context.Context, t *taker, st *imapState, uid imap.UID) error {
	list, err := b.Fetch(imap.UIDSetNum(uid), &imap.FetchOptions{UID: true, RFC822Size: true}).Collect()
	if err != nil {
		return err
	}
	id := strconv.FormatUint(uint64(uid), 10)
	if len(list) == 0 { // moved or deleted meanwhile
		delete(st.Tries, id)
		return nil
	}
	return b.hand(ctx, t, uid, letter{id: id, key: imapKey(st.Source, st.Validity, uid), size: list[0].RFC822Size, recheck: st.Recheck && uint32(uid) <= st.Baseline})
}

func imapKey(source string, validity uint32, uid imap.UID) string {
	return fmt.Sprintf("imap:%s:%d:%d", source, validity, uid)
}

// hand fetches a mail for the taker.
func (b *imapBox) hand(ctx context.Context, t *taker, uid imap.UID, l letter) error {
	var cmd *imapclient.FetchCommand
	l.open = func() (io.Reader, int64, error) {
		cmd = b.Fetch(imap.UIDSetNum(uid), &imap.FetchOptions{UID: true, BodySection: []*imap.FetchItemBodySection{{Peek: true}}})
		for msg := cmd.Next(); msg != nil; msg = cmd.Next() {
			for item := msg.Next(); item != nil; item = msg.Next() {
				if body, ok := item.(imapclient.FetchItemDataBodySection); ok && body.Literal != nil {
					return body.Literal, body.Literal.Size(), nil
				}
			}
		}
		return nil, 0, errors.New("the server does not hand out the mail")
	}
	err := t.take(ctx, l)
	if cmd == nil {
		return err
	}
	cerr := cmd.Close()
	var no *imap.Error
	if err == nil && cerr != nil && !errors.As(cerr, &no) {
		return cerr
	}
	return err
}

// mark sets the keyword or moves mails that are stored. The library would
// replace a missing MOVE by copying and deleting, and may delete others' mails
// that way, so without MOVE the mail stays and gets the keyword.
func (b *imapBox) mark(_ context.Context, c feed.Channel, st *progress) (note string, err error) {
	if len(st.Mark) == 0 {
		return "", nil
	}
	set := imap.UIDSet{}
	for _, id := range st.Mark {
		if n, err := strconv.ParseUint(id, 10, 32); err == nil {
			set.AddNum(imap.UID(n))
		}
	}
	var no *imap.Error
	if c.Config.MoveTo != "" && b.Caps().Has(imap.CapMove) {
		_, err = b.Move(set, c.Config.MoveTo).Wait()
		if errors.As(err, &no) {
			note = fmt.Sprintf("Fetched mails could not be moved to “%s”. Does the folder exist?", c.Config.MoveTo)
			// They are tried again, but not without end.
			st.Mark = st.Mark[max(0, len(st.Mark)-maxWaiting):]
			return note, nil
		}
	} else if b.canMark(c.Config.Keyword) {
		err = b.Store(set, &imap.StoreFlags{Op: imap.StoreFlagsAdd, Silent: true, Flags: []imap.Flag{imap.Flag(c.Config.Keyword)}}, nil).Close()
		if errors.As(err, &no) {
			err = nil // only for people to see; mail_seen decides
		}
	}
	if err == nil {
		st.Mark = nil
	}
	return "", err
}

func (b *imapBox) canMark(keyword string) bool {
	return keyword != "" && !b.data.ReadOnly && slices.ContainsFunc(b.data.PermanentFlags, func(f imap.Flag) bool {
		return f == imap.FlagWildcard || strings.EqualFold(string(f), keyword)
	})
}

// waiting returns the UIDs to try again, in order.
func waiting(tries map[string]int) (uids []imap.UID) {
	for id := range tries {
		if n, err := strconv.ParseUint(id, 10, 32); err == nil {
			uids = append(uids, imap.UID(n))
		}
	}
	slices.Sort(uids)
	return uids
}

func checkIMAP(ctx context.Context, a *app.App, c feed.Channel) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	b, err := openIMAP(ctx, a, c)
	if err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return "", err
	}
	defer b.close()
	detail := fmt.Sprintf("Signed in. The folder “%s” has %d mails.", c.Config.Folder, b.data.NumMessages)
	switch {
	case c.Config.MoveTo != "" && !b.Caps().Has(imap.CapMove):
		return "", feed.Problem("This server cannot move mails safely. Leave the folder for fetched mails empty.")
	case c.Config.MoveTo != "":
		if _, err := b.Status(c.Config.MoveTo, &imap.StatusOptions{NumMessages: true}).Wait(); err != nil {
			return "", feed.Problemf("The folder “%s” for fetched mails does not exist.", c.Config.MoveTo)
		}
	case c.Config.Keyword != "" && !b.canMark(c.Config.Keyword):
		detail += " The server stores no keywords, so fetched mails are not marked there."
	}
	return detail, nil
}
