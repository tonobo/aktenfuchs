package ingest

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"html"
	"image"
	"io"
	"mime"
	"mime/quotedprintable"
	"net/mail"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/emersion/go-message"
	"github.com/emersion/go-message/charset"
	"github.com/emersion/go-message/textproto"

	"aktenfuchs/internal/ingest/clean"
	"aktenfuchs/internal/model"
)

const (
	maxMailParts = 500
	maxMailDepth = 20
	maxEntities  = 2000    // with texts and containers
	maxDropped   = 50      // names
	maxInline    = 4 << 20 // a picture shown within a mail
)

var (
	docWord     = regexp.MustCompile(`(?i)rechnung|\binvoice|\bbeleg|\bbill\b|\bstatement|kontoauszug|abrechnung|gutschrift|dokument|\bdocuments?\b|bescheid|\bpolice\b|unterlagen|\breceipt|quittung|mitteilung`)
	readyWord   = regexp.MustCompile(`(?i)(?:steht|stehen|liegt|liegen)\b[^.!?]{0,80}\b(?:bereit|verfügbar|online|abruf|download)|zum download|herunter ?laden|herunterzuladen|\bdownload|abrufen|abrufbar|einsehen|jetzt (?:ansehen|anzeigen|öffnen)|\bis (?:now )?(?:ready|available)|\bview (?:your |the )?(?:invoice|bill|statement|document|receipt)|postfach`)
	badLink     = regexp.MustCompile(`(?i)unsubscribe|abmelde|abbestell|newsletter|impressum|imprint|datenschutz|privacy|\bagb\b|terms|facebook|twitter|instagram|linkedin|youtube|xing\.com|apps\.apple|play\.google|\bhilfe\b|\bhelp\b|kontakt|contact|w3\.org`)
	plainLink   = regexp.MustCompile(`https?://[^\s<>"'()]+`)
	logoName    = regexp.MustCompile(`(?i)logo|signat|icon|banner|footer|header|spacer|pixel|facebook|twitter|instagram|linkedin|^outlook-`)
	countedName = regexp.MustCompile(`(?i)^(?:image\d{3}\.|att\d{5})`)
	decoder     = &mime.WordDecoder{CharsetReader: charset.Reader}
)

// mailMessage is a parsed mail.
type mailMessage struct {
	origin       mailOrigin
	to, cc, date string
	at           time.Time
	text, html   string // bodies
	parts        []mailPart
	cut          bool     // there is more than was read
	dropped      []string // names of what is in no document, such as logos
	loose        []string // plain texts next to an HTML text, not another form of it
	entities     int      // read so far
}

// drop notes what nobody misses, but could look for.
func (m *mailMessage) drop(name string) {
	if name != "" && len(m.dropped) < maxDropped && !slices.Contains(m.dropped, name) {
		m.dropped = append(m.dropped, name)
	}
}

type mailPart struct {
	name, mime, cid string
	inline          bool // shown within the text
	named           bool // the sender gave it a name or calls it an attachment
	data            []byte
}

func (s *service) readMail(f *spooled) (*mailMessage, error) {
	raw, err := f.bytes()
	if err != nil {
		return nil, err
	}
	return parseMail(raw), nil
}

// parseMail reads as much of a mail as it can. Broken ones are common, so
// there is no error: at worst everything is text.
func parseMail(raw []byte) *mailMessage {
	m := &mailMessage{}
	raw = bytes.TrimLeft(raw, "\r\n")
	if longHeader(raw) {
		m.text, m.cut = decodeText(raw[:min(len(raw), maxMailHeader)]), true
		return m
	}
	if bytes.HasPrefix(raw, []byte("From ")) { // from an mbox file
		if i := bytes.IndexByte(raw, '\n'); i > 0 {
			raw = raw[i+1:]
		}
	}
	r := bufio.NewReader(bytes.NewReader(raw))
	head, err := textproto.ReadHeader(r)
	if err != nil {
		m.text = decodeText(raw) // not a mail
		return m
	}
	h := message.Header{Header: head}
	m.origin = mailOrigin{from: headerText(h, "From"), subject: headerText(h, "Subject"), id: strings.Trim(strings.TrimSpace(h.Get("Message-Id")), "<>")}
	m.to, m.cc, m.date = headerText(h, "To"), headerText(h, "Cc"), h.Get("Date")
	m.at, _ = mail.ParseDate(m.date)
	if day := model.DateOf(m.at); !m.at.IsZero() && clean.Plausible(day, 1990, time.Now().Year()) && m.at.Before(time.Now().AddDate(0, 0, 2)) {
		m.origin.date = day
	}
	var plain, rich, loose []string
	m.walk(h, r, 0, false, &plain, &rich, &loose)
	m.text, m.html = strings.Join(plain, "\n"), strings.Join(rich, "\n")
	if len(rich) > 0 {
		m.loose = loose
	}
	return m
}

// walk collects bodies and attachments. Attachments keep their bytes: package
// message would convert text, and an e-invoice names its own encoding. form tells
// that the part is one of several forms of the same.
func (m *mailMessage) walk(h message.Header, body io.Reader, depth int, form bool, plain, rich, loose *[]string) {
	typ, params, err := h.ContentType()
	if err != nil || typ == "" {
		typ = strings.ToLower(strings.TrimSpace(strings.SplitN(h.Get("Content-Type"), ";", 2)[0]))
		if typ == "" {
			typ = "text/plain"
		}
	}
	if strings.HasPrefix(typ, "multipart/") && params["boundary"] != "" && depth < maxMailDepth {
		mr := textproto.NewMultipartReader(body, params["boundary"])
		for {
			p, err := mr.NextPart()
			if err != nil {
				return // the end, or cut off
			}
			if m.entities++; m.cut || len(m.parts) >= maxMailParts || m.entities > maxEntities {
				m.cut = true
				return
			}
			m.walk(message.Header{Header: p.Header}, p, depth+1, typ == "multipart/alternative", plain, rich, loose)
		}
	}
	data := transferDecode(h.Get("Content-Transfer-Encoding"), body)
	disposition, dparams, _ := h.ContentDisposition()
	if disposition == "" {
		disposition = strings.ToLower(strings.TrimSpace(strings.SplitN(h.Get("Content-Disposition"), ";", 2)[0]))
	}
	name := partName(dparams["filename"], params["name"], h.Get("Content-Disposition"), h.Get("Content-Type"))
	if name == "" && disposition != "attachment" {
		switch typ {
		case "text/plain":
			text := bodyText(data, params["charset"])
			if text == "" {
				return
			}
			*plain = append(*plain, text)
			if !form {
				*loose = append(*loose, text)
			}
			return
		case mimeHTML:
			text := ""
			if params["charset"] == "" {
				text = decodeHTML(data, "")
			} else {
				text = bodyText(data, params["charset"])
			}
			if text != "" {
				*rich = append(*rich, text)
			}
			return
		}
	}
	// Another form of the text, and signatures that mean something only
	// together with the whole mail.
	if slices.Contains([]string{"text/x-amp-html", "text/watch-html", "text/enriched"}, typ) && name == "" {
		return
	}
	if slices.Contains([]string{"application/pgp-signature", "application/pkcs7-signature", "application/x-pkcs7-signature"}, typ) {
		m.drop(orElse(name, typ))
		return
	}
	m.parts = append(m.parts, mailPart{
		name: name, mime: typ, data: data, named: name != "" || disposition == "attachment",
		inline: disposition == "inline", cid: strings.Trim(strings.TrimSpace(h.Get("Content-Id")), "<>"),
	})
}

// transferDecode undoes the encoding for the transport. Of broken data it
// returns what can be read.
func transferDecode(encoding string, r io.Reader) []byte {
	raw, _ := io.ReadAll(r)
	switch strings.ToLower(strings.TrimSpace(encoding)) {
	case "base64":
		clean := raw[:0]
		for _, c := range raw {
			if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '+' || c == '/' {
				clean = append(clean, c)
			}
		}
		if len(clean)%4 == 1 { // cut off in the middle
			clean = clean[:len(clean)-1]
		}
		out := make([]byte, base64.RawStdEncoding.DecodedLen(len(clean)))
		n, _ := base64.RawStdEncoding.Decode(out, clean)
		return out[:n]
	case "quoted-printable":
		if out, err := io.ReadAll(quotedprintable.NewReader(bytes.NewReader(raw))); err == nil || len(out) > len(raw)/2 {
			return out
		}
	}
	return raw
}

func bodyText(b []byte, name string) string {
	if name != "" && !strings.EqualFold(name, "utf-8") && !strings.EqualFold(name, "us-ascii") {
		if r, err := charset.Reader(name, bytes.NewReader(b)); err == nil {
			if out, err := io.ReadAll(r); err == nil {
				return string(out)
			}
		}
	}
	return decodeText(b)
}

func headerText(h message.Header, key string) string {
	raw := h.Get(key)
	if !strings.Contains(raw, "=?") {
		return oneLine(legacy(raw), 1000)
	}
	s, err := decoder.DecodeHeader(raw)
	if err != nil {
		s = raw
	}
	return oneLine(legacy(s), 1000)
}

var rawName = regexp.MustCompile(`(?is)\b(?:file)?name\s*=\s*(?:"([^"]*)"|([^;\r\n]+))`)

// partName finds the name of an attachment. Senders encode it in three ways,
// and some of them do it wrong.
func partName(names ...string) string {
	for i, n := range names {
		if i >= 2 { // the whole header, which could not be parsed
			m := rawName.FindStringSubmatch(n)
			if m == nil {
				continue
			}
			n = m[1] + m[2]
		}
		if strings.Contains(n, "=?") {
			if d, err := decoder.DecodeHeader(n); err == nil {
				n = d
			}
		}
		if n = fileName(n); n != "" {
			return n
		}
	}
	return ""
}

// key recognizes a mail that arrives twice. The transport changes headers, so
// only what the sender wrote counts. The Message-ID alone would let a second
// mail with a copied one disappear.
func (m *mailMessage) key() string {
	h := sha256.New()
	for _, s := range []string{m.origin.id, m.origin.from, m.origin.subject, m.to, m.date, m.text, m.html} {
		_, _ = fmt.Fprintf(h, "%d:%s", len(s), s)
	}
	for _, p := range m.parts {
		sum := sha256.Sum256(p.data)
		_, _ = h.Write(sum[:])
	}
	return hex.EncodeToString(h.Sum(nil))
}

// body is the text of the mail. It notes in cut if that is not all of it.
func (m *mailMessage) body() string {
	if m.html != "" {
		page, cut := cutHTML(m.html)
		m.cut = m.cut || cut
		if doc := parseHTML(page); doc != nil {
			if t := htmlText(doc); t != "" {
				for _, l := range m.notShown(t) {
					t += "\n\n" + l
				}
				return t
			}
		}
	}
	if len(m.text) > maxOfficeText {
		m.text, m.cut = m.text[:maxOfficeText], true
	}
	return strings.TrimSpace(cleanText(m.text))
}

// notShown returns the plain texts of a mail that its page does not have. Some
// programs write what follows an attachment that way.
func (m *mailMessage) notShown(page string) (out []string) {
	words := func(s string) string { return " " + strings.Join(strings.Fields(s), " ") + " " }
	if len(m.loose) == 0 {
		return nil
	}
	page = words(page)
	for _, l := range m.loose {
		if len(l) > maxOfficeText {
			l, m.cut = l[:maxOfficeText], true
		}
		if l = strings.TrimSpace(cleanText(l)); l != "" && !strings.Contains(page, words(l)) {
			out = append(out, l)
		}
	}
	return out
}

// What a picture in a mail is.
const (
	pictureDocument = iota // or no picture at all
	pictureUnsure          // the mail is kept because of it
	pictureLogo            // its name is enough
)

// picture tells logos and signatures from photos of documents. A logo is small in
// pixels and in bytes; what a program calls image001 or shows within the text can
// be a receipt as well.
func (m *mailMessage) picture(p mailPart, it item) int {
	if it.kind != kindImage {
		return pictureDocument
	}
	size := it.file.size
	c, _, err := image.DecodeConfig(it.file.reader())
	if err != nil {
		if p.inline && size < 2000 {
			return pictureLogo
		}
		return pictureDocument
	}
	w, h := c.Width, c.Height
	shown := p.inline || p.cid != "" && strings.Contains(m.html, "cid:"+p.cid)
	named := logoName.MatchString(p.name)
	counted := countedName.MatchString(p.name) // Outlook calls every picture so
	switch {
	case w*h < 10_000, w < 10 || h < 10:
		return pictureLogo // icons, lines and what counts readers
	case !shown && !named && !counted && w*h >= 200*150:
		return pictureDocument
	case w*h < 150_000 && size < 30_000, named && size < 40_000:
		return pictureLogo
	case w*h < 600*600, size < 60_000, w > 3*h, named && w*h < 500_000:
		return pictureUnsure
	}
	return pictureDocument
}

// missingAttachment recognizes "your invoice is ready for download", and finds
// the link. It is never followed.
func (m *mailMessage) missingAttachment() (bool, *model.Link) {
	text := m.body()
	if len(text) > 20000 {
		text = strings.ToValidUTF8(text[:20000], "")
	}
	all := m.origin.subject + "\n" + text
	if !docWord.MatchString(all) || !readyWord.MatchString(all) {
		return false, nil
	}
	var links []anchor
	if doc := parseHTML(m.html); m.html != "" && doc != nil {
		links = anchors(doc)
	}
	if len(links) == 0 {
		for _, l := range plainLink.FindAllString(m.text, 100) {
			links = append(links, anchor{url: strings.TrimRight(l, ".,;:!?]")})
		}
	}
	best, score := anchor{}, 0
	for _, l := range links {
		u, err := url.Parse(l.url)
		if err != nil || !webLink(l.url) {
			continue
		}
		n := 1
		for _, hit := range []struct {
			ok   bool
			gain int
		}{
			{readyWord.MatchString(l.text), 3}, {docWord.MatchString(l.text), 3}, {docWord.MatchString(l.url), 2},
			{strings.Contains(strings.ToLower(u.Path), "download"), 2}, {strings.HasSuffix(strings.ToLower(u.Path), ".pdf"), 3},
			{u.Path != "" && u.Path != "/", 1}, {badLink.MatchString(l.text + " " + l.url), -20},
		} {
			if hit.ok {
				n += hit.gain
			}
		}
		if n > score {
			best, score = l, n
		}
	}
	if score <= 0 {
		return false, nil
	}
	u, _ := url.Parse(best.url)
	title := u.Hostname()
	if best.text != "" && !strings.Contains(best.text, title) {
		title += " – " + best.text
	}
	return true, &model.Link{Kind: model.LinkURL, URL: best.url, Title: title}
}

// render makes the page that shows the mail.
func (m *mailMessage) render(lang string) []byte {
	labels := map[string]string{"from": "From", "to": "To", "cc": "Cc", "date": "Date", "files": "Attachments", "none": "(no subject)"}
	layout := "2 January 2006, 15:04 -0700"
	if lang != "en" {
		labels = map[string]string{"from": "Von", "to": "An", "cc": "Cc", "date": "Datum", "files": "Anhänge", "none": "(kein Betreff)"}
		layout = "02.01.2006, 15:04 -0700"
	}
	date := oneLine(legacy(m.date), 100)
	if !m.at.IsZero() {
		date = m.at.Format(layout)
	}
	var files []string
	for _, p := range m.parts {
		if p.name != "" && !strings.Contains(m.html, "cid:"+orElse(p.cid, "\x00")) {
			files = append(files, p.name)
		}
	}
	subject := orElse(m.origin.subject, labels["none"])
	var b strings.Builder
	b.WriteString(`<header class="af-head"><h1>` + html.EscapeString(subject) + `</h1><dl>`)
	for _, row := range [][2]string{{"from", m.origin.from}, {"to", m.to}, {"cc", m.cc}, {"date", date}, {"files", strings.Join(files, ", ")}} {
		if row[1] != "" {
			b.WriteString("<dt>" + labels[row[0]] + "</dt><dd>" + html.EscapeString(row[1]) + "</dd>")
		}
	}
	b.WriteString("</dl></header>")
	content := ""
	if doc := parseHTML(m.html); m.html != "" && doc != nil {
		content = sanitize(doc, m.embedded)
		for _, l := range m.notShown(htmlText(doc)) {
			content += `<pre class="text">` + html.EscapeString(l) + `</pre>`
		}
	}
	if strings.TrimSpace(content) == "" {
		content = `<pre class="text">` + html.EscapeString(cleanText(m.text)) + `</pre>`
	}
	b.WriteString(content)
	return page(orElse(lang, "de"), subject, b.String())
}

func (m *mailMessage) embedded(cid string) string {
	for _, p := range m.parts {
		if p.cid != cid || cid == "" || len(p.data) > maxInline {
			continue
		}
		for magic, typ := range map[string]string{"\x89PNG": "image/png", "\xFF\xD8\xFF": mimeJPEG, "GIF8": "image/gif", "RIFF": "image/webp"} {
			if bytes.HasPrefix(p.data, []byte(magic)) {
				return "data:" + typ + ";base64," + base64.StdEncoding.EncodeToString(p.data)
			}
		}
	}
	return ""
}

var errBroken = errors.New("ingest: the file is damaged")
