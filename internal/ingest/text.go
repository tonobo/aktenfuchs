package ingest

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/html/charset"
	"golang.org/x/text/encoding/unicode"
)

const (
	maxOfficePart = 50 << 20
	maxOfficeRead = 300 << 20         // unpacked, of all parts with text
	maxOfficeText = 10 << 20          // bytes of the text of any file
	maxTextFile   = 2 * maxOfficeText // may be UTF-16
	textPage      = 6000              // characters of a "page" of plain text
)

var partNumber = regexp.MustCompile(`(\d+)\.xml$`)

// decodeText turns a text file into UTF-8.
func decodeText(b []byte) string {
	if bytes.HasPrefix(b, []byte("\xFF\xFE")) || bytes.HasPrefix(b, []byte("\xFE\xFF")) {
		s, err := unicode.UTF16(unicode.LittleEndian, unicode.UseBOM).NewDecoder().Bytes(b)
		if err == nil {
			return string(s)
		}
	}
	b = bytes.TrimPrefix(b, []byte("\xEF\xBB\xBF"))
	if utf8.Valid(b) {
		return string(b)
	}
	return legacy(string(b))
}

// decodeHTML looks for the encoding in the page itself.
func decodeHTML(b []byte, contentType string) string {
	enc, _, certain := charset.DetermineEncoding(b, contentType)
	if !certain && utf8.Valid(b) {
		return string(b)
	}
	s, err := enc.NewDecoder().Bytes(b)
	if err != nil {
		return legacy(string(b))
	}
	return string(s)
}

// paginate cuts a long text without pages into parts, at the ends of lines.
func paginate(text string) []string {
	if len(text) > maxOfficeText { // enough to find it again
		text = text[:maxOfficeText]
	}
	text = strings.TrimSpace(cleanText(text))
	var out []string
	for len(text) > textPage*5/4 {
		cut := strings.LastIndexByte(text[:textPage], '\n')
		if cut < textPage/2 {
			cut = strings.LastIndexByte(text[:textPage], ' ')
		}
		if cut < textPage/2 {
			for cut = textPage; !utf8.RuneStart(text[cut]); cut-- {
			}
		}
		out = append(out, strings.TrimSpace(text[:cut]))
		text = strings.TrimSpace(text[cut:])
	}
	return append(out, text)
}

// officeText reads the text of OOXML and ODF files, enough to search and to
// classify them where no Gotenberg is configured.
func officeText(f *spooled) (string, error) {
	z, err := openZip(f, f.size)
	if err != nil {
		return "", err
	}
	order := func(name string) (group, n int) {
		m := partNumber.FindStringSubmatch(name)
		if m != nil {
			n, _ = strconv.Atoi(m[1])
		}
		switch {
		case name == "content.xml", name == "word/document.xml", name == "xl/sharedStrings.xml":
			return 1, 0
		case strings.HasPrefix(name, "ppt/slides/slide"), strings.HasPrefix(name, "xl/worksheets/sheet"):
			return 2, n
		case strings.HasPrefix(name, "word/header"), strings.HasPrefix(name, "word/footer"), strings.HasPrefix(name, "word/footnotes"),
			strings.HasPrefix(name, "ppt/notesSlides/notesSlide"):
			return 3, n
		}
		return 0, 0
	}
	var parts []*zip.File
	for _, e := range z.File {
		if g, _ := order(e.Name); g > 0 && strings.HasSuffix(e.Name, ".xml") {
			parts = append(parts, e)
		}
	}
	slices.SortStableFunc(parts, func(a, b *zip.File) int {
		ga, na := order(a.Name)
		gb, nb := order(b.Name)
		return (ga-gb)*1_000_000 + na - nb
	})
	var out strings.Builder
	left := int64(maxOfficeRead)
	for _, e := range parts {
		if out.Len() > maxOfficeText || left <= 0 {
			break
		}
		r, err := e.Open()
		if err != nil {
			return "", err
		}
		part := &io.LimitedReader{R: r, N: min(maxOfficePart, left)}
		left -= part.N
		err = xmlText(&out, part, strings.HasPrefix(e.Name, "xl/worksheets/"))
		_ = r.Close()
		left += part.N
		if err != nil && part.N > 0 { // else it is not broken, but cut
			return "", err
		}
		out.WriteString("\n\n")
	}
	return out.String(), nil
}

// xmlText collects character data. In worksheets only inline text and numbers
// count: the other cells refer to the shared strings, which are read before.
func xmlText(out *strings.Builder, r io.Reader, sheet bool) error {
	d := xml.NewDecoder(r)
	d.Strict = false
	d.Entity = map[string]string{}
	take := 0
	shared := false
	for out.Len() < maxOfficeText {
		t, err := d.RawToken()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		switch t := t.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "t":
				take++
			case "c":
				shared = slices.ContainsFunc(t.Attr, func(a xml.Attr) bool { return a.Name.Local == "t" && a.Value == "s" })
			case "v":
				if sheet && !shared {
					take++
				}
			case "p", "h", "span":
				if t.Name.Space == "text" { // ODF has its text right in the paragraphs
					take++
				}
			case "tab", "s":
				if t.Name.Space == "w" || t.Name.Space == "text" {
					out.WriteByte(' ')
				}
			case "br", "line-break":
				out.WriteByte('\n')
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "t":
				take--
			case "v":
				if sheet && !shared {
					take--
					out.WriteByte(' ')
				}
			case "p", "h", "span":
				if t.Name.Space == "text" {
					take--
				}
				if t.Name.Local != "span" {
					out.WriteByte('\n')
				}
			case "si", "row", "table-row":
				out.WriteByte('\n')
			case "tc", "table-cell":
				out.WriteByte(' ')
			}
		case xml.CharData:
			if take > 0 {
				out.Write(t)
			}
		}
	}
	return nil
}
