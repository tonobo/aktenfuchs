package mail

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/emersion/go-imap/v2"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/channels/feed"
)

var (
	// ErrGone means that the mail is not in the folder any more.
	ErrGone = errors.New("the mail is not there any more")
	// ErrTooLarge means that it is larger than what aktenfuchs takes.
	ErrTooLarge = errors.New("the mail is too large")
)

// Read returns a listed mail as it is in the mailbox. It marks nothing there.
func Read(ctx context.Context, a *app.App, c feed.Channel, key string, uid int64) (raw []byte, err error) {
	err = visit(ctx, a, c, func(b *imapBox) error {
		if err := b.open(c.Config.Folder, true); err != nil {
			return err
		}
		// The server may have numbered its mails anew.
		if uid <= 0 || uid > 1<<32-1 || !strings.HasSuffix(key, fmt.Sprintf(":%d:%d", b.data.UIDValidity, uid)) {
			return ErrGone
		}
		one := imap.UIDSetNum(imap.UID(uid))
		list, err := b.Fetch(one, &imap.FetchOptions{UID: true, RFC822Size: true}).Collect()
		if err != nil {
			return err
		}
		if len(list) == 0 {
			return ErrGone
		}
		if list[0].RFC822Size > maxMessage(a) {
			return ErrTooLarge
		}
		if list, err = b.Fetch(one, &imap.FetchOptions{UID: true, BodySection: []*imap.FetchItemBodySection{{Peek: true}}}).Collect(); err != nil {
			return err
		}
		if len(list) == 0 || len(list[0].BodySection) == 0 {
			return ErrGone
		}
		raw = list[0].BodySection[0].Bytes
		return nil
	}, func(ctx context.Context, j *jmapClient) (err error) {
		if j.folder, err = j.mailbox(ctx, c.Config.Folder); err != nil {
			return err
		}
		id := idOf(key)
		if key != jmapKey(j.source(), id) {
			return ErrGone
		}
		mails, err := j.emails(ctx, []string{id})
		if err != nil {
			return err
		}
		if len(mails) == 0 {
			return ErrGone
		}
		resp, err := j.download(ctx, mails[0])
		if err != nil {
			return err
		}
		defer func() { _ = resp.Body.Close() }()
		if raw, err = io.ReadAll(io.LimitReader(resp.Body, maxMessage(a)+1)); err == nil && int64(len(raw)) > maxMessage(a) {
			raw, err = nil, ErrTooLarge
		}
		return err
	})
	return raw, err
}
