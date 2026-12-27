package mail

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/channels/feed"
	"aktenfuchs/internal/metrics"
	"aktenfuchs/internal/model"
)

const (
	batch       = 100  // mails per poll, then others get their turn
	maxTries    = 10   // for a mail that fails while others work
	maxCrashes  = 2    // for a mail during which the program ended
	maxWaiting  = 1000 // mails kept for another try
	noteSkipped = 24 * time.Hour
	maxPoll     = 30 * time.Minute // a server that falls silent holds up the other mailboxes no longer
)

// progress is the part of the state both protocols share.
type progress struct {
	Source string    `json:"source"`         // hash of server, user and folder
	Since  time.Time `json:"since"`          // older mails that are there at the start stay out
	Days   *int      `json:"days,omitempty"` // the setting that Since is from
	// Tries counts failures by mail. These are tried again although the cursor
	// has passed them.
	Tries map[string]int `json:"tries,omitempty"`
	// Mark lists mails that are stored but still need their keyword or move.
	Mark []string `json:"mark,omitempty"`
	// Begun is the mail that is being stored. Found at the start of a poll, the
	// program has ended during it, and Crashes counts that by mail.
	Begun     string         `json:"begun,omitempty"`
	Crashes   map[string]int `json:"crashes,omitempty"`
	Skipped   int            `json:"skipped,omitempty"` // given up, still in the mailbox
	SkippedAt time.Time      `json:"skippedAt,omitzero"`
}

// fetch polls a mailbox. Order per mail: store it, remember it together with
// the cursor, then mark it in the mailbox. So a crash at any point repeats a
// step but loses nothing. Mails are never deleted.
func fetch(ctx context.Context, a *app.App, c feed.Channel) (feed.Result, error) {
	ctx, cancel := context.WithTimeout(ctx, maxPoll)
	defer cancel()
	if c.Kind == model.ChannelIMAP {
		return fetchIMAP(ctx, a, c)
	}
	return fetchJMAP(ctx, a, c)
}

// source tells mailboxes apart: numbers of one mean nothing in another.
func source(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		_, _ = fmt.Fprintf(h, "%d:%s", len(p), p)
	}
	return hex.EncodeToString(h.Sum(nil)[:8])
}

// started returns the state for a mailbox seen for the first time.
func started(c feed.Channel, source string) progress {
	return progress{Source: source, Since: startOf(c), Days: c.Config.SinceDays}
}

func startOf(c feed.Channel) (since time.Time) {
	if days := *c.Config.SinceDays; days > 0 {
		since = time.Now().UTC().AddDate(0, 0, -days).Truncate(24 * time.Hour)
	}
	return since
}

// reachBack takes over a change of how far back the first fetch goes, and
// reports whether older mails are wanted now than before.
func (p *progress) reachBack(c feed.Channel) bool {
	if p.Days == nil { // from before this was kept
		p.Days = c.Config.SinceDays
	}
	if *p.Days == *c.Config.SinceDays {
		return false
	}
	since, before := startOf(c), p.Since
	p.Days = c.Config.SinceDays
	if before.IsZero() || !since.IsZero() && !since.Before(before) {
		return false
	}
	p.Since = since
	return true
}

func readState(c feed.Channel, into any) error {
	if err := json.Unmarshal(c.State, into); err != nil {
		return fmt.Errorf("state of channel: %w", err)
	}
	return nil
}

func (p *progress) result(more bool) feed.Result {
	r := feed.Result{More: more}
	if p.Skipped > 0 && time.Since(p.SkippedAt) < noteSkipped {
		r.Note = fmt.Sprintf("Mails that could not be taken in: %d. They are still in the mailbox.", p.Skipped)
	}
	return r
}

func (p *progress) skip(now time.Time) {
	if now.Sub(p.SkippedAt) > noteSkipped {
		p.Skipped = 0
	}
	p.Skipped++
	p.SkippedAt = now
}

// full reports that so many mails wait for another try that no new ones are
// fetched until some of them work.
func (p *progress) full() bool { return len(p.Tries) >= maxWaiting }

// letter is a mail to be stored.
type letter struct {
	id      string // at the server, short
	key     string // in mail_seen
	recheck bool   // its id is new, but the mail may be known
	size    int64  // from the server, a hint
	// open returns the content and its exact length, or -1.
	open func() (io.Reader, int64, error)
	got  feed.Got  // set by the taker
	from time.Time // when it began to hand the mail over
}

// taker stores letters and keeps the state.
type taker struct {
	app   *app.App
	c     feed.Channel
	p     *progress
	state any   // contains p, stored after each letter
	first error // of the mails that failed; the others went on

	doubt  []doubtful // could not be listed, and no other mail since then could
	failed []letter   // in this poll, because of the mail or of us
	stored bool       // something was stored in this poll

	// closed is told what became of a mail, in the transaction that remembers it.
	// Empty code: it is taken.
	closed func(ctx context.Context, tx pgx.Tx, l letter, code string) error
}

// settle ends a poll. A failure counts against a mail only if another one could
// be stored: when nothing works, the fault is ours, and no mail is given up for
// that.
func (t *taker) settle(ctx context.Context) error {
	if !t.stored || len(t.failed) == 0 {
		return nil
	}
	for _, l := range t.failed {
		if t.p.Tries[l.id]++; t.p.Tries[l.id] < maxTries {
			continue
		}
		delete(t.p.Tries, l.id)
		t.p.skip(time.Now().UTC())
		if err := t.finish(ctx, l, "", "failed"); err != nil {
			return err
		}
	}
	t.failed = nil
	return t.save(ctx)
}

// begin notes the mail that is worked on.
func (t *taker) begin(ctx context.Context, id string) error {
	t.p.Begun = id
	// The cursor may be past it already, so without this it would be lost.
	if _, known := t.p.Tries[id]; !known {
		if t.p.Tries == nil {
			t.p.Tries = map[string]int{}
		}
		t.p.Tries[id] = 0
	}
	return t.save(ctx)
}

// newTaker looks whether the last poll ended in the middle of a mail.
func newTaker(a *app.App, c feed.Channel, p *progress, state any) *taker {
	if p.Begun != "" {
		if p.Crashes == nil {
			p.Crashes = map[string]int{}
		}
		p.Crashes[p.Begun]++
		p.Begun = ""
	}
	return &taker{app: a, c: c, p: p, state: state}
}

// take stores one mail. An error ends the whole poll; a problem with this mail
// alone is noted and tried again later.
func (t *taker) take(ctx context.Context, l letter) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	seen, err := t.c.Seen(ctx, t.app, l.key, 0)
	if err != nil {
		return err
	}
	count := func(result string) { t.app.Metrics.Mails.WithLabelValues(string(t.c.Kind), result).Inc() }
	if seen {
		count("known")
		delete(t.p.Tries, l.id)
		return t.finish(ctx, l, "", "")
	}
	var messageID string
	// For example because its content takes all memory.
	if t.p.Crashes[l.id] >= maxCrashes {
		err = feed.Refused{Code: "deadly"}
	} else {
		if err := t.begin(ctx, l.id); err != nil {
			return err
		}
		messageID, err = t.store(ctx, &l)
		t.p.Begun = ""
	}
	delete(t.p.Crashes, l.id)
	var refused feed.Refused
	var broken *transportError
	switch {
	case errors.Is(err, app.ErrUnavailable), err != nil && errors.Is(ctx.Err(), context.Canceled):
		return errors.Join(t.save(ctx), err) // not the fault of the mail
	case errors.As(err, &refused):
		count(metrics.Refused)
		t.app.Log.Warn("mail not accepted", "channel", t.c.ID, "code", refused.Code)
	case err != nil:
		count(metrics.Failed)
		t.app.Log.Error("store mail", "channel", t.c.ID, "err", err)
		if t.first == nil {
			t.first = err
		}
		if errors.As(err, &broken) { // the connection is gone
			return errors.Join(t.save(ctx), err)
		}
		t.failed = append(t.failed, l)
		return t.save(ctx)
	default:
		count("taken")
		t.stored = true
		delete(t.p.Tries, l.id)
		t.p.Mark = append(t.p.Mark, l.id)
		return t.finish(ctx, l, messageID, "")
	}
	delete(t.p.Tries, l.id)
	t.p.skip(time.Now().UTC())
	return t.finish(ctx, l, messageID, refused.Code)
}

func (t *taker) store(ctx context.Context, l *letter) (messageID string, err error) {
	limit := maxMessage(t.app)
	if l.size > limit {
		return "", feed.Refused{Code: "too_large"}
	}
	r, size, err := l.open()
	if err != nil {
		return "", err
	}
	f, err := feed.Spool(t.app, r, limit)
	if errors.Is(err, feed.ErrTooLarge) {
		return "", feed.Refused{Code: "too_large"}
	}
	if err != nil {
		return "", &transportError{err}
	}
	defer func() { _ = f.Close() }()
	if size >= 0 && f.Size != size {
		return "", &transportError{io.ErrUnexpectedEOF}
	}
	src, err := describe(model.SourceMail, f)
	if err != nil {
		return "", err
	}
	messageID = src.MessageID
	if messageID == "" {
		messageID = "sha256:" + f.SHA256
	}
	if l.recheck {
		if seen, err := t.c.SeenMessage(ctx, t.app, messageID); err != nil || seen {
			return messageID, err
		}
	}
	if t.closed != nil {
		src.MailKey = l.key
	}
	l.from = time.Now()
	l.got, err = t.c.Take(ctx, t.app, src, fileName(src.Subject), mimeMessage, f)
	return messageID, err
}

// save stores the state.
func (t *taker) save(ctx context.Context) error {
	return t.keep(ctx, func(context.Context, pgx.Tx) error { return nil })
}

// finish stores the state and remembers the mail, so that it does not come again.
func (t *taker) finish(ctx context.Context, l letter, messageID, code string) error {
	return t.keep(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := t.c.MarkSeen(ctx, tx, l.key, messageID); err != nil || t.closed == nil {
			return err
		}
		return t.closed(ctx, tx, l, code)
	})
}

func (t *taker) keep(ctx context.Context, also func(ctx context.Context, tx pgx.Tx) error) error {
	// A mail that is stored must also be remembered when the process stops.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), lookupTimeout)
	defer cancel()
	return t.app.DB.Tx(t.c.Acting(ctx), func(ctx context.Context, tx pgx.Tx) error {
		// The channel first, as everybody else locks them. It fails when the mailbox
		// belongs to nobody or somebody else by now.
		if err := t.c.SaveState(ctx, tx, t.state); err != nil {
			return err
		}
		return also(ctx, tx)
	})
}

// transportError is a problem of the connection, not of a mail.
type transportError struct{ err error }

func (e *transportError) Error() string { return e.err.Error() }
func (e *transportError) Unwrap() error { return e.err }
