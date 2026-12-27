package ingest

import (
	"archive/zip"
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"aktenfuchs/internal/ingest/clean"
	"aktenfuchs/internal/model"
)

func TestAmount(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"1234.5": "1234.5", "1.234,56": "1234.56", "1,234.56": "1234.56", "1 234,56 €": "1234.56", "EUR 12,00": "12.00", "12,50-": "-12.50",
		"1.234.567,89": "1234567.89", "1'250.00 CHF": "1250.00", "$5.10": "5.10", "1.234": "1.234", "89.905": "89.905", "abc": "", "": "", "1,2,3": "", "12345678901234": "", "NaN": "", "1e9": "",
	} {
		if got, ok := clean.Amount(in, ""); ok != (want != "") || ok && got != want {
			t.Errorf("%q: %q %v, want %q", in, got, ok, want)
		}
	}
}

func TestDecimalOrThousands(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ value, text, want string }{
		{"89.905", "Menge 89,905 l zu 1,799 EUR, gesamt 161,74 EUR", "89.905"}, {"89.905", "", "89.905"}, {"89.905", "Total 89.905 l, 161.74 EUR", "89.905"},
		{"1.234", "Summe 1.234,00 EUR", "1234"}, {"-1.234", "Summe 1.234,00 EUR", "-1234"}, {"1.234", "Kaufpreis 1.234 EUR, Porto 4,90 EUR", "1234"},
		{"1.234", "Nr. 21.234,00 und 1.234.567,00 EUR", "1.234"}, {"0.125", "0.125 kg, 4,90 EUR", "0.125"}, {"1.234.567", "", "1234567"},
	} {
		if got, _ := clean.Amount(c.value, c.text); got != c.want {
			t.Errorf("%s in %q: %s, want %s", c.value, c.text, got, c.want)
		}
	}
	f, ok := clean.Fact(model.Fact{Key: model.FactGross, Type: model.FactMoney, Value: "89.905", Currency: "EUR", Source: model.FactFromEInvoice}, "")
	if !ok || f.Value != "89.905" {
		t.Errorf("e-invoice: %+v", f)
	}
}

func TestDateInText(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]bool{
		"zahlbar bis 01.04.2026": true, "bis zum 1.4.26": true, "due 2026-04-01": true, "due April 1st, 2026": true, "due 1 April 2026": true, "bis 1. April 2026": true,
		"due 04/01/2026": true, "due 01/04/2026": true, "ab April 2026": true, "ab 04/2026": true, "zahlbar in 14 Tagen, 2026": false, "bis 02.04.2026": false, "April 2025": false,
	} {
		if got := dateInText("2026-04-01", text); got != want {
			t.Errorf("%q: %v", text, got)
		}
	}
	if !dateInText("2026-12-31", "Laufzeit bis Dezember 2026") || dateInText("2026-12-15", "Laufzeit bis Dezember 2026") {
		t.Error("a month stands for its first and last day")
	}
}

func TestTextIsLimited(t *testing.T) {
	t.Parallel()
	size := 0
	for _, p := range paginate(strings.Repeat("Zeile mit Text\n", 2<<20)) {
		size += len(p)
	}
	if size > maxOfficeText || size < maxOfficeText/2 {
		t.Errorf("%d bytes", size)
	}
}

func packed(t *testing.T, files ...string) *spooled {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for i := 0; i < len(files); i += 2 {
		h := &zip.FileHeader{Name: files[i], Method: zip.Deflate}
		if files[i] == "mimetype" {
			h.Method = zip.Store
		}
		w, err := z.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(files[i+1]))
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return inMemory(b.Bytes())
}

func TestOfficeFilesLoadNothing(t *testing.T) {
	t.Parallel()
	const types = `<?xml version="1.0"?><Types/>`
	field := func(parts ...string) string {
		s := `<w:document xmlns:w="w"><w:r><w:fldChar w:fldCharType="begin"/></w:r>`
		for _, p := range parts {
			s += `<w:r><w:instrText>` + p + `</w:instrText></w:r>`
		}
		return s + `<w:r><w:fldChar w:fldCharType="end"/></w:r></w:document>`
	}
	odf := func(body string) *spooled {
		return packed(t, "mimetype", "application/vnd.oasis.opendocument.text", "content.xml", body)
	}
	inner, err := packed(t, "word/_rels/document.xml.rels", `<Relationships><Relationship Id="r1" Type="x/image" TargetMode="External" Target="http://intern.example/a"/></Relationships>`).bytes()
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		file    *spooled
		refused bool
		keeps   string
	}{
		"picture": {file: packed(t, "[Content_Types].xml", types, "word/_rels/document.xml.rels",
			`<Relationships><Relationship Id="r1" Type="x/image" Target="http://intern.example/a" TargetMode="External"/><Relationship Id="r2" Type="x/image" Target="../media/a.png"/></Relationships>`), keeps: `Target="../media/a.png"`},
		"escaped address":   {file: packed(t, "word/_rels/document.xml.rels", `<Relationships><Relationship Id='r1' Type='x/image' Target = 'ht&#116;p://intern.example/a'/></Relationships>`), keeps: "r1"},
		"UNC template":      {file: packed(t, "word/_rels/settings.xml.rels", `<Relationships><Relationship Id="r1" Type="x/attachedTemplate" Target="\\\\intern.example\\a" TargetMode="External"/></Relationships>`), keeps: "r1"},
		"hyperlink":         {file: packed(t, "word/_rels/document.xml.rels", `<Relationships><Relationship Id="r1" Type="x/hyperlink" Target="https://shop.example/" TargetMode="External"/></Relationships>`), keeps: "https://shop.example/"},
		"VML":               {file: packed(t, "word/document.xml", `<w><v:imagedata src="http://intern.example/a" o:title="x"/></w>`), keeps: `o:title="x"`},
		"field":             {file: packed(t, "word/document.xml", field(`INCLUDE`, `PICTURE "http://intern.example/a"`)), refused: true},
		"simple field":      {file: packed(t, "word/document.xml", `<w:fldSimple w:instr="IncludeText &quot;http://intern.example/a&quot;"/>`), refused: true},
		"harmless field":    {file: packed(t, "word/document.xml", field(` HYPER`, `LINK "https://shop.example/hidden" `)), keeps: "shop.example"},
		"page as a part":    {file: packed(t, "word/_rels/document.xml.rels", `<Relationships><Relationship Id="r1" Type="x/aFChunk" Target="a.html"/></Relationships>`), refused: true},
		"formula":           {file: packed(t, "xl/worksheets/sheet1.xml", `<s><c><f>WEB<!-- -->SERVICE("http://intern.example/a")</f></c></s>`), refused: true},
		"formula with link": {file: packed(t, "xl/worksheets/sheet1.xml", `<s><c><f>HYPERLINK("https://shop.example/","Laden")</f></c></s>`), keeps: "shop.example"},
		"UTF-16":            {file: packed(t, "word/document.xml", "\xFF\xFE<\x00a\x00/\x00>\x00"), refused: true},
		"no UTF-16 mark":    {file: packed(t, "word/main.dat", "\x00<\x00a\x00>\x00h\x00t\x00t\x00p"), refused: true},
		"other end first":   {file: packed(t, "word/main.dat", "<\x00a\x00>\x00h\x00t\x00t\x00p\x00"), refused: true},
		"UTF-32":            {file: packed(t, "word/main.dat", "\x00\x00\x00<\x00\x00\x00a"), refused: true},
		"unknown encoding":  {file: packed(t, "word/main.dat", "\x4C\x6F\xA7\x94 http://intern.example/a")},
		"not a picture":     {file: packed(t, "word/document.xml", `GIF89a<w><v:imagedata src="http://intern.example/a" o:title="x"/></w>`), keeps: `o:title="x"`},
		"printer settings":  {file: packed(t, "xl/printerSettings/printerSettings1.bin", "\\\x00\\\x00intern.example\x00\x01", "xl/workbook.xml", "<w/>"), keeps: "<w/>"},
		"saved web page":    {file: packed(t, "word/a.mht", "MIME-Version: 1.0\r\nContent-Location: http://intern.example/a\r\n\r\nPGltZz4="), keeps: ""},
		"photo":             {file: packed(t, "word/media/a.jpg", "\xFF\xD8\xFF\xE0\x00<\x00a"), keeps: "\xFF\xD8\xFF\xE0\x00<\x00a"},
		"entity":            {file: packed(t, "word/document.xml", `<!DOCTYPE a [<!ENTITY x "http://intern.example/a">]><a src="&x;"/>`), refused: true},
		"SVG":               {file: packed(t, "word/media/a.svg", `<svg><image xlink:href="http://intern.example/a"/><use href="#b"/></svg>`), keeps: `href="#b"`},
		"file in a file":    {file: packed(t, "word/embeddings/a.docx", string(inner))},
		"same name twice":   {file: packed(t, "word/document.xml", "<a/>", "word/document.xml", "<b/>"), refused: true},
		"ODF picture":       {file: odf(`<d><draw:image xlink:href="http://intern.example/a"/><draw:image xlink:href="Pictures/a.png"/><text:a xlink:href="https://shop.example/">x</text:a></d>`), keeps: `"https://shop.example/"`},
		"ODF file":          {file: odf(`<d><draw:image xlink:href="../../../etc/intern.example"/></d>`)},
		"ODF section":       {file: odf(`<d><text:section-source xlink:href="file:///intern.example"/></d>`)},
		"ODF DDE":           {file: odf(`<d><office:dde-source office:dde-application="soffice"/></d>`), refused: true},
	} {
		out, err := withoutLinks(t.TempDir(), c.file, kindOffice, "")
		if errors.Is(err, errLinks) != c.refused || err != nil && !c.refused {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if err != nil {
			continue
		}
		z, err := zip.NewReader(out, out.size)
		if err != nil {
			t.Fatal(name, err)
		}
		all := ""
		for _, e := range z.File {
			r, err := e.Open()
			if err != nil {
				t.Fatal(err)
			}
			b, _ := io.ReadAll(r)
			if bytes.HasPrefix(b, []byte("PK")) {
				in, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
				if err != nil {
					t.Fatal(name, err)
				}
				r, _ := in.File[0].Open()
				b, _ = io.ReadAll(r)
			}
			all += string(b)
		}
		if first := z.File[0]; first.Name == "mimetype" && first.Method != zip.Store {
			t.Errorf("%s: the type of the file is compressed", name)
		}
		if strings.Contains(all, "intern.example") || strings.Contains(all, "ht&#116;p") || !strings.Contains(all, c.keeps) {
			t.Errorf("%s: %s", name, all)
		}
		out.close()
	}
}

func TestRTFLoadsNothing(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]bool{
		`{\rtf1 Hallo \par {\field{\*\fldinst HYPERLINK "https://shop.example/"}{\fldrslt Laden}} Seite {\field{\*\fldinst { PAGE }}}}`: false,
		`{\rtf1{\*\template C:\\Users\\x\\Normal.dotm}Hallo}`:                                                                           false, `{\rtf1{\*\template Normal.dotm}Hallo}`: false,
		`{\rtf1{\*\template http://intern.example/a.dotm}Hallo}`: true, `{\rtf1{\*\template \\\\intern.example\\a}Hallo}`: true,
		`{\rtf1{\field{\*\fldinst INCLUDEPICTURE "http://intern.example/a"}}}`: true, `{\rtf1{\field{\*\fldinst {\b INCL}{\i UDE}\'50ICTURE "x"}}}`: true,
		`{\rtf1{\field{\*\fldinst HYPERLINK {\field{\*\fldinst INCLUDETEXT x}}}}}`: true, `{\rtf1{\object\objautlink{\*\objdata 00}}}`: true,
		`{\rtf1{\shp{\sp{\sn pibName}{\sv http://intern.example/a}}}}`: true, `{\rtf1{\field{\*\fldinst INCLUDETEXT x`: true, `{\rtf1 {\pict\bin4 {{{{} INCLUDE}`: false,
	} {
		if got := rtfLoads([]byte(text)); got != want {
			t.Errorf("%s: %v", text, got)
		}
	}
	doc := inMemory([]byte("\xD0\xCF\x11\xE0 I\x00N\x00C\x00L\x00U\x00D\x00E\x00P\x00I\x00C\x00T\x00U\x00R\x00E\x00"))
	if _, err := withoutLinks(t.TempDir(), doc, kindLegacy, "application/msword"); !errors.Is(err, errLinks) {
		t.Errorf("a .doc with a field: %v", err)
	}
}

func TestFactsAreChecked(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		key, value string
		ok         bool
	}{
		{"iban", "DE89 3704 0044 0532 0130 00", true}, {"iban", "DE88 3704 0044 0532 0130 00", false}, {"iban", "DE89370400440532013", false},
		{"due_date", "2026-04-31", false}, {"due_date", "2026-04-30", true}, {"due_date", "0026-04-30", false}, {"notice_period_days", "90", true},
		{"notice_period_days", "-3", false}, {"notice_period_days", "1.5", false}, {"gross", "viel", false}, {"invoice_number", " \n ", false},
	} {
		if _, ok := clean.Fact(model.Fact{Key: c.key, Value: c.value}, ""); ok != c.ok {
			t.Errorf("%s %q: %v", c.key, c.value, ok)
		}
	}
	if !inText("1234.50", "Summe 1.234,50 EUR") || !inText("5.00", "5 Euro") || inText("99.10", "Summe 98,10") {
		t.Error("inText")
	}
	if got := ibansIn("IBAN: DE89 3704 0044 0532 0130 00 BIC COBADEFFXXX, alt DE00 1234 5678 9012 3456 78"); len(got) != 1 || got[0] != "DE89370400440532013000" {
		t.Errorf("ibans %v", got)
	}
}

func TestCreditNoteHeadings(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]bool{
		"Laden GmbH\n\nGutschrift Nr. 4711\n": true, "Shop\n# Credit note\n": true, "Stornorechnung zu RE-12\n": true, "Rechnung\nGutschrift 12,00\n": false,
		"Kontoauszug\nGutschrift vom 3.4. 1.200,00 EUR\n": false, "Rechnung\nEine Gutschrift erfolgt nicht.\n": false, "Gutscheinheft\n": false,
	} {
		if got := isCreditNote(text); got != want {
			t.Errorf("%q: %v", text, got)
		}
	}
	for in, want := range map[string]string{"5.00": "-5.00", "-5.00": "-5.00", "0.00": "0.00"} {
		if got := negative(in); got != want {
			t.Errorf("%s: %s", in, got)
		}
	}
}

func TestGuessDate(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	for text, want := range map[string]model.Date{
		"Geburtsdatum 01.02.1980\nMusterhausen, den 14.03.2026": "2026-03-14", "Zahlbar bis 01.05.2026\nRechnungsdatum: 2. April 2026": "2026-04-02",
		"Invoice date: April 3rd, 2026": "2026-04-03", "Fällig am 01.05.2026": "", "Termin 31.02.2026": "", "Gültig ab 2030-01-01": "", "The invoice for you, dated 04/25/2026, please pay": "2026-04-25",
	} {
		if got := guessDate(text, now); got != want {
			t.Errorf("%q: %s, want %s", text, got, want)
		}
	}
}

func TestFallbackTitle(t *testing.T) {
	t.Parallel()
	for _, c := range [][4]string{
		{"Mietvertrag_Lindenweg.pdf", "", "", "Mietvertrag Lindenweg"}, {"IMG_2041.JPG", "", "Laden\nKassenbon Garten\n", ""}, {"scan0001.pdf", "WG: AW: Ihre Police", "", "Ihre Police"},
		{"SCN_20260301.pdf", "", "Stadtwerke\n\nStromrechnung 2025\n", "Stromrechnung 2025"}, {"Betreff.eml", "Re: Angebot für das Dach", "", "Angebot für das Dach"}, {"", "", "", "Dokument"},
	} {
		got := fallbackTitle(c[0], c[1], c[2])
		if c[3] != "" && got != c[3] || got == "" {
			t.Errorf("%q %q: %q", c[0], c[1], got)
		}
	}
	if n := utf8.RuneCountInString(fallbackTitle("x.eml", strings.Repeat("Wörter ", 200), "")); n > maxTitle+1 {
		t.Errorf("%d characters", n)
	}
}

func TestChunks(t *testing.T) {
	t.Parallel()
	if c := makeChunks([]storedPage{{n: 1}, {n: 2, text: " \n"}}); len(c) != 0 {
		t.Errorf("%v", c)
	}
	long := strings.Repeat("Ein Satz über Gärten und Bäume. ", 400)
	chunks := makeChunks([]storedPage{{n: 1, text: "Anfang"}, {n: 2, text: long}, {n: 3, text: strings.Repeat("ß", 9000)}, {n: 4, text: "Ende"}})
	last := chunk{}
	for i, c := range chunks {
		if n := utf8.RuneCountInString(c.text); n > chunkSize+10 || n == 0 || !utf8.ValidString(c.text) {
			t.Errorf("%d: %d characters", i, n)
		}
		if c.from > c.to || c.from < last.from {
			t.Errorf("%d: pages %d to %d", i, c.from, c.to)
		}
		last = c
	}
	if !strings.HasPrefix(chunks[0].text, "Anfang") || !strings.HasSuffix(last.text, "Ende") || last.to != 4 || chunks[0].from != 1 {
		t.Errorf("%+v", last)
	}
}

func TestExcerpt(t *testing.T) {
	t.Parallel()
	got := excerpt("Anfang"+strings.Repeat("ä", 100000)+"Ende", 30000)
	if n := utf8.RuneCountInString(got); n > 30010 || !strings.HasPrefix(got, "Anfang") || !strings.HasSuffix(got, "Ende") {
		t.Errorf("%d characters", n)
	}
}

func TestMachineNeverOverwritesPeople(t *testing.T) {
	t.Parallel()
	var m machine
	if !m.may(fieldTitle, "", fromAI) || m.may(fieldTitle, "von Hand", fromAI) {
		t.Error("nothing noted")
	}
	m.note(fieldTitle, "a", fromKnown)
	if m.may(fieldTitle, "a", fromAI) || !m.may(fieldTitle, "a", fromEInvoice) || m.may(fieldTitle, "", fromEInvoice) {
		t.Error("noted")
	}
}

func TestDamagedContainers(t *testing.T) {
	t.Parallel()
	whole := []byte("\x78\x9F\x3E\x22\x01\x00\x02\x02\x90\x06\x00\x0e\x00\x00\x00")
	for i := range len(whole) {
		readTNEF(whole[:i]) // must not panic
	}
	for _, raw := range []string{"", "\n\n", "From: x", "Subject: a\r\nContent-Type: multipart/mixed; boundary=X\r\n\r\n--X\r\nContent-Type: application/pdf\r\nContent-Transfer-Encoding: base64\r\n\r\nJVBER",
		"Subject: =?kaputt?Q?x?=\r\nContent-Type: ;;;\r\n\r\nText", "Content-Type: multipart/mixed; boundary=X\r\n\r\n" + strings.Repeat("--X\r\nContent-Type: multipart/mixed; boundary=X\r\n\r\n", 200)} {
		m := parseMail([]byte(raw))
		m.render("de")
		if len(m.key()) != 64 {
			t.Errorf("%q", raw)
		}
	}
}

func FuzzParseMail(f *testing.F) {
	f.Add([]byte("Subject: a\r\nContent-Type: text/html\r\n\r\n<p>x"))
	f.Fuzz(func(_ *testing.T, b []byte) {
		m := parseMail(b)
		m.render("en")
		m.missingAttachment()
	})
}

func FuzzReadTNEF(f *testing.F) {
	f.Add([]byte("\x78\x9F\x3E\x22\x01\x00\x02\x05\x90\x06\x00\x04\x00\x00\x00\x01\x00\x00\x00\x00\x00"))
	f.Fuzz(func(_ *testing.T, b []byte) { readTNEF(b) })
}

func TestDatesAsTheyAreWritten(t *testing.T) {
	t.Parallel()
	for _, text := range []string{"14.März 2025", "14. Mrz. 2025", "14.03.'25", "14/03/2025", "14-03-2025", "2025/03/14", "14 .03 .2025", "2025-03-14T10:00", "14.\u00a003.\u00a02025", "2025-03-14_Rechnung.pdf", "14 March 2025", "March 14, 2025"} {
		if !dateInText("2025-03-14", text) {
			t.Error(text)
		}
	}
	if dateInText("2025-03-14", "Artikel 114-03-20255, Betrag 14,03") {
		t.Error("a number is no date")
	}
}
