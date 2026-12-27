package ingest_test

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/png"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"golang.org/x/image/tiff"

	"aktenfuchs/internal/config"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/ingest"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/pdf"
)

// photo is a picture that does not get small, as one of a receipt.
func photo(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewGray(image.Rect(0, 0, w, h))
	r := rand.New(rand.NewPCG(uint64(w), uint64(h))) //nolint:gosec // the same each time
	for i := range img.Pix {
		img.Pix[i] = byte(r.Uint32())
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// Whatever comes with a mail is a document, or the mail is kept, or its name is in
// the text that goes along with the other parts.
func TestEveryPartOfAMailLeavesATrace(t *testing.T) {
	t.Parallel()
	inline := func(name string, data []byte) string {
		return part("image/png; name="+name, "Content-ID: <p>\r\nContent-Disposition: inline; filename="+name+"\r\n", data)
	}
	for name, c := range map[string]struct {
		part string
		want string // the documents
		says string // in the text of one of them
	}{
		"photo of a receipt":      {inline("IMG_1.png", photo(t, 500, 2100)), "IMG_1.png|Rechnung.pdf", ""},
		"screenshot from Outlook": {inline("image001.png", photo(t, 1000, 450)), "image001.png|Rechnung.pdf", ""},
		"small photo":             {inline("image001.png", photo(t, 640, 480)), "Post.eml|Rechnung.pdf", "image001.png"},
		"screenshot of a text":    {inline("image001.png", pngOf(t, 640, 480)), "Post.eml|Rechnung.pdf", "image001.png"},
		"line of a statement":     {inline("Zeile.png", photo(t, 1500, 200)), "Post.eml|Rechnung.pdf", "Zeile.png"},
		"logo":                    {inline("logo.png", pngOf(t, 300, 80)), "Rechnung.pdf", "logo.png"},
		"large logo":              {inline("Firmenlogo.png", pngOf(t, 1200, 600)), "Rechnung.pdf", "Firmenlogo.png"},
		"signature":               {inline("image002.png", pngOf(t, 400, 120)), "Rechnung.pdf", "image002.png"},
		"attached and tiny":       {part("image/png", "Content-Disposition: attachment; filename=Stempel.png\r\n", pngOf(t, 90, 90)), "Rechnung.pdf", "Stempel.png"},
		"signed":                  {part("application/pkcs7-signature; name=smime.p7s", "Content-Disposition: attachment; filename=smime.p7s\r\n", []byte("0\x80")), "Rechnung.pdf", "smime.p7s"},
		"nothing in it":           {part("application/pdf", "Content-Disposition: attachment; filename=Leer.pdf\r\n", nil), "Rechnung.pdf", "Leer.pdf"},
		"broken picture":          {inline("kaputt.png", []byte("\x89PNG\r\n\x1a\nabc")), "Rechnung.pdf", "kaputt.png"},
		"appointment":             {part("text/calendar", "Content-Disposition: attachment; filename=Termin.ics\r\n", []byte("BEGIN:VCALENDAR")), "Post.eml|Rechnung.pdf", "Termin.ics"},
		"contact":                 {part("text/vcard", "Content-Disposition: attachment; filename=Laden.vcf\r\n", []byte("BEGIN:VCARD")), "Post.eml|Rechnung.pdf", "Laden.vcf"},
		"text after it":           {"Content-Type: text/plain\r\n\r\nBitte bis Freitag ueberweisen", "Rechnung.pdf", "bis Freitag"},
		"logo in a zip": {part("application/zip", "Content-Disposition: attachment; filename=a.zip\r\n",
			zipped(t, [][2]string{{"logo.png", string(pngOf(t, 300, 80))}})), "logo.png|Rechnung.pdf", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := start(t, without)
			anna := e.User("Anna")
			raw := mixed("Content-Type: text/html; charset=utf-8\r\n\r\n<p>Anbei <img src=\"cid:p\"> die Rechnung</p>",
				part("application/pdf", "Content-Disposition: attachment; filename=Rechnung.pdf\r\n", textPDF(letter)), c.part)
			e.mail(anna.Tenant, raw)
			if got := e.names(); got != c.want {
				t.Errorf("documents %s, want %s", got, c.want)
			}
			if n := e.count(`select count(distinct document_id) from pages where text like '%' || $1 || '%'`, c.says); n == 0 {
				t.Errorf("%s is nowhere: %s", c.says, dbtest.Get[string](e.Env, `select string_agg(text, '|') from pages`))
			}
			// To keep the mail because of a picture or an appointment is no problem that somebody has to look at.
			if n := e.count(`select count(*) from documents where processing_error is not null`); n != 0 && name != "contact" {
				t.Errorf("%d documents have a problem", n)
			}
			if res := e.mail(anna.Tenant, raw); res.DuplicateOf == "" {
				t.Errorf("the same mail again: %+v", res)
			}
		})
	}
}

// Pictures that belong to the mail say nothing if the mail itself is the document.
func TestMailWithNothingButALogo(t *testing.T) {
	t.Parallel()
	e := start(t, without)
	anna := e.User("Anna")
	e.mail(anna.Tenant, mixed("Content-Type: text/html\r\n\r\n<p>Hallo <img src=\"cid:p\"></p>",
		part("image/png", "Content-ID: <p>\r\nContent-Disposition: inline; filename=image001.png\r\n", pngOf(t, 640, 480))))
	if text := e.text(e.named("Post.eml")); e.names() != "Post.eml" || strings.Contains(text, "image001") {
		t.Errorf("%s: %q", e.names(), text)
	}
}

// An attachment as large as one may upload makes a larger mail.
func TestLargestMail(t *testing.T) {
	t.Parallel()
	e := start(t, without, configure(func(c *config.Config) { c.MaxUpload = 1 << 20 }))
	anna := e.User("Anna")
	exact := "x" + strings.Repeat("Zeile\n", (1<<20)/6+1)
	if res := e.mail(anna.Tenant, mixed("Content-Type: text/plain\r\n\r\nHallo\r\n", attached(t, "gross.txt", []byte(exact[:1<<20])))); res.DocumentID == "" || e.names() != "gross.txt" {
		t.Fatalf("%+v %s", res, e.names())
	}
	// Each part keeps to the limit, and so does what is no mail.
	e.mail(anna.Tenant, mixed("Content-Type: text/plain\r\n\r\nHallo Ben\r\n", attached(t, "zu gross.txt", []byte(exact+"mehr")), attached(t, "klein.txt", []byte("klein"))))
	if e.names() != "gross.txt|klein.txt|Post.eml" || !strings.Contains(e.text(e.named("Post.eml")), "zu gross.txt") {
		t.Errorf("%s", e.names())
	}
	for _, kind := range []model.SourceKind{model.SourceMail, model.SourceSMTP, model.SourceUpload} {
		if res := e.ingest(anna.Tenant, model.IngestRequest{Tenant: anna.Tenant, Source: model.Source{Kind: kind},
			Files: []model.IngestFile{{Name: "b.txt", Data: strings.NewReader(exact + "noch mehr")}}}); res.Items[0].Error != "too_large" {
			t.Errorf("%s: %+v", kind, res.Items[0])
		}
	}
}

// An attachment without a date gets the one of its mail, until something better
// is known.
func TestDateOfTheMail(t *testing.T) {
	t.Parallel()
	e := start(t, without)
	anna := e.User("Anna")
	at := func(date string, parts ...string) []byte {
		return []byte(strings.Replace(string(mixed(parts...)), "Sat, 14 Mar 2026 09:30:00 +0100", date, 1))
	}
	const old = "Mon, 5 Jan 2015 10:00:00 +0100"
	text := "Content-Type: text/plain\r\n\r\nanbei\r\n"
	inner := strings.ReplaceAll(string(at("Tue, 3 Feb 2009 10:00:00 +0100", text, attached(t, "innen.pdf", textPDF("Ein Blatt von damals")))), "XX", "YY")
	e.mail(anna.Tenant, at(old, text,
		attached(t, "Foto.pdf", textPDF("Ein Zettel ohne Tag")), attached(t, "Brief.pdf", textPDF(letter)),
		attached(t, "paket.zip", zipped(t, [][2]string{{"gepackt.pdf", string(textPDF("Aus dem Paket"))}})),
		"Content-Type: message/rfc822\r\nContent-Disposition: attachment\r\n\r\n"+inner))
	e.mail(anna.Tenant, []byte(strings.Replace(string(at("Thu, 1 Jan 1970 00:00:00 +0000", text, attached(t, "falsch.pdf", textPDF("Die Uhr ging falsch")))), "a1@example.org", "a2@example.org", 1)))
	date := func(id model.ID) string {
		return dbtest.Get[string](e.Env, `select coalesce(doc_date::text, '-') || ' ' || coalesce(source->>'date', '-') from documents where id = $1`, id)
	}
	for name, want := range map[string]string{
		"Foto.pdf": "2015-01-05 2015-01-05", "gepackt.pdf": "2015-01-05 2015-01-05", "innen.pdf": "2009-02-03 2009-02-03",
		"Brief.pdf": "2026-03-14 2015-01-05", "falsch.pdf": "- -",
	} {
		if got := date(e.named(name)); got != want {
			t.Errorf("%s: %s, want %s", name, got, want)
		}
	}
	photo := e.named("Foto.pdf")
	if d := e.get(anna, photo); d.Source.Date != "2015-01-05" {
		t.Errorf("%+v", d.Source)
	}
	// What is made of it knows it, too, and nobody gets back what was removed.
	var parts ids
	if status, code := e.As(anna).JSON("POST", "/documents/merge", ids{[]model.ID{photo, e.named("gepackt.pdf")}}, &parts); status != 200 {
		t.Fatal(status, code)
	}
	e.WaitForJobs()
	if got := date(parts.IDs[0]); got != "2015-01-05 2015-01-05" {
		t.Errorf("merged: %s", got)
	}
	other := e.named("innen.pdf")
	if status, code := e.As(anna).JSON("PATCH", "/documents/"+string(other), map[string]any{"docDate": nil}, nil); status != 200 {
		t.Fatal(status, code)
	}
	if status, code := e.As(anna).JSON("POST", "/documents/"+string(other)+"/reprocess", map[string]any{"ocr": true}, nil); status != 200 {
		t.Fatal(status, code)
	}
	e.WaitForJobs()
	if got := date(other); got != "- 2009-02-03" {
		t.Errorf("removed by a person: %s", got)
	}
}

// Somebody's pictures are decoded for minutes, and nobody else waits for them.
func TestPicturesDoNotHoldUpOthers(t *testing.T) { // not parallel: one is decoded at a time in the whole process
	e := start(t, without)
	anna, ben := e.User("Anna"), e.User("Ben")
	end, err := pdf.Turn(t.Context(), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	var waiting []model.ID
	for _, side := range []int{301, 302, 303, 304, 305} {
		items, _ := e.upload(anna, nil, file{"bild.png", photo(t, side, 300)})
		waiting = append(waiting, items[0].DocumentID)
	}
	items, _ := e.upload(ben, nil, file{"brief.pdf", textPDF(letter)})
	e.Eventually("Ben's letter", func() bool { return e.get(ben, items[0].DocumentID).Status == model.StatusInbox })
	end()
	e.Eventually("the pictures", func() bool {
		return e.count(`select count(*) from documents where id = any ($1::uuid[]) and status = 'inbox' and processing_error is null`, waiting) == len(waiting)
	})
}

// Each page that is recognized costs something, and anybody can send a mail.
func TestPagesOfAMailHaveALimit(t *testing.T) {
	t.Parallel()
	const limit = 9
	e := start(t, configure(withMistral), limited(ingest.Limits{MailPages: limit, Batch: 2}))
	anna := e.User("Anna")
	e.allow(anna, true)
	read := func() int { return e.count(`select count(*) from pages where source = 'mistral_ocr'`) }
	// 6 pages twice in one mail. All frames show the same, so the file is small.
	folder := func(side int) []byte { return manyPages(t, side, 6) }
	e.mail(anna.Tenant, letterWith("m1", "Anbei.", attached(t, "a.tif", folder(400)), attached(t, "b.tif", folder(401))))
	if n := read(); n < limit || n > limit+2 { // two run at a time, in batches of 2
		t.Errorf("%d pages of one mail were read", n)
	}
	if n := e.count(`select count(*) from documents where processing_error = 'pages_left' and status = 'inbox' and page_count = 6`); n == 0 {
		t.Fatal("nothing says that pages are left")
	}
	before := len(e.fake.Requests(""))
	e.Exec(`update document_ingest set tried_at = null`)
	e.sweep()
	e.resume()
	e.WaitForJobs()
	if n := len(e.fake.Requests("")); n != before {
		t.Errorf("%d more requests by itself", n-before)
	}
	// Somebody wants them all, and then it stays so.
	for _, id := range []model.ID{e.named("a.tif"), e.named("b.tif")} {
		if status, code := e.As(anna).JSON("POST", "/documents/"+string(id)+"/reprocess", nil, nil); status != 200 {
			t.Fatal(status, code)
		}
	}
	e.WaitForJobs()
	if n := read(); n != 12 {
		t.Errorf("%d of 12 pages after all", n)
	}
	if n := e.count(`select count(*) from documents where processing_error is not null`); n != 0 {
		t.Errorf("%d documents still have a problem", n)
	}
	// A folder that somebody has scanned is read as it is.
	if d := e.add(anna, "ordner.tif", manyPages(t, 402, limit+5)); d.Processing != nil || read() != 12+limit+5 {
		t.Errorf("%+v, %d pages", d.Processing, read())
	}
}

// To look at pages takes time, too.
func TestPagesOfAMailThatAreLookedAt(t *testing.T) {
	t.Parallel()
	e := start(t, without, limited(ingest.Limits{LookedAt: 3}))
	anna := e.User("Anna")
	e.mail(anna.Tenant, letterWith("m1", "Anbei.", attached(t, "leer.pdf", textPDF(make([]string, 5)...)), attached(t, "text.pdf", textPDF(letter, letter, letter, letter, letter))))
	problem := func(name string) string {
		return dbtest.Get[string](e.Env, `select coalesce(processing_error, '') from documents where id = $1`, e.named(name))
	}
	if got := problem("leer.pdf"); got != "pages_left" {
		t.Errorf("empty pages: %q", got)
	}
	if got := problem("text.pdf"); got != "" {
		t.Errorf("pages with text need no look: %q", got)
	}
}

// Blank pages cost nothing, also as a picture.
func TestBlankPicturesAreNotRead(t *testing.T) {
	t.Parallel()
	e := start(t, configure(withMistral))
	anna := e.User("Anna")
	e.allow(anna, true)
	e.mail(anna.Tenant, letterWith("m1", "Anbei.", attached(t, "leer.png", blank(t, 900, 1200)), attached(t, "voll.png", photo(t, 300, 400))))
	if n := e.count(`select count(*) from pages where source = 'mistral_ocr'`); n != 1 {
		t.Errorf("%d pages were read, want only the one with something on it", n)
	}
	if n := e.count(`select count(*) from documents where processing_error is not null`); n != 0 {
		t.Errorf("%d documents have a problem", n)
	}
}

func blank(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewGray(image.Rect(0, 0, w, h))
	for i := range img.Pix {
		img.Pix[i] = 0xff
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// manyPages is a TIFF whose pages are all the same picture.
func manyPages(t *testing.T, side, n int) []byte {
	t.Helper()
	img := image.NewGray(image.Rect(0, 0, side, side))
	for i := range img.Pix {
		img.Pix[i] = 0xff
		if i%side < side/4 && i/side < side/4 { // enough not to be blank, and quick to recognize
			img.Pix[i] = 0
		}
	}
	var one bytes.Buffer
	if err := tiff.Encode(&one, img, &tiff.Options{Compression: tiff.Deflate}); err != nil {
		t.Fatal(err)
	}
	b, le := one.Bytes(), binary.LittleEndian
	at := int(le.Uint32(b[4:]))
	end := at + 2 + 12*int(le.Uint16(b[at:]))
	dir := bytes.Clone(b[at : end+4])
	for range n - 1 {
		le.PutUint32(b[end:], uint32(len(b))) //nolint:gosec // small
		end = len(b) + len(dir) - 4
		b = append(b, dir...)
	}
	return b
}
