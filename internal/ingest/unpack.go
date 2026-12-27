package ingest

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"path"
	"slices"
	"strings"

	"golang.org/x/text/encoding/charmap"

	"aktenfuchs/internal/ingest/ziplock"
	"aktenfuchs/internal/model"
)

const (
	leftEncrypted   = "encrypted"
	leftLimit       = "limit" // too many, too large or too deep
	leftBroken      = "broken"
	leftUnsupported = "unsupported"
	leftOffice      = "office" // with a password, which nothing here can remove

	// These two are no problem that somebody has to look at.
	leftPicture  = "picture"  // shown within a mail and too small for a document, but no logo for sure
	leftCalendar = "calendar" // an appointment, which the text of the mail tells as well

	maxNote     = 50_000 // bytes of a mail's text that go along with an attachment
	maxLeftList = 300
)

// leftProblems are the codes for what could not be taken out, the most
// important first: a document shows one.
var leftProblems = []struct{ reason, code string }{
	{leftEncrypted, model.ProblemLeftEncrypted}, {leftLimit, model.ProblemLeftLimit},
	{leftOffice, model.ProblemLeftOffice}, {leftBroken, model.ProblemLeftBroken}, {leftUnsupported, model.ProblemLeftUnsupported},
}

// leftOut is a part of a mail or archive that did not become a document.
type leftOut struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

// leave adds a part to a list. A long one ends with a mark, and each reason is on
// it at least once.
func leave(left *[]leftOut, name, reason string) {
	switch n := len(*left); {
	case n < maxLeftList:
		*left = append(*left, leftOut{name, reason})
	case n == maxLeftList, !slices.ContainsFunc(*left, func(l leftOut) bool { return l.Reason == reason }):
		*left = append(*left, leftOut{"…", reason})
	}
}

func leftProblem(left []leftOut) string {
	for _, p := range leftProblems {
		if slices.ContainsFunc(left, func(l leftOut) bool { return l.Reason == p.reason }) {
			return p.code
		}
	}
	return ""
}

// unpacking turns mails and archives into the documents in them. Nothing gets
// lost: what is left out is noted, and the mail or archive it is in becomes a
// document as well. Only of logos and the like just the names go along with the
// text of the mail.
type unpacking struct {
	s       *service
	entries int   // still allowed
	bytes   int64 // still allowed
	memory  int64 // free for small files; the others wait on disk
	files   []*spooled
	turn    func() // ends the one of largeTurn, if there is one
	numbers int    // of mails and archives, see item.holds
	// Mails whose text goes along with what was in them, the inner ones first.
	// They become documents if that turns out to be known already.
	spares []item
	// passwords returns the ones to try on what came with a mail from somebody.
	passwords func(from string) []string
}

func (s *service) unpack(passwords func(from string) []string) *unpacking {
	return &unpacking{s: s, entries: s.limits.entries, bytes: s.limits.unpacked, memory: s.limits.held, passwords: passwords}
}

func (x *unpacking) close() {
	for _, f := range x.files {
		f.close()
	}
}

// hold keeps a file until close. More than limit bytes give errTooLarge.
func (x *unpacking) hold(r io.Reader, limit int64) (*spooled, error) {
	f, err := spoolWith(x.s.app.Config.TempDir, r, limit, min(spoolMemory, x.memory))
	if err != nil {
		return nil, err
	}
	if f.file == nil {
		x.memory -= f.size
	}
	x.files = append(x.files, f)
	return f, nil
}

// whole reads a file into memory. Of the large ones there is only one at a time
// in the whole process, until top ends.
func (x *unpacking) whole(ctx context.Context, f *spooled) ([]byte, error) {
	if x.turn == nil && f.size > largeFile {
		end, err := x.s.largeTurn(ctx, f.size)
		if err != nil {
			return nil, err
		}
		x.turn = end
	}
	return f.bytes()
}

// top returns the documents of a file that came in by itself.
func (x *unpacking) top(ctx context.Context, it item) ([]item, error) {
	defer func() {
		if x.turn != nil {
			x.turn()
		}
	}()
	switch it.kind {
	case kindMail:
		return x.mail(ctx, it, 0)
	case kindZip, kindTNEF:
		from := len(x.spares)
		items, left, err := x.archive(ctx, it, 0)
		if errors.Is(err, errBroken) {
			return nil, nil
		}
		locked := slices.ContainsFunc(left, func(l leftOut) bool { return l.Reason == leftEncrypted })
		if err != nil || len(left) == 0 || len(items) == 0 && !locked { // a locked one waits for its password
			return items, err
		}
		return append(items, x.contain(it, items, from, left)), nil
	}
	return []item{it}, nil
}

// contain numbers a mail or archive, and notes that in its parts: items, and
// the spares from this one on.
func (x *unpacking) contain(it item, items []item, from int, left []leftOut) item {
	x.numbers++
	for _, parts := range [][]item{items, x.spares[from:]} {
		for i := range parts {
			parts[i].within = append(parts[i].within, x.numbers)
			if it.mailKey != "" {
				parts[i].mails = append(parts[i].mails, it.mailKey)
			}
		}
	}
	it.holds, it.left = x.numbers, left
	return it
}

// along lets the text of a mail go with its parts, unless none can take it.
func along(whole item, items []item, text string) bool {
	if text == "" {
		return true
	}
	if len(text) > maxNote {
		return false
	}
	taken := false
	for i := range items {
		if items[i].kind != kindMail {
			taken = true
			items[i].notes = slices.Insert(items[i].notes, 0, mailNote{whole.holds, text})
		}
	}
	return taken
}

// mail returns one document per useful attachment, or else the mail itself. Its
// text goes along with each of them, so that it can be found. If the mail is
// kept, its text is only there: then what is decided about the mail, such as
// that no AI may see it, holds for all of its text.
func (x *unpacking) mail(ctx context.Context, it item, depth int) ([]item, error) {
	from := len(x.spares)
	raw, err := x.whole(ctx, it.file)
	if err != nil {
		return nil, err
	}
	m := parseMail(raw)
	it.mail, it.mailKey = &m.origin, m.key()
	items, left, err := x.parts(ctx, m, m.parts, depth)
	if err != nil {
		return nil, err
	}
	text := m.body()
	if m.cut {
		leave(&left, "", leftLimit)
	}
	if len(items) == 0 {
		it.missing, it.link = m.missingAttachment()
		// The mail shows its pictures itself.
		it.left = slices.DeleteFunc(left, func(l leftOut) bool { return l.Reason == leftPicture })
		return []item{it}, nil
	}
	for i := range items {
		switch inner := items[i].mail; {
		case inner == nil:
			items[i].mail = &m.origin
		case inner.id == "": // the outer one tells whether it was fetched before
			items[i].mail = &mailOrigin{from: inner.from, subject: inner.subject, id: m.origin.id, date: inner.date}
		}
	}
	it = x.contain(it, items, from, left)
	if len(left) > 0 || !along(it, items, withDropped(text, m.dropped)) {
		return append(items, it), nil
	}
	x.spares = append(x.spares, it)
	return items, nil
}

// withDropped adds the names of what is in no document and in no list to the
// text of a mail.
func withDropped(text string, names []string) string {
	if len(names) == 0 {
		return text
	}
	head := "Nicht übernommen: "
	if guessLang(text) == "en" {
		head = "Left out: "
	}
	return strings.TrimSpace(text + "\n\n" + head + strings.Join(names, ", "))
}

// parts sorts the attachments of a mail. The data of m is gone afterwards, so that
// it takes no memory while the parts are unpacked and stored.
func (x *unpacking) parts(ctx context.Context, m *mailMessage, parts []mailPart, depth int) (items []item, left []leftOut, err error) {
	files := make([]*spooled, len(parts))
	for i := range parts {
		p := &parts[i]
		size := int64(len(p.data))
		switch {
		case size == 0:
			m.drop(p.name)
			continue
		case size > x.s.limits.file || !x.spend(size):
			leave(&left, p.name, leftLimit)
		default:
			if files[i], err = x.hold(bytes.NewReader(p.data), size); err != nil {
				return nil, nil, err
			}
		}
		p.data = nil
	}
	for i, p := range parts {
		if files[i] == nil {
			continue
		}
		it := item{file: files[i], name: p.name, from: m.origin.from}
		if it.kind, it.mime, err = x.s.sniff(ctx, it.file, p.name, p.mime); err != nil {
			return nil, nil, err
		}
		switch m.picture(p, it) {
		case pictureLogo:
			m.drop(orElse(p.name, it.mime))
			continue
		case pictureUnsure:
			leave(&left, withExtension(p.name, it.mime), leftPicture)
			continue
		}
		if it.name == "" && it.kind == kindMail {
			it.name = fileName(parseMail(it.file.head(maxMailHeader)).origin.subject + ".eml")
		}
		it.name = withExtension(it.name, it.mime)
		switch it.kind {
		case kindMail, kindZip, kindTNEF:
			inner, reason, err := x.nested(ctx, it, depth)
			if err != nil {
				return nil, nil, err
			}
			items = append(items, inner...)
			if reason != "" {
				leave(&left, it.name, reason)
			}
		case kindUnsupported:
			if strings.HasPrefix(it.mime, "image/") && p.named { // e.g. HEIC: a document of its own shows it best
				items = append(items, it)
			} else {
				leave(&left, p.name, unsupported(it.mime))
			}
		case kindText:
			// Calendars, contacts and keys, and what the mail does not call an
			// attachment.
			if start := string(it.file.head(40)); strings.HasPrefix(start, "BEGIN:VCALENDAR") {
				leave(&left, p.name, leftCalendar)
			} else if strings.HasPrefix(start, "BEGIN:V") || strings.HasPrefix(start, "-----BEGIN") || !p.named {
				leave(&left, p.name, leftUnsupported)
			} else {
				items = append(items, it)
			}
		default:
			items = append(items, it)
		}
	}
	return items, left, nil
}

// nested opens a container within another one. reason says why nothing came
// out of it.
func (x *unpacking) nested(ctx context.Context, it item, depth int) (items []item, reason string, err error) {
	if depth+1 >= x.s.limits.depth {
		return nil, leftLimit, nil
	}
	if it.kind == kindMail {
		items, err = x.mail(ctx, it, depth+1)
		return items, "", err
	}
	from := len(x.spares)
	items, left, err := x.archive(ctx, it, depth+1)
	switch {
	case errors.Is(err, errBroken):
		return nil, leftBroken, nil
	case err != nil:
		return nil, "", err
	case len(items) == 0 && len(left) > 0:
		for _, p := range leftProblems {
			if slices.ContainsFunc(left, func(l leftOut) bool { return l.Reason == p.reason }) {
				return nil, p.reason, nil
			}
		}
		return nil, left[0].Reason, nil
	case len(left) > 0:
		items = append(items, x.contain(it, items, from, left))
	}
	return items, "", nil
}

func (x *unpacking) archive(ctx context.Context, it item, depth int) (items []item, left []leftOut, err error) {
	if it.kind == kindZip {
		return x.zip(ctx, it, depth)
	}
	data, err := x.whole(ctx, it.file)
	if err != nil {
		return nil, nil, err
	}
	from := len(x.spares)
	files, body, whole := readTNEF(data)
	m := &mailMessage{origin: mailOrigin{from: it.from}}
	if items, left, err = x.parts(ctx, m, files, depth); err != nil {
		return nil, nil, err
	}
	body = withDropped(strings.TrimSpace(cleanText(body)), m.dropped)
	if !whole {
		leave(&left, it.name, leftBroken)
	}
	switch {
	case body == "" || len(items) > 0 && len(left) > 0: // or the document that is kept has it
	case len(items) == 0:
		leave(&left, it.name, leftUnsupported)
	default:
		numbered := x.contain(it, items, from, nil)
		if along(numbered, items, body) {
			x.spares = append(x.spares, numbered)
		} else {
			leave(&left, it.name, leftLimit)
		}
	}
	return items, left, nil
}

func unsupported(mime string) string {
	if mime == mimeLocked {
		return leftOffice
	}
	return leftUnsupported
}

// openEntry opens a file in an archive, with one of the passwords if it needs one.
func openEntry(e *zip.File, passwords func(from string) []string, from string, limit int64) (io.ReadCloser, error) {
	if e.Flags&1 == 0 {
		return e.Open()
	}
	if passwords == nil {
		return nil, ziplock.ErrPassword
	}
	return ziplock.Open(e, passwords(from), limit)
}

func (x *unpacking) spend(n int64) bool {
	if x.entries <= 0 || x.bytes < n {
		return false
	}
	x.entries--
	x.bytes -= n
	return true
}

// entry unpacks a file of an archive. Whatever was unpacked counts, also if
// nothing came of it: many names can stand for the same large content.
func (x *unpacking) entry(e *zip.File, from string) (*spooled, error) {
	limit := min(x.s.limits.file, x.bytes)
	if x.entries <= 0 || limit <= 0 || e.UncompressedSize64 > uint64(limit) {
		return nil, errTooLarge
	}
	x.entries--
	r, err := openEntry(e, x.passwords, from, limit)
	if err != nil {
		return nil, err
	}
	defer closeQuietly(r)
	f, err := x.hold(r, limit)
	switch {
	case errors.Is(err, errTooLarge): // it is larger than it says
		x.bytes -= limit
	case err != nil:
		x.bytes -= int64(e.UncompressedSize64) //nolint:gosec // checked above
	default:
		x.bytes -= f.size
	}
	return f, err
}

// zip returns the documents in an archive. One that came by itself and has too
// much in it is refused with errTooLarge; within a mail or another archive the
// rest is left out.
func (x *unpacking) zip(ctx context.Context, it item, depth int) (items []item, left []leftOut, err error) {
	z, err := openZip(it.file, it.file.size)
	switch {
	case errors.Is(err, errTooLarge) && depth > 0:
		return nil, []leftOut{{it.name, leftLimit}}, nil
	case errors.Is(err, errTooLarge):
		return nil, nil, err
	case err != nil:
		return nil, nil, errBroken
	}
	for _, e := range z.File {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		name := e.Name
		if e.NonUTF8 {
			if s, err := charmap.CodePage850.NewDecoder().String(name); err == nil {
				name = s
			}
		}
		name = strings.ReplaceAll(name, `\`, "/")
		base := path.Base(name)
		if e.FileInfo().IsDir() || strings.HasSuffix(name, "/") || strings.HasPrefix(base, "._") || strings.HasPrefix(name, "__MACOSX/") ||
			slices.ContainsFunc([]string{".DS_Store", "Thumbs.db", "desktop.ini"}, func(s string) bool { return strings.EqualFold(base, s) }) ||
			e.UncompressedSize64 == 0 && e.CompressedSize64 == 0 {
			continue
		}
		leave := func(reason string) { leave(&left, fileName(base), reason) }
		f, err := x.entry(e, it.from)
		var disk *fs.PathError
		switch {
		case errors.Is(err, errTooLarge) && depth == 0, errors.As(err, &disk):
			return nil, nil, err
		case errors.Is(err, errTooLarge):
			leave(leftLimit)
			continue
		case errors.Is(err, ziplock.ErrPassword):
			leave(leftEncrypted)
			continue
		case errors.Is(err, zip.ErrAlgorithm):
			leave(leftUnsupported)
			continue
		case err != nil:
			leave(leftBroken)
			continue
		}
		in := item{file: f, from: it.from}
		if in.kind, in.mime, err = x.s.sniff(ctx, f, base, ""); err != nil {
			return nil, nil, err
		}
		in.name = withExtension(fileName(base), in.mime)
		switch in.kind {
		case kindUnsupported:
			if strings.HasPrefix(in.mime, "image/") {
				items = append(items, in)
			} else {
				leave(unsupported(in.mime))
			}
		case kindMail, kindZip, kindTNEF:
			inner, reason, err := x.nested(ctx, in, depth)
			if err != nil {
				return nil, nil, err
			}
			items = append(items, inner...)
			if reason != "" {
				leave(reason)
			}
		default:
			items = append(items, in)
		}
	}
	return items, left, nil
}

// describe lists what is in the archive and what was left out, as the text of
// the document that keeps it.
func describe(names []string, left []leftOut, lang string) string {
	words := map[string]string{"head": "Nicht übernommen:", leftEncrypted: "mit Passwort geschützt", leftLimit: "zu groß, zu viele oder zu tief verschachtelt",
		leftBroken: "beschädigt", leftOffice: "Office-Datei mit Passwort", leftPicture: "Bild aus dem Text der Mail", leftCalendar: "Termin für den Kalender", leftUnsupported: "Dateityp nicht unterstützt", "": "ein Teil"}
	if lang == "en" {
		words = map[string]string{"head": "Left out:", leftEncrypted: "protected by a password", leftLimit: "too large, too many or nested too deeply",
			leftBroken: "damaged", leftOffice: "Office file with a password", leftPicture: "picture within the mail", leftCalendar: "appointment for the calendar", leftUnsupported: "type of file not supported", "": "a part"}
	}
	lines := names[:min(len(names), 10*maxLeftList)]
	if len(left) > 0 {
		lines = append(slices.Clone(lines), "", words["head"])
		for _, l := range left {
			lines = append(lines, "- "+orElse(l.Name, words[""])+" ("+words[l.Reason]+")")
		}
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// zipNames lists the files of an archive.
func zipNames(f *spooled) (out []string) {
	z, err := openZip(f, f.size)
	if err != nil {
		return nil
	}
	for _, e := range z.File {
		if !e.FileInfo().IsDir() {
			out = append(out, fileName(e.Name))
		}
	}
	return out
}
