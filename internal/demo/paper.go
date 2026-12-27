package demo

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"encoding/xml"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"math"
	"mime"
	"mime/quotedprintable"
	"strings"
	"time"

	"golang.org/x/image/draw"
	"golang.org/x/image/math/f64"

	"aktenfuchs/internal/fakeai"
)

// Page geometry in points, A4.
const (
	marginLeft  = 62
	marginRight = 533
	pageTop     = 790
	pageBottom  = 92
	bodySize    = 10.5
	leading     = 15
)

// letter is a printed letter. text and pdf show the same content.
type letter struct {
	from, addr string // sender and address line
	color      string // of the letterhead, as PDF rgb: "0.1 0.3 0.5"
	to         []string
	info       []string // lines such as "Rechnungsnummer: 4711"
	subject    string
	body       []string // paragraphs before the table; "\f" starts a new page
	rows       [][2]string
	total      [2]string
	after      []string // paragraphs after the table
	foot       string
}

// text is the letter as OCR would read it.
func (l letter) text(width int) string {
	var b strings.Builder
	line := func(s string) { b.WriteString(s + "\n") }
	line(l.from)
	line(l.addr)
	line("")
	for _, s := range l.to {
		line(s)
	}
	line("")
	for _, s := range l.info {
		line(s)
	}
	line("")
	line(l.subject)
	line("")
	paragraphs := func(list []string) {
		for _, p := range list {
			for _, s := range wrap(strings.TrimPrefix(p, "\f"), func(s string) bool { return len([]rune(s)) <= width }) {
				line(s)
			}
			line("")
		}
	}
	paragraphs(l.body)
	for _, r := range l.rows {
		line(r[0] + "  " + r[1])
	}
	if l.total[0] != "" {
		line(l.total[0] + "  " + l.total[1])
		line("")
	}
	paragraphs(l.after)
	line(l.foot)
	return b.String()
}

func wrap(s string, fits func(string) bool) (lines []string) {
	current := ""
	for w := range strings.FieldsSeq(s) {
		next := strings.TrimSpace(current + " " + w)
		if current != "" && !fits(next) {
			lines, next = append(lines, current), w
		}
		current = next
	}
	return append(lines, current)
}

// sheet draws from top to bottom and starts new pages.
type sheet struct {
	pages []*bytes.Buffer
	y     float64
	l     letter
}

func (s *sheet) out() *bytes.Buffer { return s.pages[len(s.pages)-1] }

func (s *sheet) newPage() {
	s.pages, s.y = append(s.pages, &bytes.Buffer{}), pageTop
	_, _ = fmt.Fprintf(s.out(), "%s rg 0 828 595 14 re f 0 g\n", s.l.color)
	if s.l.foot != "" {
		_, _ = fmt.Fprintf(s.out(), "0.8 G 0.5 w %d 66 m %d 66 l S 0 G\n", marginLeft, marginRight)
		s.write("F1", 8, marginLeft, 52, "0.4 g", s.l.foot)
	}
}

func (s *sheet) write(font string, size, x, y float64, paint, text string) {
	_, _ = fmt.Fprintf(s.out(), "%s BT /%s %g Tf %.1f %.1f Td (%s) Tj ET 0 g\n", paint, font, size, x, y, escape(text))
}

func (s *sheet) down(d float64) {
	if s.y -= d; s.y < pageBottom {
		s.newPage()
	}
}

func (s *sheet) paragraph(text string) {
	if rest, ok := strings.CutPrefix(text, "\f"); ok {
		s.newPage()
		text = rest
	}
	font := "F1"
	if strings.HasPrefix(text, "§") {
		font = "F2"
	}
	for _, line := range wrap(text, func(t string) bool { return textWidth(t)*bodySize/1000 <= marginRight-marginLeft }) {
		s.write(font, bodySize, marginLeft, s.y, "0 g", line)
		s.down(leading)
	}
	s.down(6)
}

func (l letter) pdf() []byte {
	s := &sheet{l: l}
	s.newPage()
	s.write("F2", 19, marginLeft, s.y-6, l.color+" rg", l.from)
	s.down(24)
	s.write("F1", 8.5, marginLeft, s.y, "0.4 g", l.addr)
	s.down(52)
	for _, t := range l.to {
		s.write("F1", bodySize, marginLeft, s.y, "0 g", t)
		s.down(leading)
	}
	s.down(20)
	for _, t := range l.info {
		s.write("F1", 9.5, marginLeft, s.y, "0.25 g", t)
		s.down(13)
	}
	s.down(20)
	s.write("F2", 13.5, marginLeft, s.y, "0 g", l.subject)
	s.down(28)
	for _, p := range l.body {
		s.paragraph(p)
	}
	row := func(font string, r [2]string) {
		s.write(font, bodySize, marginLeft+6, s.y, "0 g", r[0])
		s.write(font, bodySize, marginRight-6-textWidth(r[1])*bodySize/1000, s.y, "0 g", r[1])
	}
	for _, r := range l.rows {
		row("F1", r)
		_, _ = fmt.Fprintf(s.out(), "0.85 G 0.5 w %d %.1f m %d %.1f l S 0 G\n", marginLeft, s.y-6, marginRight, s.y-6)
		s.down(20)
	}
	if l.total[0] != "" {
		_, _ = fmt.Fprintf(s.out(), "0.94 g %d %.1f %d 21 re f 0 g\n", marginLeft, s.y-6.5, marginRight-marginLeft)
		row("F2", l.total)
		s.down(38)
	}
	for _, p := range l.after {
		s.paragraph(p)
	}
	return assemble(s.pages)
}

func assemble(pages []*bytes.Buffer) []byte {
	kids := make([]string, len(pages))
	for i := range pages {
		kids[i] = fmt.Sprintf("%d 0 R", 5+2*i)
	}
	objects := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(kids, " "), len(pages)),
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>",
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica-Bold /Encoding /WinAnsiEncoding >>",
	}
	for i, p := range pages {
		objects = append(objects,
			fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] /Resources << /Font << /F1 3 0 R /F2 4 0 R >> >> /Contents %d 0 R >>", 6+2*i),
			fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", p.Len(), p))
	}
	var b bytes.Buffer
	b.WriteString("%PDF-1.7\n%\xe2\xe3\xcf\xd3\n")
	offsets := make([]int, len(objects))
	for i, o := range objects {
		offsets[i] = b.Len()
		_, _ = fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	xref := b.Len()
	_, _ = fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(objects)+1)
	for _, o := range offsets {
		_, _ = fmt.Fprintf(&b, "%010d 00000 n \n", o)
	}
	_, _ = fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objects)+1, xref)
	return b.Bytes()
}

var winAnsi = map[rune]byte{'€': 0x80, '„': 0x84, '“': 0x93, '”': 0x94, '’': 0x92, '–': 0x96, '•': 0x95}

// escape returns s as the inside of a PDF string in WinAnsiEncoding.
func escape(s string) string {
	var b strings.Builder
	for _, r := range s {
		c, ok := winAnsi[r]
		if !ok {
			if c = '?'; r >= 0x20 && r < 0x7f || r >= 0xa0 && r <= 0xff {
				c = byte(r)
			}
		}
		if c == '(' || c == ')' || c == '\\' {
			b.WriteByte('\\')
		}
		if c >= 0x80 {
			_, _ = fmt.Fprintf(&b, "\\%03o", c)
		} else {
			b.WriteByte(c)
		}
	}
	return b.String()
}

// helvetica has the widths of the characters from space to tilde.
var helvetica = [...]int{278, 278, 355, 556, 556, 889, 667, 191, 333, 333, 389, 584, 278, 333, 278, 278,
	556, 556, 556, 556, 556, 556, 556, 556, 556, 556, 278, 278, 584, 584, 584, 556,
	1015, 667, 667, 722, 722, 667, 611, 778, 722, 278, 500, 667, 556, 833, 722, 778, 667, 778, 722, 667, 611, 722, 667, 944, 667, 667, 611, 278, 278, 278, 469, 556,
	333, 556, 556, 500, 556, 556, 278, 556, 556, 222, 222, 500, 222, 833, 556, 556, 556, 556, 333, 500, 278, 556, 500, 722, 500, 500, 500, 334, 260, 334, 584}

func textWidth(s string) float64 {
	w := 0
	for _, r := range s {
		if i := int(r) - ' '; i >= 0 && i < len(helvetica) {
			w += helvetica[i]
		} else {
			w += 600
		}
	}
	return float64(w)
}

// photo is a receipt on a wooden table, as a phone would take it: a little
// crooked, and lying on its side with the turn noted in EXIF.
func photo(text string) ([]byte, error) {
	page, err := fakeai.ScanImage(text, 0)
	if err != nil {
		return nil, err
	}
	const w, h = 1500, 2000
	paper := page.SubImage(image.Rect(90, 110, 1130, 1700))
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			grain := 10*math.Sin(float64(x)/23+4*math.Sin(float64(y)/310)) + 6*math.Sin(float64(x)/5)
			img.SetRGBA(x, y, color.RGBA{shade(136 + grain), shade(94 + grain), shade(62 + grain), 255})
		}
	}
	sin, cos := math.Sincos(-1.6 * math.Pi / 180)
	at := func(dx, dy float64) f64.Aff3 {
		return f64.Aff3{cos, -sin, 200 + dx - 90*cos + 110*sin, sin, cos, 235 + dy - 90*sin - 110*cos}
	}
	shadow := image.NewUniform(color.RGBA{0, 0, 0, 90})
	draw.NearestNeighbor.Transform(img, at(14, 18), boundless{shadow, paper.Bounds()}, paper.Bounds(), draw.Over, nil)
	draw.BiLinear.Transform(img, at(0, 0), paper, paper.Bounds(), draw.Over, nil)

	side := image.NewRGBA(image.Rect(0, 0, h, w)) // a quarter turn to the left
	for y := range h {
		for x := range w {
			side.SetRGBA(y, w-1-x, img.RGBAAt(x, y))
		}
	}
	var b bytes.Buffer
	if err := jpeg.Encode(&b, side, &jpeg.Options{Quality: 86}); err != nil {
		return nil, err
	}
	// Orientation 6: turn right to see it upright.
	exif := "Exif\x00\x00MM\x00*\x00\x00\x00\x08\x00\x01\x01\x12\x00\x03\x00\x00\x00\x01\x00\x06\x00\x00\x00\x00\x00\x00"
	n := len(exif) + 2
	head := append([]byte{0xff, 0xd8, 0xff, 0xe1, byte(n >> 8), byte(n)}, exif...)
	return append(head, b.Bytes()[2:]...), nil
}

func shade(v float64) uint8 { return uint8(max(0, min(255, v))) }

// boundless gives an endless picture an edge.
type boundless struct {
	*image.Uniform
	r image.Rectangle
}

func (b boundless) Bounds() image.Rectangle { return b.r }

// docx is a small Word file.
func docx(paragraphs ...string) ([]byte, error) {
	var body strings.Builder
	for i, p := range paragraphs {
		style := ""
		if i == 0 {
			style = `<w:rPr><w:b/><w:sz w:val="32"/></w:rPr>`
		}
		body.WriteString(`<w:p><w:r>` + style + `<w:t xml:space="preserve">`)
		if err := xml.EscapeText(&body, []byte(p)); err != nil {
			return nil, err
		}
		body.WriteString(`</w:t></w:r></w:p>`)
	}
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for _, f := range [][2]string{
		{"[Content_Types].xml", `<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/></Types>`},
		{"_rels/.rels", `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="word/document.xml"/></Relationships>`},
		{"word/document.xml", `<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body>` + body.String() + `</w:body></w:document>`},
	} {
		w, err := z.Create(f[0])
		if err != nil {
			return nil, err
		}
		if _, err := w.Write([]byte(xml.Header + f[1])); err != nil {
			return nil, err
		}
	}
	if err := z.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// message is a mail, with a PDF if name is set.
func message(from, to, subject, text string, at time.Time, name string, file []byte) []byte {
	const boundary = "=_demo_winterfeld"
	var b bytes.Buffer
	line := func(format string, args ...any) { _, _ = fmt.Fprintf(&b, format+"\r\n", args...) }
	_, host, _ := strings.Cut(strings.TrimSuffix(from, ">"), "@")
	line("From: %s", from)
	line("To: %s", to)
	line("Subject: %s", mime.QEncoding.Encode("utf-8", subject))
	line("Date: %s", at.Format(time.RFC1123Z))
	line("Message-ID: <%d.demo@%s>", at.Unix(), host)
	line("MIME-Version: 1.0")
	line("Content-Type: multipart/mixed; boundary=%q", boundary)
	line("\r\n--%s", boundary)
	line("Content-Type: text/plain; charset=utf-8")
	line("Content-Transfer-Encoding: quoted-printable\r\n")
	q := quotedprintable.NewWriter(&b)
	_, _ = q.Write([]byte(strings.ReplaceAll(text, "\n", "\r\n")))
	_ = q.Close()
	if name != "" {
		line("\r\n--%s", boundary)
		line("Content-Type: application/pdf; name=%q", name)
		line("Content-Disposition: attachment; filename=%q", name)
		line("Content-Transfer-Encoding: base64\r\n")
		s := base64.StdEncoding.EncodeToString(file)
		for len(s) > 76 {
			line("%s", s[:76])
			s = s[76:]
		}
		line("%s", s)
	}
	line("\r\n--%s--", boundary)
	return b.Bytes()
}
