package mail

import (
	"bufio"
	"io"
	"mime"
	"net/mail"
	"strings"

	"github.com/emersion/go-message/charset"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/channels/feed"
	"aktenfuchs/internal/model"
)

const (
	mimeMessage   = "message/rfc822"
	maxHeader     = 1 << 20
	maxNameLength = 100
	mailOverhead  = 1 << 20
)

var words = &mime.WordDecoder{CharsetReader: charset.Reader}

// maxMessage is the size of a mail whose attachment has the largest size
// allowed: base64 with line breaks needs 78 bytes for 57.
func maxMessage(a *app.App) int64 { return a.Config.MaxUpload/57*78 + mailOverhead }

// describe reads who sent a mail and what it is about, and rewinds it. A broken
// header leaves things out but is no error.
func describe(kind model.SourceKind, f *feed.Spooled) (model.Source, error) {
	src := model.Source{Kind: kind}
	if m, err := mail.ReadMessage(bufio.NewReader(io.LimitReader(f, maxHeader))); err == nil {
		src.Subject = decode(m.Header.Get("Subject"))
		src.MessageID = feed.Clean(strings.Trim(strings.TrimSpace(m.Header.Get("Message-Id")), "<>"))
		from := m.Header.Get("From")
		if a, err := (&mail.AddressParser{WordDecoder: words}).ParseList(from); err == nil {
			src.From = feed.Clean(a[0].Address)
		} else {
			src.From = decode(from)
		}
	}
	_, err := f.Seek(0, io.SeekStart)
	return src, err
}

func decode(s string) string {
	if d, err := words.DecodeHeader(s); err == nil {
		s = d
	}
	return strings.TrimSpace(feed.Clean(s))
}

// fileName turns a subject into a name.
func fileName(subject string) string {
	s := strings.Map(func(r rune) rune {
		if strings.ContainsRune(`/\:*?"<>|`, r) {
			return ' '
		}
		return r
	}, subject)
	if r := []rune(s); len(r) > maxNameLength {
		s = string(r[:maxNameLength])
	}
	s = strings.Trim(strings.Join(strings.Fields(s), " "), ". ")
	if s == "" {
		s = "Mail"
	}
	return s + ".eml"
}
