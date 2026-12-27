package deadlines

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/db"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/tenancy"
)

const (
	feedPast    = 90 // days that open deadlines stay in the calendar
	maxLine     = 75 // octets, RFC 5545 section 3.1
	icsDate     = "20060102"
	icsDateTime = "20060102T150405Z"
)

type words struct {
	calendar, due, cancelBy, warranty, reminder string
	decimal                                     string
}

var wording = map[string]words{
	"de": {"Fristen (aktenfuchs)", "Fällig", "Kündigen bis", "Garantie endet", "Erinnerung", ","},
	"en": {"Deadlines (aktenfuchs)", "Due", "Cancel by", "Warranty ends", "Reminder", "."},
}

func tokenHash(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

func sealContext(user model.ID) string { return "calendar:" + string(user) }

func (s *Service) answerToken(w http.ResponseWriter, token string, off bool) error {
	return httpx.JSON(w, http.StatusOK, map[string]any{"url": s.config.BaseURL + "/calendar/" + token + ".ics", "off": off})
}

func (s *Service) showToken(w http.ResponseWriter, r *http.Request) error {
	actor, _ := tenancy.For(r.Context())
	var secret []byte
	var off bool
	err := s.db.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select secret, off from calendar_tokens where user_id = app_user()`).Scan(&secret, &off)
	})
	if err != nil {
		return err
	}
	token, err := s.config.Open(sealContext(actor.UserID), secret)
	if err != nil {
		return httpx.ErrNotFound // the key of the server has changed; a new address helps
	}
	return s.answerToken(w, string(token), off)
}

// wakeToken switches the address on again that a restore has switched off.
func (s *Service) wakeToken(w http.ResponseWriter, r *http.Request) error {
	if err := s.db.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update calendar_tokens set off = false where user_id = app_user()`)
		if err == nil && tag.RowsAffected() == 0 {
			err = httpx.ErrNotFound
		}
		return err
	}); err != nil {
		return err
	}
	return s.showToken(w, r)
}

// renewToken makes a new address. The old one stops working at once.
func (s *Service) renewToken(w http.ResponseWriter, r *http.Request) error {
	actor, _ := tenancy.For(r.Context())
	var b [32]byte
	_, _ = rand.Read(b[:]) // never fails
	token := base64.RawURLEncoding.EncodeToString(b[:])
	secret, err := s.config.Seal(sealContext(actor.UserID), []byte(token))
	if err != nil {
		return err
	}
	err = s.db.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into calendar_tokens (user_id, token_hash, secret) values (app_user(), $1, $2)
			on conflict (user_id) do update set token_hash = excluded.token_hash, secret = excluded.secret, off = false, created_at = now()`, tokenHash(token), secret)
		return err
	})
	if err != nil {
		return err
	}
	return s.answerToken(w, token, false)
}

// feed answers with what the owner of the token may see right now.
func (s *Service) feed(w http.ResponseWriter, r *http.Request) error {
	token, ok := strings.CutSuffix(r.PathValue("token"), ".ics")
	if !ok || token == "" {
		return httpx.ErrNotFound
	}
	var user model.ID
	var locale string
	err := s.db.System(r.Context(), db.Auth, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select u.id, u.locale from calendar_tokens t join users u on u.id = t.user_id where t.token_hash = $1 and not t.off`, tokenHash(token)).
			Scan(&user, &locale)
	})
	if err != nil {
		return err
	}
	actor, err := s.db.Actor(r.Context(), user)
	if err != nil {
		return err
	}
	var list []event
	err = s.db.Tx(tenancy.With(r.Context(), actor), func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, "select "+columns+", l.created_at"+visible+" and l.done_at is null and l.date >= $1::date - $2::int order by l.date, l.id",
			string(s.today()), feedPast)
		if err != nil {
			return err
		}
		list, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (e event, err error) {
			d := &e.Deadline
			err = row.Scan(&d.ID, &d.DocumentID, &d.DocumentTitle, &d.TenantID, &d.Kind, &d.Date, &d.Amount, &d.Currency, &d.Done, &d.Note, &e.created)
			return e, err
		})
		return err
	})
	if err != nil {
		return err
	}
	h := w.Header()
	h.Set("Content-Type", "text/calendar; charset=utf-8")
	h.Set("Content-Disposition", `inline; filename="aktenfuchs.ics"`)
	h.Set("Cache-Control", "private, no-cache")
	h.Set("X-Robots-Tag", "noindex")
	_, _ = w.Write(calendar(list, locale, s.config.BaseURL)) // if it fails, the client is gone
	return nil
}

type event struct {
	model.Deadline
	created time.Time
}

// calendar writes RFC 5545. The UID of a derived deadline is made of document
// and kind, so that it stays the same when the deadline goes and comes back.
func calendar(list []event, locale, baseURL string) []byte {
	l, ok := wording[locale]
	if !ok {
		l = wording["en"]
	}
	label := map[model.DeadlineKind]string{model.DeadlineDue: l.due, model.DeadlineCancelBy: l.cancelBy, model.DeadlineWarranty: l.warranty, model.DeadlineReminder: l.reminder}
	var b []byte
	line := func(name, value string) { b = fold(b, name+":"+value) }
	line("BEGIN", "VCALENDAR")
	line("VERSION", "2.0")
	line("PRODID", "-//aktenfuchs//deadlines//EN")
	line("CALSCALE", "GREGORIAN")
	line("X-WR-CALNAME", escape(l.calendar))
	line("REFRESH-INTERVAL;VALUE=DURATION", "PT6H")
	line("X-PUBLISHED-TTL", "PT6H")
	for _, e := range list {
		uid := string(e.ID)
		if e.Kind != model.DeadlineReminder {
			uid = string(e.DocumentID) + "-" + string(e.Kind)
		}
		summary := label[e.Kind] + ": " + e.DocumentTitle
		if e.Amount != "" {
			summary += " (" + strings.Replace(e.Amount, ".", l.decimal, 1) + " " + e.Currency + ")"
		}
		link := baseURL + "/documents/" + string(e.DocumentID)
		text := link
		if e.Note != "" {
			text = e.Note + "\n" + link
		}
		day := e.Date.Time()
		line("BEGIN", "VEVENT")
		line("UID", uid+"@aktenfuchs")
		line("DTSTAMP", e.created.UTC().Format(icsDateTime))
		line("DTSTART;VALUE=DATE", day.Format(icsDate))
		line("DTEND;VALUE=DATE", day.AddDate(0, 0, 1).Format(icsDate))
		line("SUMMARY", escape(summary))
		line("DESCRIPTION", escape(text))
		line("URL", link)
		line("TRANSP", "TRANSPARENT")
		line("END", "VEVENT")
	}
	line("END", "VCALENDAR")
	return b
}

// escape writes a TEXT value. Control characters are not allowed in one.
func escape(s string) string {
	s = strings.ReplaceAll(strings.ReplaceAll(strings.ToValidUTF8(s, "\uFFFD"), "\r\n", "\n"), "\r", "\n")
	s = strings.Map(func(r rune) rune {
		if (r < ' ' && r != '\n' && r != '\t') || r == 0x7f {
			return -1
		}
		return r
	}, s)
	return strings.NewReplacer(`\`, `\\`, ";", `\;`, ",", `\,`, "\n", `\n`).Replace(s)
}

// fold appends a content line, broken after at most 75 octets but never inside
// a character.
func fold(b []byte, line string) []byte {
	room := maxLine
	for len(line) > room {
		cut := room
		for !utf8.RuneStart(line[cut]) {
			cut--
		}
		b = append(append(b, line[:cut]...), "\r\n "...)
		line, room = line[cut:], maxLine-1 // the space counts
	}
	return append(append(b, line...), "\r\n"...)
}
