package ingest_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/fakeai"
	"aktenfuchs/internal/ingest"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/taxonomy"
)

func limited(l ingest.Limits) option {
	return func(o *apptest.Options) { o.Modules[len(o.Modules)-1] = ingest.RegisterWith(l) }
}

func attached(t *testing.T, name string, data []byte) string {
	t.Helper()
	return part("application/octet-stream", `Content-Disposition: attachment; filename="`+name+`"`+"\r\n", data)
}

// locked marks all files of a zip as encrypted.
func locked(b []byte) []byte {
	b = bytes.Clone(b)
	for magic, at := range map[string]int{"PK\x03\x04": 6, "PK\x01\x02": 8} {
		for i := 0; ; {
			n := bytes.Index(b[i:], []byte(magic))
			if n < 0 {
				break
			}
			i += n
			flags := binary.LittleEndian.Uint16(b[i+at:])
			binary.LittleEndian.PutUint16(b[i+at:], flags|1)
			i += 4
		}
	}
	return b
}

func (e *env) mail(tenant model.ID, raw []byte) model.UploadResult {
	e.t.Helper()
	res := e.ingest(tenant, model.IngestRequest{Tenant: tenant, Source: model.Source{Kind: model.SourceMail},
		Files: []model.IngestFile{{Name: "Post.eml", MIME: "message/rfc822", Data: bytes.NewReader(raw)}}})
	e.WaitForJobs()
	return res.Items[0]
}

func (e *env) names() string {
	return dbtest.Get[string](e.Env, `select coalesce(string_agg(filename, '|' order by filename), '') from document_files where role = 'original'`)
}

func (e *env) named(name string) model.ID {
	return dbtest.Get[model.ID](e.Env, `select document_id from document_files where role = 'original' and filename = $1`, name)
}

// Whatever a mail or archive has in it that does not become a document, the
// mail or archive itself is kept and says so.
func TestNothingIsLostSilently(t *testing.T) {
	t.Parallel()
	const body = "Content-Type: text/plain; charset=utf-8\r\n\r\nDer Schlüssel liegt beim Nachbarn.\r\n"
	bill := textPDF(letter)
	deep := zipped(t, [][2]string{{"tief.txt", "ganz unten"}})
	for range 4 {
		deep = zipped(t, [][2]string{{"innen.zip", string(deep)}})
	}
	for name, c := range map[string]struct {
		mail    []byte
		names   string
		kept    string
		problem string
		says    string
		limits  ingest.Limits
	}{
		"encrypted zip": {mail: mixed(body, attached(t, "Rechnung Strom.pdf", bill), attached(t, "Lohn.zip", locked(zipped(t, [][2]string{{"Lohn.txt", "geheim"}})))),
			names: "Post.eml|Rechnung Strom.pdf", kept: "Post.eml", problem: "left_encrypted", says: "Lohn.zip"},
		"Outlook message": {mail: mixed(body, attached(t, "Rechnung Strom.pdf", bill), attached(t, "Vertrag.msg", append([]byte("\xD0\xCF\x11\xE0\xA1\xB1\x1A\xE1"), make([]byte, 600)...))),
			names: "Post.eml|Rechnung Strom.pdf", kept: "Post.eml", problem: "left_unsupported", says: "Vertrag.msg"},
		"too many": {mail: mixed(body, attached(t, "a1.txt", []byte("eins")), attached(t, "a2.txt", []byte("zwei")), attached(t, "a3.txt", []byte("drei"))),
			names: "a1.txt|a2.txt|Post.eml", kept: "Post.eml", problem: "left_limit", says: "a3.txt", limits: ingest.Limits{Entries: 2}},
		"too deep": {mail: mixed(body, attached(t, "Rechnung Strom.pdf", bill), attached(t, "tief.zip", deep)),
			names: "Post.eml|Rechnung Strom.pdf", kept: "Post.eml", problem: "left_limit", says: "tief.zip"},
		"unsupported in a zip": {mail: mixed(body, attached(t, "Belege.zip", zipped(t, [][2]string{{"Zaun.txt", "Quittung"}, {"Plan.dwg", "AC1032\x00\x00"}}))),
			names: "Belege.zip|Zaun.txt", kept: "Belege.zip", problem: "left_unsupported", says: "Plan.dwg"},
		"only a locked zip": {mail: mixed(body, attached(t, "Lohn.zip", locked(zipped(t, [][2]string{{"Lohn.txt", "geheim"}})))),
			names: "Post.eml", kept: "Post.eml", problem: "left_encrypted", says: "Lohn.zip"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := start(t, without, limited(c.limits))
			anna := e.User("Anna")
			e.mail(anna.Tenant, c.mail)
			if got := e.names(); got != c.names {
				t.Fatalf("documents %s, want %s", got, c.names)
			}
			id := e.named(c.kept)
			d := e.get(anna, id)
			if problem(d) != c.problem || d.Status != model.StatusInbox || !strings.Contains(e.text(id), c.says) {
				t.Errorf("%s %+v, text %q", d.Status, d.Processing, e.text(id))
			}
			links := 0
			for _, l := range d.Links {
				if l.Kind == model.LinkDocument {
					links++
				}
			}
			if want := strings.Count(c.names, "|"); links != want {
				t.Errorf("%d links, want %d", links, want)
			}
			// The text of the mail is there, or with each part if there is no document for the mail.
			want := 1
			if c.kept != "Post.eml" {
				want = 1 + strings.Count(c.names, "|")
			}
			if n := e.count(`select count(distinct document_id) from chunks where text like '%beim Nachbarn%'`); n != want {
				t.Errorf("the text of the mail is found with %d documents, want %d", n, want)
			}
			if n := e.count(`select count(*) from documents`); e.mail(anna.Tenant, c.mail).DuplicateOf == "" || e.count(`select count(*) from documents`) != n {
				t.Error("the same mail again is something new")
			}
			if n := e.count(`select count(*) from links where kind = 'document'`); n != links {
				t.Errorf("%d links after the second time, want %d", n, links)
			}
		})
	}
}

func letterWith(id, text string, parts ...string) []byte {
	return []byte("From: Versicherung <post@versicherung.example>\r\nTo: anna@example.org\r\nSubject: Betrifft Ihren Vertrag\r\nMessage-ID: <" + id + "@example.org>\r\n" +
		"Date: Sat, 14 Mar 2026 09:30:00 +0100\r\nMIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=XX\r\n\r\n--XX\r\n" +
		strings.Join(append([]string{"Content-Type: text/plain\r\n\r\n" + text + "\r\n"}, parts...), "--XX\r\n") + "--XX--\r\n")
}

// What a mail says is not lost because its attachment is known.
func TestMailWithKnownAttachment(t *testing.T) {
	t.Parallel()
	sheet, other := textPDF("Allgemeine Bedingungen, immer gleich"), textPDF("Etwas Neues")
	for name, c := range map[string]struct {
		trash  bool
		text   string
		parts  func(t *testing.T) []string
		linked int
	}{
		"known":              {text: "Kuendigung bis Zaunkoenigtag.", linked: 1},
		"in the trash":       {trash: true, text: "Kuendigung bis Zaunkoenigtag.", linked: 1},
		"without a text":     {trash: true, linked: 1},
		"one of two":         {text: "Kuendigung bis Zaunkoenigtag.", parts: func(t *testing.T) []string { return []string{attached(t, "Neu.pdf", other)} }, linked: 2},
		"in a mail in there": {text: "Weitergeleitet, Zaunkoenigtag.", linked: 1, parts: func(t *testing.T) []string { return nil }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := start(t, without)
			anna := e.User("Anna")
			first := letterWith("m1", "Erste Nachricht.", attached(t, "Bedingungen.pdf", sheet))
			known := e.mail(anna.Tenant, first).DocumentID
			if e.names() != "Bedingungen.pdf" {
				t.Fatal(e.names())
			}
			if c.trash {
				if status, code := e.As(anna).JSON("DELETE", "/documents/"+string(known), nil, nil); status >= 300 {
					t.Fatal(status, code)
				}
			}
			parts := []string{attached(t, "Bedingungen.pdf", sheet)}
			if c.parts != nil {
				parts = append(parts, c.parts(t)...)
			}
			raw := letterWith("m2", c.text, parts...)
			if name == "in a mail in there" {
				raw = letterWith("m3", "Zur Info.", "Content-Type: message/rfc822\r\nContent-Disposition: attachment\r\n\r\n"+string(raw))
			}
			res := e.mail(anna.Tenant, raw)
			if res.DocumentID == "" || res.DuplicateOf != "" {
				t.Fatalf("%+v", res)
			}
			if c.text != "" {
				if n := e.count(`select count(*) from pages p join documents d on d.id = p.document_id where p.text like '%Zaunkoenigtag%' and d.mime = 'message/rfc822' and d.status = 'inbox'`); n != 1 {
					t.Errorf("the text is in %d mails", n)
				}
				if n := e.count(`select count(*) from pages where text like '%Zaunkoenigtag%'`); n != 1 {
					t.Errorf("the text is there %d times", n)
				}
			}
			if n := e.count(`select count(*) from links l join documents d on d.id = l.document_id where l.kind = 'document' and d.mime = 'message/rfc822'
				and (l.target_document_id = $1 or $2 > 1)`, known, c.linked); n < c.linked {
				t.Errorf("%d links", n)
			}
			// Neither mail is new when it comes again.
			n := e.count(`select count(*) from documents`)
			for _, again := range [][]byte{first, raw} {
				if res := e.mail(anna.Tenant, append([]byte("Received: from relay.example\r\n"), again...)); res.DuplicateOf == "" || e.count(`select count(*) from documents`) != n {
					t.Errorf("again: %+v", res)
				}
			}
		})
	}
}

// A printer that sends a scan again makes no new document of its standard words.
func TestTheSameWordsInAnotherEnvelope(t *testing.T) {
	t.Parallel()
	e := start(t, without)
	anna := e.User("Anna")
	sheet := attached(t, "Scan.pdf", textPDF("Allgemeine Bedingungen, immer gleich"))
	first := e.mail(anna.Tenant, letterWith("m1", "Vom Kopierer gesendet.", sheet)).DocumentID
	for i, text := range []string{"Vom Kopierer gesendet.", ""} {
		if res := e.mail(anna.Tenant, letterWith(fmt.Sprint("again", i), text, sheet)); res.DuplicateOf != first {
			t.Errorf("%q: %+v", text, res)
		}
	}
	if res := e.mail(anna.Tenant, letterWith("m2", "Vom Kopierer", sheet)); res.DocumentID == "" {
		t.Errorf("other words: %+v", res)
	}
	if res := e.mail(anna.Tenant, letterWith("m3", "Vom Kopierer", sheet)); res.DuplicateOf == "" {
		t.Errorf("the words of the mail that was kept: %+v", res)
	}
}

// Two mails with the same attachment at the same moment: one of them has to
// notice that its text has no place.
func TestMailsWithTheSameAttachmentAtOnce(t *testing.T) {
	t.Parallel()
	e := start(t, without)
	anna := e.User("Anna")
	var wg sync.WaitGroup
	for i := range 6 {
		wg.Go(func() {
			raw := letterWith(fmt.Sprint("m", i), fmt.Sprintf("Nachricht Nummer%d.", i), attached(t, "Bedingungen.pdf", textPDF("Immer gleich")))
			if _, err := e.App.Services.Ingestor().Ingest(e.AsTenant(anna.Tenant), model.IngestRequest{Tenant: anna.Tenant, Source: model.Source{Kind: model.SourceMail},
				Files: []model.IngestFile{{Name: "Post.eml", Data: bytes.NewReader(raw)}}}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	e.WaitForJobs()
	for i := range 6 {
		if n := e.count(`select count(*) from pages where text like $1`, fmt.Sprintf("%%Nummer%d.%%", i)); n != 1 {
			t.Errorf("text %d is there %d times", i, n)
		}
	}
}

// The text of a mail is for the side of the owner, not for those who get the
// attachment. What is found out about the document does not tell it either.
func TestRecipientDoesNotReadTheMail(t *testing.T) {
	t.Parallel()
	e := start(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	const secret = "Quastenflosser"
	id := e.mail(anna.Tenant, letterWith("m1", "Nur fuer dich: "+secret+", IBAN DE02 1203 0000 0000 2020 51, 4711,99 EUR bis 24.12.2031.",
		attached(t, "Rechnung.pdf", textPDF("Rechnung ueber 12 EUR")))).DocumentID
	for _, r := range e.fake.Requests("chat/completions") {
		if strings.Contains(r.Text, secret) || bytes.Contains(r.Body, []byte(secret)) {
			t.Error("the AI was asked for title and facts with the text of the mail")
		}
	}
	if n := e.count(`select count(*) from chunks where document_id = $1 and owner_only <> (text like '%' || $2 || '%')`, id, secret); n != 0 {
		t.Errorf("%d chunks are marked wrongly", n)
	}
	if status, code := e.As(anna).JSON("POST", "/shares", map[string]any{"subject": "document", "subjectId": id, "targetTenantId": ben.Tenant, "permission": "edit"}, nil); status >= 300 {
		t.Fatal(status, code)
	}
	see := func(p dbtest.Person, path string) string {
		t.Helper()
		res := e.As(p).Request("GET", path, nil, nil)
		defer func() { _ = res.Body.Close() }()
		b, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != http.StatusOK {
			t.Fatalf("%s: %d %v", path, res.StatusCode, err)
		}
		return string(b)
	}
	check := func(name string, who dbtest.Person, reads bool) {
		t.Helper()
		text := see(who, "/documents/"+string(id)+"/text")
		if !strings.Contains(text, "ueber 12 EUR") || strings.Contains(text, secret) != reads {
			t.Errorf("%s: text %s", name, text)
		}
		// Title, facts, deadlines and history are the same for everybody.
		s := see(who, "/documents/"+string(id))
		if strings.Contains(s, secret) || strings.Contains(s, "4711") || strings.Contains(s, "2031") || strings.Contains(s, "DE02") {
			t.Errorf("%s: %s", name, s)
		}
		if !reads && strings.Contains(s, "Betrifft") {
			t.Errorf("the subject of the mail: %s", s)
		}
		for _, table := range []string{"pages", "chunks"} {
			var n int
			if err := e.DB.Tx(e.Env.As(who.ID), func(ctx context.Context, tx pgx.Tx) error {
				return tx.QueryRow(ctx, `select count(*) from `+table+` where text like '%'||$1||'%'`, secret).Scan(&n)
			}); err != nil || (n > 0) != reads {
				t.Errorf("%s: %d %s, %v", name, n, table, err)
			}
		}
	}
	check("Anna", anna, true)
	check("Ben", ben, false)
	// Processing it again changes nothing.
	if status, code := e.As(anna).JSON("POST", "/documents/"+string(id)+"/reprocess", map[string]any{"ocr": true}, nil); status != http.StatusOK {
		t.Fatal(status, code)
	}
	e.WaitForJobs()
	check("Ben", ben, false)
}

// A decision against the AI for a mail holds for all of its text.
func TestPolicyOfAKeptMail(t *testing.T) {
	t.Parallel()
	e := start(t)
	anna := e.User("Anna")
	e.mail(anna.Tenant, letterWith("m1", "Diagnose Quastenflosser.", attached(t, "Rechnung.pdf", textPDF("Rechnung ueber 12 EUR")),
		attached(t, "Lohn.zip", locked(zipped(t, [][2]string{{"Lohn.txt", "geheim"}})))))
	mail, bill := e.named("Post.eml"), e.named("Rechnung.pdf")
	again := func(id model.ID) {
		t.Helper()
		if status, code := e.As(anna).JSON("POST", "/documents/"+string(id)+"/reprocess", map[string]any{"ocr": true}, nil); status != http.StatusOK {
			t.Fatal(status, code)
		}
		e.WaitForJobs()
	}
	policy := func(id model.ID, p string) {
		t.Helper()
		if status, code := e.As(anna).JSON("PATCH", "/documents/"+string(id), map[string]any{"aiPolicy": p}, nil); status != http.StatusOK {
			t.Fatal(status, code)
		}
		e.WaitForJobs()
	}
	policy(mail, "none")
	e.fake.Reset()
	again(bill)
	again(mail)
	if e.fake.Saw("Quastenflosser") {
		t.Error("the AI saw the text of the mail")
	}
	if n := e.count(`select count(*) from chunks where text like '%Quastenflosser%' and embedding is not null`); n != 0 {
		t.Errorf("%d vectors of the text", n)
	}
	policy(mail, "standard")
	policy(bill, "none")
	e.fake.Reset()
	again(bill)
	if e.fake.Saw("Quastenflosser") || e.fake.Saw("ueber 12") {
		t.Error("the AI saw what the attachment has")
	}
	again(mail)
	if e.fake.Saw("Quastenflosser") {
		t.Error("the mail went out, but the attachment that came with it is without AI")
	}
	policy(bill, "standard")
	again(mail)
	if !e.fake.Saw("Quastenflosser") || !e.fake.Saw("ueber 12") {
		t.Error("everything is for the AI again")
	}
}

// When the programs fail for want of time, memory or space, the pages stay as
// people have arranged them. Not parallel: it changes the path of the process.
func TestEditedPagesSurviveATrouble(t *testing.T) {
	e := start(t, without)
	anna := e.User("Anna")
	items, _ := e.upload(anna, nil, file{"Brief.pdf", textPDF("Seite eins", "Seite zwei", "Seite drei")})
	id := items[0].DocumentID
	e.WaitForJobs()
	if status, code := e.As(anna).JSON("POST", "/documents/"+string(id)+"/pages", map[string]any{"ops": []map[string]any{{"page": 2, "delete": true}}}, nil); status != http.StatusOK {
		t.Fatal(status, code)
	}
	e.WaitForJobs()
	versions := e.count(`select count(*) from document_files where document_id = $1 and role = 'archive'`, id)
	bin, path := t.TempDir(), os.Getenv("PATH")
	for _, tool := range []string{"qpdf", "pdfinfo"} {
		if err := os.WriteFile(filepath.Join(bin, tool), []byte("#!/bin/sh\nkill -9 $$\n"), 0o700); err != nil { //nolint:gosec // it has to run
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+":"+path)
	if status, code := e.As(anna).JSON("POST", "/documents/"+string(id)+"/reprocess", nil, nil); status != http.StatusOK {
		t.Fatal(status, code)
	}
	e.Eventually("giving up", func() bool {
		e.Exec(`update jobs set run_at = now() where state = 'queued'`)
		return problem(e.get(anna, id)) == model.ProblemProcessing
	})
	e.WaitForJobs()
	t.Setenv("PATH", path)
	if status, code := e.As(anna).JSON("POST", "/documents/"+string(id)+"/reprocess", nil, nil); status != http.StatusOK {
		t.Fatal(status, code)
	}
	e.WaitForJobs()
	if d := e.get(anna, id); d.PageCount != 2 || d.Processing != nil || strings.Contains(e.text(id), "zwei") {
		t.Errorf("%d pages, %+v, text %q", d.PageCount, d.Processing, e.text(id))
	}
	if n := e.count(`select count(*) from document_files where document_id = $1 and role = 'archive'`, id); n != versions {
		t.Errorf("%d versions of the PDF, before %d", n, versions)
	}
}

// Text of a mail is behind the pages of the attachment, and stays there when
// the pages change.
func TestTextOfTheMailStaysWithTheDocument(t *testing.T) {
	t.Parallel()
	e := start(t)
	anna := e.User("Anna")
	id := e.mail(anna.Tenant, mixed("Content-Type: text/plain\r\n\r\nBitte bis Freitag pruefen.\r\n", attached(t, "Vertrag.pdf", textPDF("Seite eins des Vertrags", "Seite zwei", "Seite drei")))).DocumentID
	check := func(when string, pages int) {
		t.Helper()
		if d := e.get(anna, id); d.PageCount != pages || problem(d) != "" {
			t.Errorf("%s: %d pages, %+v", when, d.PageCount, d.Processing)
		}
		if n := dbtest.Get[int](e.Env, `select n from pages where document_id = $1 and source = 'mail' and text like '%Freitag%'`, id); n != pages+1 {
			t.Errorf("%s: the text of the mail is page %d", when, n)
		}
		if n := e.count(`select count(*) from pages where document_id = $1`, id); n != pages+1 {
			t.Errorf("%s: %d pages of text", when, n)
		}
	}
	check("new", 3)
	if e.names() != "Vertrag.pdf" {
		t.Errorf("documents %s", e.names())
	}
	if status, code := e.As(anna).JSON("POST", "/documents/"+string(id)+"/pages", map[string]any{"ops": []map[string]any{{"page": 2, "delete": true}}}, nil); status != http.StatusOK {
		t.Fatal(status, code)
	}
	e.WaitForJobs()
	check("a page less", 2)
	if status, code := e.As(anna).JSON("POST", "/documents/"+string(id)+"/reprocess", nil, nil); status != http.StatusOK {
		t.Fatal(status, code)
	}
	e.WaitForJobs()
	check("read again", 2)
}

func TestImportKeepsMailsThatLookTheSame(t *testing.T) {
	t.Parallel()
	e := start(t, without)
	anna := e.User("Anna")
	for _, transport := range []string{"a", "b"} {
		raw := "X-Transport: " + transport + "\r\n" + mailHead + "\r\nDer gleiche Text"
		if res := e.ingest(anna.Tenant, model.IngestRequest{Tenant: anna.Tenant, Source: model.Source{Kind: model.SourceImport}, Preset: &model.Preset{Title: transport},
			Files: []model.IngestFile{{Name: "a.eml", MIME: "message/rfc822", Data: strings.NewReader(raw)}}}); res.Items[0].DocumentID == "" {
			t.Errorf("%s: %+v", transport, res.Items)
		}
	}
	e.WaitForJobs()
	if n := e.count(`select count(*) from documents`); n != 2 {
		t.Errorf("%d documents", n)
	}
}

// Uploading the intact file repairs a damaged one.
func TestUploadRepairs(t *testing.T) {
	t.Parallel()
	e := start(t, without)
	anna := e.User("Anna")
	mail := []byte(mailHead + "\r\nEin Text")
	for name, data := range map[string][]byte{"a.pdf": textPDF(letter), "b.eml": mail} {
		d := e.add(anna, name, data)
		e.Exec(`update blob_chunks set data = 'kaputt' where sha256 = (select original_sha256 from documents where id = $1)`, d.ID)
		items, _ := e.upload(anna, nil, file{name, data})
		if items[0].DuplicateOf != d.ID {
			t.Errorf("%s: %+v", name, items)
		}
		if got := e.content(anna, d.ID, "original"); !bytes.Equal(got, data) {
			t.Errorf("%s: %d bytes, want %d", name, len(got), len(data))
		}
	}
}

func TestGotenbergIsDown(t *testing.T) {
	t.Parallel()
	var works atomic.Bool
	var asked atomic.Int32
	gotenberg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		f, h, err := r.FormFile("files")
		if err != nil {
			t.Error(err)
			return
		}
		b, _ := io.ReadAll(f)
		// The extension is that of the content, not of the name.
		if want := map[bool]string{true: "document.docx", false: "document.rtf"}[bytes.HasPrefix(b, []byte("PK"))]; h.Filename != want {
			t.Errorf("name %s, want %s", h.Filename, want)
		}
		if !works.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write(textPDF("Protokoll der Versammlung", "Zweite Seite"))
	}))
	defer gotenberg.Close()
	e := start(t, configure(func(c *config.Config) { c.GotenbergURL = gotenberg.URL }))
	anna := e.User("Anna")
	word := e.add(anna, "Protokoll.html", docx(t, "Protokoll der Versammlung im Wortlaut"))
	if problem(word) != "" || word.Status != model.StatusInbox || e.roles(word.ID) != "original1" || !strings.Contains(e.text(word.ID), "Wortlaut") {
		t.Errorf("%s %+v %s", word.Status, word.Processing, e.roles(word.ID))
	}
	rtf := e.add(anna, "Brief.doc", []byte(`{\rtf1 Hallo}`))
	if problem(rtf) != model.ProblemProcessing || rtf.Status != model.StatusInbox {
		t.Errorf("%s %+v", rtf.Status, rtf.Processing)
	}
	linked := e.add(anna, "Falle.rtf", []byte(`{\rtf1 {\field{\*\fldinst INCLUDEPICTURE "http://intern.example/"}}}`))
	if problem(linked) != model.ProblemUnsupported {
		t.Errorf("%+v", linked.Processing)
	}
	before := asked.Load()
	e.sweep()
	e.WaitForJobs()
	if asked.Load() != before || before != 2 {
		t.Errorf("asked %d times, then %d: there was no pause", before, asked.Load()-before)
	}
	works.Store(true)
	e.Exec(`update document_ingest set unconverted_at = now() - interval '1 day' where unconverted > 0`)
	e.sweep()
	e.WaitForJobs()
	for _, id := range []model.ID{word.ID, rtf.ID} {
		if d := e.get(anna, id); problem(d) != "" || d.PageCount != 2 || e.roles(id) != "archive1 original1 thumbnail1" || !strings.Contains(e.text(id), "Zweite Seite") || strings.Contains(e.text(id), "Wortlaut") {
			t.Errorf("%+v %d %s %q", d.Processing, d.PageCount, e.roles(id), e.text(id))
		}
	}
	before = asked.Load()
	e.Exec(`update document_ingest set unconverted_at = now() - interval '1 day'`)
	e.sweep()
	e.WaitForJobs()
	if asked.Load() != before {
		t.Error("converted again")
	}
}

// A failure that has nothing to do with the file does not call it damaged.
func TestPassingFailure(t *testing.T) {
	t.Parallel()
	e := start(t, without)
	anna := e.User("Anna")
	e.Exec(`create function crash() returns trigger language plpgsql as $$ begin raise exception 'no space'; end $$`)
	e.Exec(`create trigger crash before insert on pages for each row execute function crash()`)
	items, _ := e.upload(anna, nil, file{"Brief.pdf", textPDF(letter)})
	id := items[0].DocumentID
	e.Eventually("giving up", func() bool {
		e.Exec(`update jobs set run_at = now() where state = 'queued'`)
		return e.get(anna, id).Status == model.StatusInbox
	})
	e.WaitForJobs()
	if d := e.get(anna, id); problem(d) != model.ProblemProcessing {
		t.Errorf("%+v", d.Processing)
	}
	e.Exec(`drop trigger crash on pages`)
	e.sweep()
	e.WaitForJobs()
	if d := e.get(anna, id); problem(d) != model.ProblemProcessing {
		t.Errorf("no pause: %+v", d.Processing)
	}
	e.Exec(`update document_ingest set tried_at = now() - interval '1 day'`)
	e.sweep()
	e.WaitForJobs()
	if d := e.get(anna, id); d.Processing != nil || !strings.Contains(e.text(id), "4711") {
		t.Errorf("not made up for: %+v", d.Processing)
	}
}

// A document that has killed the server twice is left alone.
func TestDocumentThatKillsTheServer(t *testing.T) {
	t.Parallel()
	e := start(t, without)
	anna := e.User("Anna")
	d := e.add(anna, "Brief.pdf", textPDF(letter))
	if n := e.count(`select lost from document_ingest`); n != 0 {
		t.Errorf("an orderly run counts as %d lost ones", n)
	}
	again := func(lost int) model.DocumentDetail {
		e.Exec(`update document_ingest set lost = $1`, lost)
		e.Exec(`update documents set status = 'processing', processing_step = 'process', processing_error = null, added_at = now() - interval '1 hour'`)
		e.sweep()
		e.WaitForJobs()
		return e.get(anna, d.ID)
	}
	if d := again(1); d.Processing != nil || e.count(`select lost from document_ingest`) != 0 {
		t.Errorf("after one: %+v", d.Processing)
	}
	if d := again(2); problem(d) != model.ProblemTooDemanding || d.Status != model.StatusInbox {
		t.Errorf("after two: %s %+v", d.Status, d.Processing)
	}
	e.sweep()
	e.WaitForJobs()
	if d := e.get(anna, d.ID); problem(d) != model.ProblemTooDemanding {
		t.Errorf("tried again by itself: %+v", d.Processing)
	}
	if status, code := e.As(anna).JSON("POST", "/documents/"+string(d.ID)+"/reprocess", nil, nil); status != http.StatusOK {
		t.Fatal(status, code)
	}
	e.WaitForJobs()
	if d := e.get(anna, d.ID); d.Processing != nil {
		t.Errorf("a person may try again: %+v", d.Processing)
	}
}

// Pages that take too long to draw do not hold the job up, and one that is
// over its time goes on where it was.
func TestSlowPages(t *testing.T) {
	t.Parallel()
	e := start(t, without, limited(ingest.Limits{InkTime: 1, Budget: 1}))
	anna := e.User("Anna")
	var pages []string
	for i := range 6 {
		pages = append(pages, fmt.Sprintf("Kurze Seite Nummer %d", i+1))
	}
	d := e.add(anna, "Heft.pdf", textPDF(pages...))
	if d.Processing != nil || e.count(`select count(*) from pages where text like '%Nummer%' and source = 'pdf_text'`) != 6 {
		t.Errorf("%+v %q", d.Processing, e.text(d.ID))
	}
	if n := dbtest.Get[int](e.Env, `select count(distinct xmin::text) from pages`); n != 6 {
		t.Errorf("stored in %d steps, want one after each page that was over the time", n)
	}
}

// Many documents that wait for the AI do not hold up a new one.
func TestNewDocumentsDoNotWaitForTheAI(t *testing.T) {
	t.Parallel()
	e := start(t, configure(func(c *config.Config) { c.JobWorkers = 4 }))
	anna := e.User("Anna")
	gate := make(chan struct{})
	open := sync.OnceFunc(func() { close(gate) })
	defer open()
	e.fake.OnRequest(func(r fakeai.Request) {
		if strings.Contains(r.Path, "chat") {
			<-gate
		}
	})
	for i := range 6 {
		e.upload(anna, nil, file{fmt.Sprintf("%d.txt", i), []byte(fmt.Sprintf("Text Nummer %d", i))})
	}
	e.Eventually("questions", func() bool {
		return e.count(`select count(*) from jobs where kind = 'classify' and state = 'running'`) == 2 && e.count(`select count(*) from jobs where kind = 'process' and state <> 'done'`) == 0
	})
	items, _ := e.upload(anna, nil, file{"neu.txt", []byte("Etwas Neues")})
	e.Eventually("the text of the new one", func() bool { return e.text(items[0].DocumentID) != "" })
	if n := e.count(`select count(*) from jobs where kind = 'classify' and state = 'running'`); n != 2 {
		t.Errorf("%d questions at once", n)
	}
	open()
	e.WaitForJobs()
}

// An upload never fails, and never waits, because somebody merges its tags.
func TestUploadsWhileTagsAreMerged(t *testing.T) {
	t.Parallel()
	e := start(t, func(o *apptest.Options) { o.Modules = append([]func(*app.App) error{taxonomy.Register}, o.Modules...) })
	anna := e.User("Anna")
	for round := range 8 {
		from, into := e.Tag(anna.Tenant, fmt.Sprintf("alt %d", round)), e.Tag(anna.Tenant, fmt.Sprintf("neu %d", round))
		old := []byte(fmt.Sprintf("Schon da %d", round))
		e.upload(anna, nil, file{"alt.txt", old})
		e.Exec(`insert into document_tags (tenant_id, document_id, tag_id) select tenant_id, id, $1 from documents on conflict do nothing`, from)
		e.Exec(`update channels set default_tag_ids = array[$1, $2]::uuid[] where tenant_id = $3`, into, from, anna.Tenant)
		var wg sync.WaitGroup
		wg.Go(func() {
			if status, code := e.As(anna).JSON("POST", "/tags/"+string(from)+"/merge", map[string]any{"intoId": into}, nil); status != http.StatusNoContent {
				t.Errorf("merge: %d %s", status, code)
			}
		})
		for i := range 4 {
			wg.Go(func() {
				res := e.ingest(anna.Tenant, model.IngestRequest{Tenant: anna.Tenant, Files: []model.IngestFile{{Name: "a.zip",
					Data: bytes.NewReader(zipped(t, [][2]string{{"neu.txt", fmt.Sprintf("Neu %d %d", round, i)}, {"alt.txt", string(old)}}))}}})
				if res.Items[0].Error != "" {
					t.Errorf("upload: %+v", res.Items)
				}
			})
		}
		wg.Wait()
	}
	e.WaitForJobs()
	if n := dbtest.Get[int](e.Env, `select deadlocks::int from pg_stat_database where datname = current_database()`); n != 0 {
		t.Errorf("%d deadlocks", n)
	}
}
