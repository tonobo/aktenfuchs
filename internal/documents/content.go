package documents

import (
	"context"
	"errors"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/blob"
	"aktenfuchs/internal/documents/text"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
)

const (
	// renderedCSP is part of the contract. What we render comes from mails and
	// invoices of strangers.
	renderedCSP = "sandbox; default-src 'none'; style-src 'unsafe-inline'; img-src data:"
	// fileCSP is for the files themselves. "sandbox" would keep Chrome from
	// showing a PDF.
	fileCSP = "default-src 'none'; style-src 'unsafe-inline'; img-src 'self' data:; frame-ancestors 'self'"

	octetStream = "application/octet-stream"

	// kindFile is the file that people want to have: the original, or the copy
	// without its password or without the pages that were taken out.
	kindFile model.FileRole = "file"
)

// inline are the types a browser may show, with the type we send. Everything
// else is only for saving, above all HTML, SVG and XML, which can hold scripts.
var inline = map[string]string{
	"application/pdf": "application/pdf",
	"image/jpeg":      "image/jpeg",
	"image/png":       "image/png",
	"image/gif":       "image/gif",
	"image/webp":      "image/webp",
	"image/avif":      "image/avif",
	"image/heic":      "image/heic",
	"image/tiff":      "image/tiff",
	"image/bmp":       "image/bmp",
	"text/plain":      "text/plain; charset=utf-8",
}

// extensions of what we make ourselves and of originals without a name.
var extensions = map[string]string{
	"application/pdf": ".pdf", "image/jpeg": ".jpg", "image/png": ".png", "image/gif": ".gif", "image/webp": ".webp",
	"image/tiff": ".tif", "image/heic": ".heic", "text/plain": ".txt", "text/html": ".html", "message/rfc822": ".eml",
	"application/xml": ".xml", "text/xml": ".xml",
}

func (m *module) content(w http.ResponseWriter, r *http.Request) error {
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return err
	}
	role := model.FileRole(r.PathValue("kind"))
	switch role {
	case kindFile, model.FileOriginal, model.FileArchive, model.FileRendered, model.FileThumbnail:
	default:
		return httpx.ErrNotFound
	}
	version := 0 // the newest
	if v := r.URL.Query().Get("v"); v != "" {
		if version, err = strconv.Atoi(v); err != nil || version < 1 || version > 1<<30 {
			return httpx.ErrNotFound
		}
	}

	var tenant model.ID
	var sha, title, filename, kind string
	if err := m.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if role == kindFile {
			// Without a protection noted, as for everything but PDF, the original is what people want.
			if err := tx.QueryRow(ctx, `select case when not exists (select 1 from document_files where document_id = $1 and role = 'original' and coalesce(protection, 'none') not in ('password', 'restricted'))
				and exists (select 1 from document_files where document_id = $1 and role = 'archive') then 'archive' else 'original' end`, id).Scan(&role); err != nil {
				return err
			}
		}
		return tx.QueryRow(ctx, `select f.tenant_id, f.sha256, f.mime, f.filename, d.title from document_files f join documents d on d.id = f.document_id
			where f.document_id = $1 and f.role = $2 and ($3::int = 0 or f.version = $3::int) order by f.version desc limit 1`,
			id, string(role), version).Scan(&tenant, &sha, &kind, &filename, &title)
	}); err != nil {
		return err
	}
	file, err := m.app.Blobs.Open(r.Context(), tenant, sha)
	if errors.Is(err, blob.ErrNotFound) {
		return httpx.ErrNotFound // deleted or no longer shared since a moment ago
	}
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()

	if base, _, err := mime.ParseMediaType(kind); err == nil {
		kind = base
	}
	csp, disposition := fileCSP, "inline"
	sent, show := inline[kind]
	if role == model.FileRendered && kind == "text/html" {
		sent, show, csp = "text/html; charset=utf-8", true, renderedCSP
	}
	if !show {
		sent = octetStream
	}
	if !show || r.URL.Query().Get("download") == "1" {
		disposition = "attachment"
	}
	h := w.Header()
	h.Set("Content-Type", sent)
	h.Set("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": downloadName(role, filename, title, kind)}))
	h.Set("Content-Security-Policy", csp)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("ETag", `"`+sha+`"`)
	// Ask every time, so that a share that has ended ends at once.
	h.Set("Cache-Control", "private, no-cache")
	http.ServeContent(w, r, "", time.Time{}, file)
	return nil
}

// downloadName is the original's own name; other versions are named after the
// title.
func downloadName(role model.FileRole, filename, title, kind string) string {
	name := path.Base(strings.ReplaceAll(filename, `\`, "/"))
	if role != model.FileOriginal || filename == "" {
		name = title
		if name == "" {
			name = "document"
		}
		name = strings.NewReplacer("/", "-", `\`, "-").Replace(name)
		if ext := extensions[kind]; !strings.EqualFold(path.Ext(name), ext) {
			name += ext
		}
	}
	name = strings.Map(func(r rune) rune {
		if strings.ContainsRune(`<>:"|?*`, r) { // not allowed on Windows
			return '_'
		}
		return r
	}, text.Line(name))
	if name = strings.TrimLeft(name, ". "); name == "" {
		name = "document"
	}
	return name
}
