package ingest

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"mime"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// kind says how a file is processed.
type kind int

const (
	kindUnsupported kind = iota
	kindPDF
	kindImage
	kindOffice // text can be read without Gotenberg
	kindLegacy // Office files that only Gotenberg can read
	kindMail
	kindHTML
	kindInvoice // an e-invoice as plain XML
	kindText
	kindZip
	kindTNEF // winmail.dat
)

const (
	mimePDF    = "application/pdf"
	mimeMail   = "message/rfc822"
	mimeHTML   = "text/html"
	mimeJPEG   = "image/jpeg"
	mimeBinary = "application/octet-stream"
	// mimeLocked is an Office file with a password.
	mimeLocked = "application/x-office-encrypted"

	sniffLen = 8 << 10
	maxXML   = 20 << 20
)

var (
	mailHeader = regexp.MustCompile(`(?im)^(?:received|from|to|subject|date|message-id|mime-version|return-path|delivered-to|content-type|dkim-signature):`)
	fieldLine  = regexp.MustCompile(`^(?:[!-9;-~]+:|From )`)

	legacyTypes = map[string]string{
		".doc": "application/msword", ".dot": "application/msword", ".xls": "application/vnd.ms-excel",
		".ppt": "application/vnd.ms-powerpoint", ".pps": "application/vnd.ms-powerpoint",
	}
	ooxml = []struct{ dir, mime string }{
		{"word/", "application/vnd.openxmlformats-officedocument.wordprocessingml.document"},
		{"xl/", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"},
		{"ppt/", "application/vnd.openxmlformats-officedocument.presentationml.presentation"},
	}
	extensions = map[string]string{
		mimePDF: ".pdf", mimeMail: ".eml", mimeHTML: ".html", mimeJPEG: ".jpg", "image/png": ".png", "image/gif": ".gif",
		"image/webp": ".webp", "image/bmp": ".bmp", "image/tiff": ".tif", "text/plain": ".txt", "text/csv": ".csv", "application/xml": ".xml",
	}
)

// sniff finds out what a file is. The content decides; name and hint, the type
// that the sender claims, only help where the content is not clear.
func (s *service) sniff(ctx context.Context, f *spooled, name, hint string) (kind, string, error) {
	head := f.head(sniffLen)
	ext := strings.ToLower(path.Ext(name))
	hint, _, _ = mime.ParseMediaType(hint)
	at := func(i int, magic string) bool {
		return len(head) >= i+len(magic) && string(head[i:i+len(magic)]) == magic
	}

	switch {
	case at(0, "%PDF-"):
		return kindPDF, mimePDF, nil
	case at(0, "\xFF\xD8\xFF"):
		return kindImage, mimeJPEG, nil
	case at(0, "\x89PNG\r\n\x1a\n"):
		return kindImage, "image/png", nil
	case at(0, "GIF87a"), at(0, "GIF89a"):
		return kindImage, "image/gif", nil
	case at(0, "RIFF") && at(8, "WEBP"):
		return kindImage, "image/webp", nil
	case at(0, "BM") && len(head) > 30 && binary.LittleEndian.Uint32(head[10:]) < 2048 && binary.LittleEndian.Uint32(head[14:]) <= 124:
		return kindImage, "image/bmp", nil
	case at(0, "II*\x00"), at(0, "MM\x00*"):
		return kindImage, "image/tiff", nil
	case at(4, "ftyp"):
		switch string(head[8:min(12, len(head))]) {
		case "heic", "heix", "hevc", "heim", "heis", "mif1", "msf1":
			return kindUnsupported, "image/heic", nil
		case "avif", "avis":
			return kindUnsupported, "image/avif", nil
		}
		return kindUnsupported, "video/mp4", nil
	case at(0, "\x78\x9F\x3E\x22"):
		return kindTNEF, "application/ms-tnef", nil
	case at(0, "PK\x03\x04"), at(0, "PK\x05\x06"):
		k, m := sniffZip(f)
		return k, m, nil
	case at(0, "\xD0\xCF\x11\xE0\xA1\xB1\x1A\xE1"):
		if lockedOffice(f) {
			return kindUnsupported, mimeLocked, nil
		}
		if m := legacyTypes[ext]; m != "" {
			return kindLegacy, m, nil
		}
		for _, m := range legacyTypes {
			if hint == m {
				return kindLegacy, m, nil
			}
		}
		return kindUnsupported, "application/x-ole-storage", nil // Outlook .msg, among others
	case at(0, `{\rtf`):
		return kindLegacy, "application/rtf", nil
	// Some programs put something in front of a PDF. A mail can quote one.
	case bytes.Contains(head[:min(len(head), 1024)], []byte("%PDF-")) && !looksLikeMail(head):
		return kindPDF, mimePDF, nil
	}

	if !isText(head) {
		return kindUnsupported, knownType(hint, mimeBinary), nil
	}
	start := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(decodeText(head), "\uFEFF")))
	if strings.HasPrefix(start, "<") && f.size <= maxXML {
		data, err := f.bytes()
		if err != nil {
			return 0, "", err
		}
		if found, err := s.app.Services.EInvoice().Detect(ctx, "application/xml", data); err == nil && found != nil {
			return kindInvoice, "application/xml", nil
		}
		if err := ctx.Err(); err != nil {
			return 0, "", err
		}
	}
	switch {
	case hint == mimeMail || ext == ".eml" || looksLikeMail(head):
		return kindMail, mimeMail, nil
	case strings.HasPrefix(start, "<!doctype html"), strings.HasPrefix(start, "<html"),
		strings.HasPrefix(start, "<") && (hint == mimeHTML || ext == ".html" || ext == ".htm" || strings.Contains(start, "<html")):
		return kindHTML, mimeHTML, nil
	case ext == ".csv" || hint == "text/csv":
		return kindText, "text/csv", nil
	case strings.HasPrefix(start, "<?xml"):
		return kindText, "application/xml", nil
	}
	return kindText, "text/plain", nil
}

// lockedOffice finds out whether a file of Word, Excel or PowerPoint has a
// password. Newer ones are packed as a whole then, the older ones have a mark at
// the start of a stream.
func lockedOffice(f *spooled) bool {
	entry := []byte("E\x00n\x00c\x00r\x00y\x00p\x00t\x00e\x00d\x00P\x00a\x00c\x00k\x00a\x00g\x00e\x00")
	const step, sector = 1 << 20, 64 // the smallest unit that a stream starts at
	buf := make([]byte, step+len(entry))
	for at := int64(0); at < f.size; at += step {
		n, _ := f.ReadAt(buf, at)
		if bytes.Contains(buf[:n], entry) {
			return true
		}
		for i := 0; i+22 <= n; i += sector {
			b := buf[i:n]
			switch {
			case b[0] == 0xEC && b[1] == 0xA5 && b[3] <= 1 && (b[12] == 0xBF || b[12] == 0xC1) && b[13] == 0: // Word
				if b[11]&1 != 0 {
					return true
				}
			case bytes.HasPrefix(b, []byte("\x09\x08\x10\x00\x00\x06\x05\x00")) && b[20] == 0x2F && b[21] == 0, // Excel
				bytes.HasPrefix(b, []byte("\x00\x00\xF6\x0F")) && string(b[12:16]) == "\xDF\xC4\xD1\xF3": // PowerPoint
				return true
			}
		}
	}
	return false
}

func knownType(hint, otherwise string) string {
	if major, _, ok := strings.Cut(hint, "/"); ok && slices.Contains([]string{"application", "image", "audio", "video"}, major) && len(hint) < 100 {
		return hint
	}
	return otherwise
}

// looksLikeMail wants several typical headers and nothing else at the start.
func looksLikeMail(head []byte) bool {
	block, _, _ := bytes.Cut(bytes.ReplaceAll(head, []byte("\r\n"), []byte("\n")), []byte("\n\n"))
	if !fieldLine.Match(block) {
		return false
	}
	seen := map[string]bool{}
	for _, m := range mailHeader.FindAll(block, -1) {
		seen[strings.ToLower(string(m))] = true
	}
	// A letter can start with From, To, Subject and Date, too.
	return len(seen) >= 3 && (seen["received:"] || seen["message-id:"] || seen["mime-version:"] || seen["return-path:"] || seen["delivered-to:"])
}

// isText accepts UTF-8, UTF-16 with a mark, and single-byte encodings.
func isText(head []byte) bool {
	if bytes.HasPrefix(head, []byte("\xFF\xFE")) || bytes.HasPrefix(head, []byte("\xFE\xFF")) {
		return true
	}
	odd := 0
	for _, b := range head {
		if b == 0 {
			return false
		}
		if b < 0x20 && b != '\n' && b != '\r' && b != '\t' && b != '\f' && b != 0x1B {
			odd++
		}
	}
	if len(head) == 0 || odd*50 > len(head) {
		return false
	}
	// The cut can go through a character.
	for i := 0; i < utf8.UTFMax && i < len(head); i++ {
		if utf8.Valid(head[:len(head)-i]) {
			return true
		}
	}
	high := 0
	for _, b := range head {
		if b >= 0x80 {
			high++
		}
	}
	return high*3 < len(head)
}

func lockedOpenDocument(z *zip.Reader) bool {
	e := zipEntry(z, "META-INF/manifest.xml")
	if e == nil {
		return false
	}
	r, err := e.Open()
	if err != nil {
		return false
	}
	defer closeQuietly(r)
	b, _ := io.ReadAll(io.LimitReader(r, maxXML))
	return bytes.Contains(b, []byte("encryption-data"))
}

func sniffZip(f *spooled) (kind, string) {
	z, err := openZip(f, f.size)
	if errors.Is(err, errTooLarge) { // unpacking says so
		return kindZip, "application/zip"
	}
	if err != nil {
		return kindUnsupported, "application/zip"
	}
	if len(z.File) > 0 && z.File[0].Name == "mimetype" {
		if r, err := z.File[0].Open(); err == nil {
			b, _ := io.ReadAll(io.LimitReader(r, 200))
			_ = r.Close()
			m := strings.TrimSpace(string(b))
			if strings.HasPrefix(m, "application/vnd.oasis.opendocument.") {
				if lockedOpenDocument(z) {
					return kindUnsupported, mimeLocked
				}
				return kindOffice, m
			}
			return kindUnsupported, knownType(m, "application/zip") // e.g. EPUB
		}
	}
	if slices.ContainsFunc(z.File, func(e *zip.File) bool { return e.Name == "[Content_Types].xml" }) {
		for _, o := range ooxml {
			if slices.ContainsFunc(z.File, func(e *zip.File) bool { return strings.HasPrefix(e.Name, o.dir) }) {
				return kindOffice, o.mime
			}
		}
	}
	return kindZip, "application/zip"
}

// withExtension gives nameless files a name that opens on every system.
func withExtension(name, mimeType string) string {
	if name == "" {
		name = "document"
	}
	if path.Ext(name) == "" {
		name += extensions[mimeType]
	}
	return name
}
