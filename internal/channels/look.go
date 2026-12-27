package channels

import (
	"context"
	"errors"
	"mime"
	"net/http"
	"strconv"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/channels/feed"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/ingest"
	"aktenfuchs/internal/mail"
)

// What a browser shows without running anything of it. The type is read from the
// content: a stranger chose the name and the type in the mail.
var shownInMail = map[string]string{"application/pdf": "pdf", "image/jpeg": "image", "image/png": "image", "image/gif": "image", "image/webp": "image"}

type lookedFile struct {
	Name string `json:"name"`
	Size int    `json:"size"`
	Show string `json:"show"` // pdf, image or empty: only to download
}

// look fetches a listed mail from the mailbox, for the person whose list it is.
// Nothing of it is stored.
func (m *module) look(r *http.Request) (l ingest.MailLook, err error) {
	var c feed.Channel
	var uid int64
	key := r.URL.Query().Get("key")
	if err := m.choosing(r, func(ctx context.Context, tx pgx.Tx, of feed.Channel) error {
		c = of
		return tx.QueryRow(ctx, `select uid from mailbox_mails where channel_id = $1 and mail_key = $2 and not away`, c.ID, key).Scan(&uid)
	}); err != nil {
		return l, err
	}
	if err := limit(r, m.looks); err != nil { // after the rights, so that it tells nothing about the lists of others
		return l, err
	}
	raw, err := mail.Read(r.Context(), m.app, c, key, uid)
	switch {
	case errors.Is(err, mail.ErrGone):
		return l, httpx.ErrNotFound
	case errors.Is(err, mail.ErrTooLarge):
		return l, httpx.ErrTooLarge
	case err != nil:
		return l, m.refused(r, err)
	}
	return ingest.LookAt(raw), nil
}

func (m *module) chooseLook(w http.ResponseWriter, r *http.Request) error {
	l, err := m.look(r)
	if err != nil {
		return err
	}
	out := struct {
		From  string       `json:"from"`
		To    string       `json:"to"`
		Text  string       `json:"text"`
		Files []lookedFile `json:"files"`
	}{l.From, l.To, l.Text, []lookedFile{}}
	for _, f := range l.Files {
		out.Files = append(out.Files, lookedFile{f.Name, len(f.Data), shownInMail[http.DetectContentType(f.Data)]})
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return httpx.JSON(w, http.StatusOK, out)
}

func (m *module) chooseLookFile(w http.ResponseWriter, r *http.Request) error {
	n, err := strconv.Atoi(r.PathValue("n"))
	if err != nil || n < 0 {
		return httpx.ErrNotFound
	}
	l, err := m.look(r)
	if err != nil {
		return err
	}
	if n >= len(l.Files) {
		return httpx.ErrNotFound
	}
	f := l.Files[n]
	kind, disposition := http.DetectContentType(f.Data), "inline"
	if shownInMail[kind] == "" {
		kind, disposition = "application/octet-stream", "attachment"
	}
	h := w.Header()
	h.Set("Content-Type", kind)
	h.Set("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": f.Name}))
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'self'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Cache-Control", "private, no-store")
	h.Set("Content-Length", strconv.Itoa(len(f.Data)))
	_, err = w.Write(f.Data) // in one piece: each request asks the mail server for the whole mail
	return err
}
