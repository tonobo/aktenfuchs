package ingest_test

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"image"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/text/encoding/charmap"

	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/einvoice/sample"
	"aktenfuchs/internal/fakeai"
	"aktenfuchs/internal/ingest"
	"aktenfuchs/internal/model"
)

func problem(d model.DocumentDetail) string {
	if d.Processing == nil {
		return ""
	}
	return d.Processing.Error
}

func (e *env) content(p dbtest.Person, id model.ID, kind string) []byte {
	e.t.Helper()
	resp := e.As(p).Request("GET", "/documents/"+string(id)+"/content/"+kind, nil, nil)
	defer func() { _ = resp.Body.Close() }()
	var b bytes.Buffer
	if _, err := b.ReadFrom(resp.Body); err != nil || resp.StatusCode != http.StatusOK {
		e.t.Fatalf("%s: %d %v", kind, resp.StatusCode, err)
	}
	return b.Bytes()
}

func encrypted(t *testing.T, data []byte, password string) []byte {
	t.Helper()
	in, out := filepath.Join(t.TempDir(), "in.pdf"), filepath.Join(t.TempDir(), "out.pdf")
	if err := os.WriteFile(in, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if b, err := exec.CommandContext(t.Context(), "qpdf", in, "--encrypt", password, "owner", "256", "--", out).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, b)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Review Focus 2.
func TestFilesThatCannotBeRead(t *testing.T) {
	t.Parallel()
	e := start(t)
	anna := e.User("Anna")
	for name, c := range map[string]struct {
		data []byte
		want string
	}{
		"kaputt.pdf": {[]byte("%PDF-1.7\nnichts als Unsinn"), model.ProblemPDFBroken},
		"leer.pdf":   {textPDF(), model.ProblemEmpty},
		"geheim.pdf": {encrypted(t, textPDF(letter), "hase"), model.ProblemPDFEncrypted},
		"foto.jpg":   {[]byte("\xFF\xD8\xFF\xE0\x00\x10JFIF abgeschnitten"), model.ProblemPDFBroken},
	} {
		d := e.add(anna, name, c.data)
		if d.Status != model.StatusInbox || problem(d) != c.want || e.roles(d.ID) != "original1" {
			t.Errorf("%s: %s %+v %s", name, d.Status, d.Processing, e.roles(d.ID))
		}
		if !bytes.Equal(e.content(anna, d.ID, "original"), c.data) {
			t.Errorf("%s: the original has changed", name)
		}
	}
	if d := e.add(anna, "gut.pdf", textPDF(letter)); d.Processing != nil {
		t.Errorf("the queue stands still: %+v", d.Processing)
	}
	if n := e.count(`select count(*) from jobs where state = 'dead'`); n != 0 {
		t.Errorf("%d dead jobs", n)
	}
}

func TestPasswordLater(t *testing.T) {
	t.Parallel()
	e := start(t)
	anna := e.User("Anna")
	d := e.add(anna, "geheim.pdf", encrypted(t, textPDF(letter), "hase"))
	e.sweep()
	e.WaitForJobs()
	if e.count(`select count(*) from jobs where kind = 'process'`) > 1 {
		t.Error("tried again without a new password")
	}
	if status, code := e.As(anna).JSON("POST", "/pdf-passwords", map[string]any{"tenantId": anna.Tenant, "label": "Bank", "password": "hase"}, nil); status >= 300 {
		t.Fatal(status, code)
	}
	e.sweep()
	e.WaitForJobs()
	if d = e.get(anna, d.ID); d.Processing != nil || facts(d)["gross"] != "119.00" || e.roles(d.ID) != "archive1 original1 thumbnail1" {
		t.Errorf("%+v %v %s", d.Processing, facts(d), e.roles(d.ID))
	}
	if bytes.Contains(e.content(anna, d.ID, "archive"), []byte("/Encrypt")) {
		t.Error("the archive file is still encrypted")
	}
}

// Review Focus 1.
func TestPhotoWithRotation(t *testing.T) {
	t.Parallel()
	e := start(t)
	anna := e.User("Anna")
	img, err := fakeai.ScanImage(letter, 3) // as the sensor saw it
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	photo := append([]byte("\xFF\xD8\xFF\xE1\x00\x22Exif\x00\x00MM\x00*\x00\x00\x00\x08\x00\x01\x01\x12\x00\x03\x00\x00\x00\x01\x00\x06\x00\x00\x00\x00\x00\x00"), b.Bytes()[2:]...)
	for _, policy := range []string{"none", "standard"} {
		p := anna
		if policy == "standard" {
			p = e.User("Ben")
		}
		d := e.add(p, "IMG_2041.JPG", photo, "aiPolicy", policy, "source", "camera")
		if d.Processing != nil || e.roles(d.ID) != "archive1 original1 thumbnail1" || !strings.Contains(e.text(d.ID), "Stadtwerke") {
			t.Errorf("%+v %s %.100q", d.Processing, e.roles(d.ID), e.text(d.ID))
		}
		c, err := jpeg.DecodeConfig(bytes.NewReader(e.content(p, d.ID, "thumbnail")))
		if err != nil || c.Width >= c.Height {
			t.Errorf("thumbnail %dx%d, %v", c.Width, c.Height, err)
		}
		if d.PageCount != 1 || d.Source.Kind != model.SourceCamera {
			t.Errorf("%d pages, %s", d.PageCount, d.Source.Kind)
		}
	}
}

func TestPagesOfDifferentKinds(t *testing.T) {
	t.Parallel()
	e := start(t)
	anna := e.User("Anna")
	dir := t.TempDir()
	garbage := strings.Repeat("Vwdgwzhunh Pxvwhukdxvhq Jpek Uhfkqxqj qxpphu Vwurp Yhuwudj Ehwudj Nxqgh Vhkw Phlvwhu Zhunh Gdwxp\n", 8)
	parts := map[string][]byte{"text": textPDF(letter), "scan": scanned(t, "Zweite Seite mit Zählerstand 48213"), "blank": textPDF(""), "garbage": textPDF(garbage)}
	args := []string{"--empty", "--pages"}
	for _, name := range []string{"text", "scan", "blank", "garbage"} {
		p := filepath.Join(dir, name+".pdf")
		if err := os.WriteFile(p, parts[name], 0o600); err != nil {
			t.Fatal(err)
		}
		args = append(args, p)
	}
	out := filepath.Join(dir, "out.pdf")
	if b, err := exec.CommandContext(t.Context(), "qpdf", append(args, "--", out)...).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, b)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	d := e.add(anna, "gemischt.pdf", data)
	got := dbtest.Get[string](e.Env, `select string_agg(source, ' ' order by n) from pages where document_id = $1`, d.ID)
	if got != "pdf_text mistral_ocr pdf_text mistral_ocr" {
		t.Errorf("sources %s", got)
	}
	if text := e.text(d.ID); !strings.Contains(text, "48213") || !strings.Contains(text, "4711") {
		t.Errorf("text %q", text)
	}
	if n := len(e.fake.Requests("ocr")); n != 1 || e.fake.Saw(string(parts["text"][:8])) {
		t.Errorf("%d requests", n)
	}
}

// A long scan is read in batches. When one fails, those before it stay.
func TestLongScanGoesOnWhereItWas(t *testing.T) {
	t.Parallel()
	e := start(t, func(o *apptest.Options) { o.Modules[len(o.Modules)-1] = ingest.RegisterWithBatch(1) })
	anna := e.User("Anna")
	img, err := fakeai.ScanImage("Seite eines langen Vertrags", 0)
	if err != nil {
		t.Fatal(err)
	}
	data, err := fakeai.ImagePDF(img, img, img)
	if err != nil {
		t.Fatal(err)
	}
	// Storing the second page fails once, as if the process had died there.
	e.Exec(`create sequence crash_seq`)
	e.Exec(`grant usage on crash_seq to public`)
	e.Exec(`create function crash() returns trigger language plpgsql as $$ begin
		if new.n = 2 and nextval('crash_seq') = 1 then raise exception 'crash'; end if; return new; end $$`)
	e.Exec(`create trigger crash before insert on pages for each row execute function crash()`)
	d := e.add(anna, "vertrag.pdf", data)
	if n := e.count(`select count(*) from pages where document_id = $1 and source = 'mistral_ocr' and text like '%Vertrags%'`, d.ID); n != 3 || d.PageCount != 3 || d.Processing != nil {
		t.Errorf("%d pages with text of %d, %+v", n, d.PageCount, d.Processing)
	}
	if n := len(e.fake.Requests("ocr")); n != 4 {
		t.Errorf("%d requests, want 3 and the second page once more", n)
	}
}

func TestEInvoice(t *testing.T) {
	t.Parallel()
	e := start(t)
	anna := e.User("Anna")
	data, err := sample.ZUGFeRD(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	d := e.add(anna, "rechnung.pdf", data)
	if !d.HasEInvoice || e.roles(d.ID) != "archive1 original1 rendered1 thumbnail1" {
		t.Errorf("%v %s", d.HasEInvoice, e.roles(d.ID))
	}
	for _, f := range d.Facts {
		if f.Key == model.FactGross && f.Source != model.FactFromEInvoice {
			t.Errorf("%+v", f)
		}
	}
	x := e.add(anna, "xrechnung.xml", sample.XML("xrechnung-ubl.xml"))
	if !x.HasEInvoice || e.roles(x.ID) != "original1 rendered1" || facts(x)["gross"] == "" || x.Correspondent == nil {
		t.Errorf("%+v %s", x.Document, e.roles(x.ID))
	}
	// An XML that only looks like an invoice blocks nothing.
	broken, err := sample.PDF(t.Context(), "factur-x.xml", []byte("<rsm:CrossIndustryInvoice"))
	if err != nil {
		t.Fatal(err)
	}
	if d := e.add(anna, "defekt.pdf", broken); d.Status != model.StatusInbox || d.HasEInvoice || problem(d) != "" {
		t.Errorf("%+v %+v", d.Document, d.Processing)
	}
}

// Money that comes back is negative, whoever has read it.
func TestCreditNotes(t *testing.T) {
	t.Parallel()
	e := start(t)
	anna := e.User("Anna")
	gift := strings.NewReplacer("Stromrechnung 2025", "Gutschrift", "Gesamtbetrag", "Gesamtbetrag der Gutschrift").Replace(letter)
	for name, data := range map[string][]byte{"ubl.xml": sample.XML("ubl-creditnote.xml"), "cii.xml": sample.XML("xrechnung-cii-creditnote.xml"), "brief.pdf": textPDF(gift)} {
		d := e.add(anna, name, data)
		f := facts(d)
		for _, k := range []string{"gross", "net", "tax"} {
			if !strings.HasPrefix(f[k], "-") {
				t.Errorf("%s: %s is %q", name, k, f[k])
			}
		}
		if n := e.count(`select count(*) from deadlines where document_id = $1 and kind = 'due'`, d.ID); n != 0 {
			t.Errorf("%s is due", name)
		}
	}
	if d := e.add(anna, "rechnung.pdf", textPDF(letter)); facts(d)["gross"] != "119.00" || facts(d)["net"] != "100.00" {
		t.Errorf("an invoice: %v", facts(d))
	}
}

func docx(t *testing.T, text string) []byte {
	t.Helper()
	return zipped(t, [][2]string{
		{"[Content_Types].xml", `<?xml version="1.0"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"/>`},
		{"word/document.xml", `<?xml version="1.0"?><w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body><w:p><w:r><w:t>` + text + `</w:t></w:r></w:p></w:body></w:document>`},
	})
}

func zipped(t *testing.T, files [][2]string) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for _, f := range files {
		h := &zip.FileHeader{Name: f[0], Method: zip.Deflate}
		if strings.HasPrefix(f[0], "cp850:") {
			name, err := charmap.CodePage850.NewEncoder().String(f[0][6:])
			if err != nil {
				t.Fatal(err)
			}
			h.Name, h.NonUTF8 = name, true
		}
		p, err := w.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := p.Write([]byte(f[1])); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestOffice(t *testing.T) {
	t.Parallel()
	made := textPDF("Protokoll der Eigentümerversammlung")
	gotenberg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f, h, err := r.FormFile("files")
		if err != nil || r.URL.Path != "/forms/libreoffice/convert" || strings.Contains(h.Filename, "Protokoll") {
			t.Errorf("%s %v %v", r.URL.Path, h, err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_ = f.Close()
		_, _ = w.Write(made)
	}))
	defer gotenberg.Close()
	with := start(t, configure(func(c *config.Config) { c.GotenbergURL = gotenberg.URL }))
	anna := with.User("Anna")
	d := with.add(anna, "Protokoll.docx", docx(t, "Protokoll der Eigentümerversammlung"))
	if problem(d) != "" || with.roles(d.ID) != "archive1 original1 thumbnail1" || !strings.Contains(with.text(d.ID), "Protokoll") {
		t.Errorf("%+v %s %q", d.Processing, with.roles(d.ID), with.text(d.ID))
	}

	bare := start(t)
	ben := bare.User("Ben")
	d = bare.add(ben, "Protokoll.docx", docx(t, "Protokoll der Eigentümerversammlung"))
	if problem(d) != "" || bare.roles(d.ID) != "original1" || !strings.Contains(bare.text(d.ID), "Eigentümerversammlung") {
		t.Errorf("%+v %s %q", d.Processing, bare.roles(d.ID), bare.text(d.ID))
	}
	old := append([]byte("\xD0\xCF\x11\xE0\xA1\xB1\x1A\xE1"), make([]byte, 600)...)
	if d = bare.add(ben, "alt.doc", old); problem(d) != model.ProblemUnsupported || d.Status != model.StatusInbox {
		t.Errorf("%+v", d.Processing)
	}
}

func TestZip(t *testing.T) {
	t.Parallel()
	e := start(t)
	anna := e.User("Anna")
	data := zipped(t, [][2]string{
		{"cp850:Belege/Gebühren.txt", "Die Gebühren für den Garten"}, {"../../etc/Rechnung Mai.pdf", string(textPDF(letter))},
		{"__MACOSX/._Rechnung.pdf", "x"}, {".DS_Store", "x"}, {"programm.exe", "MZ\x00\x01"},
	})
	items, _ := e.upload(anna, nil, file{"belege.zip", data})
	if len(items) != 1 || items[0].DocumentID == "" {
		t.Fatal(items)
	}
	e.WaitForJobs()
	names := dbtest.Get[string](e.Env, `select string_agg(filename, '|' order by filename) from document_files where role = 'original'`)
	if names != "belege.zip|Gebühren.txt|Rechnung Mai.pdf" {
		t.Errorf("names %s", names)
	}
	small := start(t, configure(func(c *config.Config) { c.MaxUpload = 100 << 10 }))
	ben := small.User("Ben")
	items, _ = small.upload(ben, nil, file{"bombe.zip", zipped(t, [][2]string{{"a.txt", strings.Repeat("a", 5<<20)}})}, file{"leer.zip", zipped(t, [][2]string{{"x.exe", "MZ\x00"}})})
	if items[0].Error != "too_large" || items[1].Error != model.ProblemUnsupported || small.count(`select count(*) from documents`) != 0 {
		t.Errorf("%+v", items)
	}
}

func b64(b []byte) string {
	s := base64.StdEncoding.EncodeToString(b)
	var out strings.Builder
	for len(s) > 76 {
		out.WriteString(s[:76] + "\r\n")
		s = s[76:]
	}
	return out.String() + s + "\r\n"
}

func pngOf(t *testing.T, w, h int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewGray(image.Rect(0, 0, w, h))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

const mailHead = "Received: from mail.example.org by mx.example.org\r\nFrom: =?utf-8?q?Stadtwerke_M=C3=BCsterhausen?= <rechnung@stadtwerke.example>\r\nTo: anna@example.org\r\n" +
	"Subject: =?iso-8859-1?Q?Ihre_Geb=FChren?=\r\nMessage-ID: <a1@example.org>\r\nDate: Sat, 14 Mar 2026 09:30:00 +0100\r\nMIME-Version: 1.0\r\n"

func mixed(parts ...string) []byte {
	return []byte(mailHead + "Content-Type: multipart/mixed; boundary=XX\r\n\r\n--XX\r\n" + strings.Join(parts, "\r\n--XX\r\n") + "\r\n--XX--\r\n")
}

func part(contentType, extra string, data []byte) string {
	return "Content-Type: " + contentType + "\r\nContent-Transfer-Encoding: base64\r\n" + extra + "\r\n" + b64(data)
}

func TestMailWithAttachments(t *testing.T) {
	t.Parallel()
	e := start(t)
	anna := e.User("Anna")
	inner := "From: x@example.org\r\nSubject: Alter Vertrag\r\nDate: Mon, 2 Feb 2026 10:00:00 +0100\r\nMIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=YY\r\n\r\n--YY\r\nContent-Type: text/plain\r\n\r\nanbei\r\n--YY\r\n" +
		part("application/pdf", "Content-Disposition: attachment; filename=\"Vertrag.pdf\"\r\n", textPDF("Der Vertrag über die Wohnung im Lindenweg")) + "\r\n--YY--\r\n"
	raw := mixed(
		"Content-Type: text/html; charset=utf-8\r\n\r\n<p>anbei die Rechnung <img src=\"cid:logo\"></p>",
		part("image/png; name=logo.png", "Content-ID: <logo>\r\nContent-Disposition: inline; filename=logo.png\r\n", pngOf(t, 300, 80)),
		part("application/octet-stream", "Content-Disposition: attachment; filename*=UTF-8''Geb%C3%BChren%20M%C3%A4rz.pdf\r\n", textPDF(letter)),
		"Content-Type: message/rfc822\r\nContent-Disposition: attachment\r\n\r\n"+inner,
		part("text/calendar; name=termin.ics", "Content-Disposition: attachment; filename=termin.ics\r\n", []byte("BEGIN:VCALENDAR\r\nEND:VCALENDAR")),
		part("application/zip; name=belege.zip", "Content-Disposition: attachment; filename=belege.zip\r\n", zipped(t, [][2]string{{"Quittung Zaun.txt", "Quittung über den Zaun"}})),
		part("image/heic; name=foto.heic", "Content-Disposition: attachment; filename=foto.heic\r\n", []byte("\x00\x00\x00\x18ftypheic\x00\x00\x00\x00mif1heic")),
		part("application/ms-tnef; name=winmail.dat", "Content-Disposition: attachment; filename=winmail.dat\r\n", tnef("Anlage Ölheizung.pdf", textPDF("Die Wartung der Heizung ist fällig"))),
	)
	r := model.IngestRequest{Tenant: anna.Tenant, Source: model.Source{Kind: model.SourceMail}, Files: []model.IngestFile{{Name: "x.eml", MIME: "message/rfc822", Data: bytes.NewReader(raw)}}}
	res := e.ingest(anna.Tenant, r)
	e.WaitForJobs()
	names := dbtest.Get[string](e.Env, `select string_agg(filename, '|' order by filename) from document_files where role = 'original'`)
	if names != "Anlage Ölheizung.pdf|foto.heic|Gebühren März.pdf|Quittung Zaun.txt|Vertrag.pdf|x.eml" { // the last one because of the calendar
		t.Errorf("names %s", names)
	}
	d := e.get(anna, res.Items[0].DocumentID)
	if d.Source.From != "Stadtwerke Müsterhausen <rechnung@stadtwerke.example>" || d.Source.Subject != "Ihre Gebühren" || d.Source.MessageID != "a1@example.org" {
		t.Errorf("source %+v", d.Source)
	}
	// A photo that cannot be read is not lost silently.
	photo := dbtest.Get[model.ID](e.Env, `select document_id from document_files where filename = 'foto.heic'`)
	if d := e.get(anna, photo); problem(d) != model.ProblemUnsupported || d.Status != model.StatusInbox {
		t.Errorf("photo: %s %+v", d.Status, d.Processing)
	}
	// Fetched again.
	r.Files[0].Data = bytes.NewReader(raw)
	if again := e.ingest(anna.Tenant, r); again.Items[0].DuplicateOf != d.ID || e.count(`select count(*) from documents`) != 6 || e.count(`select count(*) from document_origins`) != 6 {
		t.Errorf("%+v", again)
	}
}

func TestMailIsTheDocument(t *testing.T) {
	t.Parallel()
	e := start(t)
	anna := e.User("Anna")
	body := `<html><head><style>body{background:url(http://track.example/x.png)}</style></head><body onload="evil()"><p style="color:red;background-image:url(http://track.example/y)">Ihre Rechnung für März steht zum Download bereit.</p>
<script>alert(1)</script><img src="http://track.example/pixel.gif" alt="Logo"><a href="javascript:evil()">hier</a>
<a href="https://portal.stadtwerke.example/rechnung/4711">Rechnung herunterladen</a> <a href="https://www.stadtwerke.example/impressum">Impressum</a><iframe src="http://x.example"></iframe></body></html>`
	raw := func(transport string) []byte {
		return []byte("X-Transport: " + transport + "\r\n" + mailHead + "Content-Type: text/html; charset=utf-8\r\n\r\n" + body)
	}
	send := func(transport string) model.UploadResult {
		return e.ingest(anna.Tenant, model.IngestRequest{Tenant: anna.Tenant, Source: model.Source{Kind: model.SourceMail},
			Files: []model.IngestFile{{Name: "Ihre Gebühren.eml", MIME: "message/rfc822", Data: bytes.NewReader(raw(transport))}}}).Items[0]
	}
	first := send("a")
	e.WaitForJobs()
	d := e.get(anna, first.DocumentID)
	if !d.MissingAttachment || e.roles(d.ID) != "original1 rendered1" || d.DocDate == nil || *d.DocDate != "2026-03-14" {
		t.Errorf("%+v %s", d.Document, e.roles(d.ID))
	}
	link := ""
	for _, l := range d.Links {
		if l.Kind == model.LinkURL {
			link += l.URL + " " + l.Title
		}
	}
	if link != "https://portal.stadtwerke.example/rechnung/4711 portal.stadtwerke.example – Rechnung herunterladen" {
		t.Errorf("link %q", link)
	}
	html := string(e.content(anna, d.ID, "rendered"))
	for _, bad := range []string{"<script", "evil", "track.example", "<iframe", "onload", "javascript"} {
		if strings.Contains(html, bad) {
			t.Errorf("%s in the page", bad)
		}
	}
	if !strings.Contains(html, "color:red") || !strings.Contains(html, "Ihre Gebühren") {
		t.Errorf("page %s", html)
	}
	if second := send("b"); second.DuplicateOf != d.ID {
		t.Errorf("the same mail with other headers: %+v", second)
	}
}

func TestOddCharsets(t *testing.T) {
	t.Parallel()
	e := start(t)
	anna := e.User("Anna")
	latin, err := charmap.Windows1252.NewEncoder().String("Grüße aus der Straße, 5 € für Öl")
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{
		"a.txt": []byte(latin), "b.txt": append([]byte("\xFF\xFE"), utf16le("Grüße aus der Straße, 5 € für Öl")...),
		"c.eml": []byte(mailHead + "Content-Type: text/plain; charset=windows-1252\r\n\r\n" + latin),
		"d.eml": []byte(strings.Replace(mailHead, "a1@", "a2@", 1) + "Content-Type: text/plain; charset=x-unbekannt\r\n\r\n" + latin),
	} {
		if d := e.add(anna, name, data); !strings.Contains(e.text(d.ID), "Grüße aus der Straße, 5 € für Öl") {
			t.Errorf("%s: %q", name, e.text(d.ID))
		}
	}
	if d := e.add(anna, "..\\..\\böse\u202Etxt.exe.txt", []byte("Ein Text über Bäume")); strings.ContainsAny(d.Title, "\\\u202E\x00") {
		t.Errorf("title %q", d.Title)
	}
}

func utf16le(s string) (b []byte) {
	for _, r := range s {
		b = append(b, byte(r), byte(r>>8))
	}
	return b
}

// tnef packs a file as Outlook does.
func tnef(name string, data []byte) []byte {
	le32 := func(n int) []byte { return []byte{byte(n), byte(n >> 8), byte(n >> 16), byte(n >> 24)} }
	out := []byte("\x78\x9F\x3E\x22\x01\x00")
	attribute := func(id int, content []byte) {
		out = append(out, 2)
		out = append(append(append(append(out, le32(id)...), le32(len(content))...), content...), 0, 0)
	}
	attribute(0x00069002, make([]byte, 14))
	attribute(0x00018010, []byte("ANLAGE~1.PDF\x00"))
	attribute(0x0006800F, data)
	long := append(utf16le(name), 0, 0)
	props := append(le32(1), 0x1F, 0, 0x07, 0x37)
	props = append(append(append(props, le32(1)...), le32(len(long))...), long...)
	for len(props)%4 != 0 {
		props = append(props, 0)
	}
	attribute(0x00069005, props)
	return out
}

// Nobody has set up a provider. Everything works except the questions, and
// they are made up for once there is one.
func TestWithoutAnyProvider(t *testing.T) {
	t.Parallel()
	e := start(t, without)
	anna := e.User("Anna")
	d := e.add(anna, "scan.pdf", scanned(t, letter))
	if d.Status != model.StatusInbox || d.Processing != nil || !strings.Contains(e.text(d.ID), "Stadtwerke") || d.DocDate == nil {
		t.Errorf("%+v %+v", d.Document, d.Processing)
	}
	e.sweep()
	if n := e.count(`select count(*) from jobs where kind in ('classify', 'embed')`); n != 0 {
		t.Errorf("%d jobs for a provider that does not exist", n)
	}
	e.fake.Configure(e.App.Config)
	e.sweep()
	if n := e.count(`select count(*) from jobs where kind = 'classify'`); n != 1 {
		t.Errorf("%d jobs with a provider", n)
	}
}

// An import brings one document per file, whatever is in it.
func TestPresetVariants(t *testing.T) {
	t.Parallel()
	e := start(t)
	anna := e.User("Anna")
	mail := mixed("Content-Type: text/plain\r\n\r\nanbei", part("application/pdf", "Content-Disposition: attachment; filename=a.pdf\r\n", textPDF(letter)))
	bring := func(name string, data []byte, p model.Preset) model.DocumentDetail {
		res := e.ingest(anna.Tenant, model.IngestRequest{Tenant: anna.Tenant, Source: model.Source{Kind: model.SourceImport},
			Files: []model.IngestFile{{Name: name, Data: bytes.NewReader(data)}}, Preset: &p})
		e.WaitForJobs()
		return e.get(anna, res.Items[0].DocumentID)
	}
	if d := bring("brief.eml", mail, model.Preset{Title: "Mail"}); d.Title != "Mail" || e.roles(d.ID) != "original1 rendered1" || e.count(`select count(*) from documents`) != 1 {
		t.Errorf("mail: %+v %s", d.Document, e.roles(d.ID))
	}
	if d := bring("foto.heic", []byte("\x00\x00\x00\x18ftypheic\x00\x00\x00\x00mif1heic"), model.Preset{Title: "Foto"}); problem(d) != model.ProblemUnsupported {
		t.Errorf("without a PDF: %+v", d.Processing)
	}
	d := bring("foto2.heic", []byte("\x00\x00\x00\x18ftypheic\x00\x00\x00\x01mif1heic"),
		model.Preset{Title: "Foto 2", ArchivePDF: bytes.NewReader(textPDF(letter)), Pages: []string{"Text von früher"}, Filed: true})
	if d.Processing != nil || e.roles(d.ID) != "archive1 original1 thumbnail1" || e.text(d.ID) != "Text von früher" || d.Status != model.StatusFiled {
		t.Errorf("with a PDF: %+v %+v %s %q", d.Document, d.Processing, e.roles(d.ID), e.text(d.ID))
	}
	if n := len(e.fake.Requests("chat")); n != 0 {
		t.Errorf("asked %d times without Classify", n)
	}
}
