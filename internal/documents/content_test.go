package documents_test

import (
	"bytes"
	"context"
	"io"
	"mime"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/blob"
	"aktenfuchs/internal/model"
)

// attach stores a file of a document and returns its hash.
func attach(s *apptest.Server, tenant, doc model.ID, role, kind, filename, content string) string {
	var ref blob.Ref
	if err := s.App.DB.Tx(s.AsTenant(tenant), func(ctx context.Context, tx pgx.Tx) (err error) {
		if ref, err = s.App.Blobs.Put(ctx, tx, tenant, strings.NewReader(content)); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `insert into document_files (tenant_id, document_id, role, version, sha256, mime, size, filename)
			select $1::uuid, $2::uuid, $3::text, count(*) + 1, $4, $5, $6, $7 from document_files where document_id = $2::uuid and role = $3::text`,
			tenant, doc, role, ref.SHA256, kind, ref.Size, filename)
		return err
	}); err != nil {
		panic(err)
	}
	return ref.SHA256
}

func fetch(t *testing.T, c *apptest.Client, path string, header http.Header) (*http.Response, []byte) {
	t.Helper()
	resp := c.Request("GET", path, nil, header)
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, b
}

func TestContent(t *testing.T) {
	t.Parallel()
	s, _ := start(t)
	anna, ben, cleo := s.User("Anna"), s.User("Ben"), s.User("Cleo")
	doc := s.Document(anna.Tenant, "Übersicht 1/2")
	big := string(bytes.Repeat([]byte("0123456789abcdef"), 100_000)) // over the border of a chunk
	sha := attach(s, anna.Tenant, doc, "original", "application/pdf", `C:\Eigene Dateien\Prüfung "Mai".pdf`, big)
	attach(s, anna.Tenant, doc, "archive", "application/pdf", "", "erste")
	attach(s, anna.Tenant, doc, "archive", "application/pdf", "", "zweite")
	attach(s, anna.Tenant, doc, "rendered", "text/html", "", "<p>Hallo</p>")
	attach(s, anna.Tenant, doc, "page_image", "image/png", "", "intern")
	share := s.ShareDocument(anna.Tenant, doc, ben.Tenant, "read")
	b := s.As(ben)
	path := at(doc) + "/content/"

	photo := s.Document(anna.Tenant, "Foto")
	attach(s, anna.Tenant, photo, "original", "image/jpeg", "foto.jpg", "foto")
	attach(s, anna.Tenant, photo, "archive", "application/pdf", "", "kopie")
	for protection, want := range map[string]string{"": "foto", "none": "foto", "restricted": "kopie", "password": "kopie"} {
		s.Exec(`update document_files set protection = nullif($2, '') where document_id = $1 and role = 'original'`, photo, protection)
		if _, got := fetch(t, s.As(anna), at(photo)+"/content/file", nil); string(got) != want {
			t.Errorf("the file of a photo with protection %q is %q", protection, got)
		}
	}

	resp, got := fetch(t, b, path+"original", nil)
	h := resp.Header
	if resp.StatusCode != 200 || string(got) != big || h.Get("Content-Type") != "application/pdf" || h.Get("ETag") != `"`+sha+`"` || h.Get("Cache-Control") != "private, no-cache" ||
		h.Get("X-Content-Type-Options") != "nosniff" || !strings.HasPrefix(h.Get("Content-Security-Policy"), "default-src 'none'") {
		t.Errorf("original: %d, %d bytes, %v", resp.StatusCode, len(got), h)
	}
	if kind, p, err := mime.ParseMediaType(h.Get("Content-Disposition")); err != nil || kind != "inline" || p["filename"] != "Prüfung _Mai_.pdf" {
		t.Errorf("disposition %q", h.Get("Content-Disposition"))
	}
	resp, got = fetch(t, b, path+"original", http.Header{"Range": {"bytes=1048570-1048585"}})
	if resp.StatusCode != 206 || string(got) != big[1048570:1048586] {
		t.Errorf("range: %d %q", resp.StatusCode, got)
	}
	if resp, _ = fetch(t, b, path+"original", http.Header{"Range": {"bytes=9999999-"}}); resp.StatusCode != 416 {
		t.Errorf("range behind the end: %d", resp.StatusCode)
	}
	if resp, got = fetch(t, b, path+"original", http.Header{"If-None-Match": {`"` + sha + `"`}}); resp.StatusCode != 304 || len(got) != 0 {
		t.Errorf("not modified: %d", resp.StatusCode)
	}
	resp, got = fetch(t, b, path+"archive?download=1", nil)
	if kind, p, _ := mime.ParseMediaType(resp.Header.Get("Content-Disposition")); kind != "attachment" || p["filename"] != "Übersicht 1-2.pdf" || string(got) != "zweite" {
		t.Errorf("download: %v %q", resp.Header, got)
	}
	if _, got = fetch(t, s.As(anna), path+"archive?v=1", nil); string(got) != "erste" {
		t.Errorf("version 1 = %q", got)
	}
	expect(t, b, "GET", path+"archive?v=1", nil, 404, "not_found") // older versions are for the owner
	resp, _ = fetch(t, b, path+"rendered", nil)
	if h := resp.Header; h.Get("Content-Security-Policy") != "sandbox; default-src 'none'; style-src 'unsafe-inline'; img-src data:" || h.Get("Content-Type") != "text/html; charset=utf-8" {
		t.Errorf("rendered: %v", h)
	}
	for _, p := range []string{"thumbnail", "page_image", "secret", "archive?v=3", "archive?v=x"} {
		expect(t, b, "GET", path+p, nil, 404, "not_found")
	}
	expect(t, s.As(cleo), "GET", path+"original", nil, 404, "not_found")
	expect(t, s.Anonymous(), "GET", path+"original", nil, 401, "unauthorized")
	expect(t, s.As(cleo), "GET", at(doc)+"/text", nil, 404, "not_found")
	s.Exec(`insert into pages (document_id, n, text, source) values ($1, 2, 'zwei', 'pdf_text'), ($1, 1, 'eins', 'tesseract')`, doc)
	text := apptest.Get[struct{ Pages []model.PageText }](b, at(doc)+"/text")
	if len(text.Pages) != 2 || text.Pages[0] != (model.PageText{N: 1, Text: "eins", Source: "tesseract"}) {
		t.Errorf("text = %+v", text)
	}

	// Asking again with the ETag after the share has ended.
	s.Exec(`update shares set revoked_at = now() where id = $1`, share)
	if resp, _ = fetch(t, b, path+"original", http.Header{"If-None-Match": {`"` + sha + `"`}}); resp.StatusCode != 404 {
		t.Errorf("after revoking: %d", resp.StatusCode)
	}
}

// Whatever an original claims to be, it never runs in the browser.
func TestOriginalsAreNeverActive(t *testing.T) {
	t.Parallel()
	s, _ := start(t)
	anna := s.User("Anna")
	a := s.As(anna)
	const script = `<html><script>alert(1)</script></html>`
	for _, tc := range []struct{ role, kind, sent, disposition string }{
		{"original", "text/html", "application/octet-stream", "attachment"},
		{"original", "text/html; charset=utf-8", "application/octet-stream", "attachment"},
		{"original", "TEXT/HTML", "application/octet-stream", "attachment"},
		{"original", "image/svg+xml", "application/octet-stream", "attachment"},
		{"original", "application/xhtml+xml", "application/octet-stream", "attachment"},
		{"original", "application/xml", "application/octet-stream", "attachment"},
		{"original", "message/rfc822", "application/octet-stream", "attachment"},
		{"original", "", "application/octet-stream", "attachment"},
		{"archive", "text/html", "application/octet-stream", "attachment"},
		{"thumbnail", "image/svg+xml", "application/octet-stream", "attachment"},
		{"original", "text/plain", "text/plain; charset=utf-8", "inline"},
		{"original", "image/jpeg", "image/jpeg", "inline"},
	} {
		doc := s.Document(anna.Tenant, "x")
		attach(s, anna.Tenant, doc, tc.role, tc.kind, "x.html", script)
		resp, _ := fetch(t, a, at(doc)+"/content/"+tc.role, nil)
		h := resp.Header
		if resp.StatusCode != 200 || h.Get("Content-Type") != tc.sent || !strings.HasPrefix(h.Get("Content-Disposition"), tc.disposition) ||
			h.Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(h.Get("Content-Security-Policy"), "default-src 'none'") {
			t.Errorf("%s %q: %d %v", tc.role, tc.kind, resp.StatusCode, h)
		}
	}
}
