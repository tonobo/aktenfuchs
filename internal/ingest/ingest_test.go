package ingest_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"aktenfuchs/internal/ai"
	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/deadlines"
	"aktenfuchs/internal/documents"
	"aktenfuchs/internal/duplicates"
	"aktenfuchs/internal/einvoice"
	"aktenfuchs/internal/fakeai"
	"aktenfuchs/internal/ingest"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/push"
	"aktenfuchs/internal/shares"
	"aktenfuchs/internal/stacks"
)

const letter = `Stadtwerke Musterhausen GmbH
Kundenservice, Am Markt 1, 12345 Musterhausen

Anna Beispiel
Lindenweg 5
12345 Musterhausen

Musterhausen, den 14.03.2026

Stromrechnung 2025

Rechnungsnummer: SW-2026-4711
Kundennummer: K-99812

Sehr geehrte Frau Beispiel,

für Ihren Stromverbrauch von 2400 kWh berechnen wir Ihnen:

Netto 100,00 EUR
MwSt 19% 19,00 EUR
Gesamtbetrag 119,00 EUR

Bitte zahlen Sie bis zum 01.04.2026 auf das Konto
IBAN DE89 3704 0044 0532 0130 00.

Mit freundlichen Grüßen
Ihre Stadtwerke
`

type env struct {
	*apptest.Server
	t    *testing.T
	fake *fakeai.Server
}

type option func(*apptest.Options)

// start runs the pipeline with the real modules around it and a fake provider.
func start(t *testing.T, opts ...option) *env {
	t.Helper()
	fake, err := fakeai.Start("127.0.0.1:0", fakeai.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(fake.Close)
	o := apptest.Options{
		Modules: []func(*app.App) error{ai.WithRetry(5 * time.Millisecond), einvoice.Register, shares.Register, documents.Register, deadlines.Register, push.Register, stacks.RegisterWith(0), duplicates.Register, ingest.Register},
		Config:  fake.Configure, Jobs: true,
	}
	for _, opt := range opts {
		opt(&o)
	}
	return &env{Server: apptest.New(t, o), t: t, fake: fake}
}

func configure(fn func(*config.Config)) option {
	return func(o *apptest.Options) {
		before := o.Config
		o.Config = func(c *config.Config) {
			before(c)
			fn(c)
		}
	}
}

func without(o *apptest.Options) { o.Config = func(*config.Config) {} } // no provider

type file struct {
	name string
	data []byte
}

// upload sends a form with the files before the fields.
func (e *env) upload(p dbtest.Person, fields map[string]string, files ...file) (items []model.UploadResult, status int) {
	e.t.Helper()
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	for _, f := range files {
		h := textproto.MIMEHeader{"Content-Disposition": {`form-data; name="file"; filename="` + f.name + `"`}, "Content-Type": {"application/octet-stream"}}
		part, err := w.CreatePart(h)
		if err != nil {
			e.t.Fatal(err)
		}
		if _, err := part.Write(f.data); err != nil {
			e.t.Fatal(err)
		}
	}
	if _, ok := fields["tenantId"]; !ok {
		_ = w.WriteField("tenantId", string(p.Tenant))
	}
	for k, v := range fields {
		_ = w.WriteField(k, v)
	}
	_ = w.Close()
	resp := e.As(p).Request("POST", "/documents", &b, http.Header{"Content-Type": {w.FormDataContentType()}})
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		e.t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, resp.StatusCode
	}
	// Go ignores the case of names, the web app does not.
	var out map[string]json.RawMessage
	if err := json.Unmarshal(body, &out); err != nil {
		e.t.Fatal(err)
	}
	if err := json.Unmarshal(out["items"], &items); err != nil {
		e.t.Fatalf("%v in %s", err, body)
	}
	return items, resp.StatusCode
}

// add uploads one file and waits until everything is done.
func (e *env) add(p dbtest.Person, name string, data []byte, fields ...string) model.DocumentDetail {
	e.t.Helper()
	m := map[string]string{}
	for i := 0; i < len(fields); i += 2 {
		m[fields[i]] = fields[i+1]
	}
	items, status := e.upload(p, m, file{name, data})
	if status != http.StatusOK || items[0].DocumentID == "" {
		e.t.Fatalf("upload %s: %d %+v", name, status, items)
	}
	e.WaitForJobs()
	return e.get(p, items[0].DocumentID)
}

func (e *env) get(p dbtest.Person, id model.ID) (d model.DocumentDetail) {
	e.t.Helper()
	if status, code := e.As(p).JSON("GET", "/documents/"+string(id), nil, &d); status != http.StatusOK {
		e.t.Fatalf("document %s: %d %s", id, status, code)
	}
	return d
}

func (e *env) text(id model.ID) string {
	return dbtest.Get[string](e.Env, `select coalesce(string_agg(text, E'\n' order by n), '') from pages where document_id = $1`, id)
}

func (e *env) roles(id model.ID) string {
	return dbtest.Get[string](e.Env, `select coalesce(string_agg(role || version, ' ' order by role, version), '') from document_files where document_id = $1`, id)
}

func (e *env) count(sql string, args ...any) int {
	return dbtest.Get[int](e.Env, sql, args...)
}

// ingest calls the service as a channel does.
func (e *env) ingest(tenant model.ID, r model.IngestRequest) model.IngestResult {
	e.t.Helper()
	res, err := e.App.Services.Ingestor().Ingest(e.AsTenant(tenant), r)
	if err != nil {
		e.t.Fatal(err)
	}
	return res
}

func facts(d model.DocumentDetail) map[string]string {
	out := map[string]string{}
	for _, f := range d.Facts {
		out[f.Key] = f.Value
	}
	return out
}

func scanned(t *testing.T, pages ...string) []byte {
	t.Helper()
	b, err := fakeai.ScanPDF(pages...)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// textPDF makes a PDF with a text layer.
func textPDF(pages ...string) []byte {
	var b bytes.Buffer
	var offsets []int
	object := func(s string) {
		offsets = append(offsets, b.Len())
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", len(offsets), s)
	}
	b.WriteString("%PDF-1.4\n")
	object("<</Type/Catalog/Pages 2 0 R>>")
	kids := ""
	for i := range pages {
		kids += fmt.Sprintf(" %d 0 R", 4+2*i)
	}
	object(fmt.Sprintf("<</Type/Pages/Count %d/Kids[%s]>>", len(pages), kids))
	object("<</Type/Font/Subtype/Type1/BaseFont/Helvetica/Encoding/WinAnsiEncoding>>")
	for i, text := range pages {
		var c strings.Builder
		c.WriteString("BT /F 11 Tf 14 TL 60 790 Td\n")
		for line := range strings.Lines(text) {
			c.WriteString("(")
			for _, r := range strings.TrimRight(line, "\n") {
				if r > 126 || r == '(' || r == ')' || r == '\\' {
					fmt.Fprintf(&c, "\\%03o", r&255)
				} else {
					c.WriteRune(r)
				}
			}
			c.WriteString(") '\n")
		}
		c.WriteString("ET")
		object(fmt.Sprintf("<</Type/Page/Parent 2 0 R/MediaBox[0 0 595 842]/Resources<</Font<</F 3 0 R>>>>/Contents %d 0 R>>", 5+2*i))
		object(fmt.Sprintf("<</Length %d>>\nstream\n%s\nendstream", c.Len(), c.String()))
	}
	at := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(offsets)+1)
	for _, o := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&b, "trailer\n<</Size %d/Root 1 0 R>>\nstartxref\n%d\n%%%%EOF\n", len(offsets)+1, at)
	return b.Bytes()
}

func TestUpload(t *testing.T) {
	t.Parallel()
	e := start(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	d := e.add(anna, "scan0001.pdf", textPDF(letter))
	if d.Status != model.StatusInbox || d.Processing != nil {
		t.Errorf("status %s, %+v", d.Status, d.Processing)
	}
	if !strings.Contains(d.Title, "Strom") || d.DocDate == nil || *d.DocDate != "2026-03-14" || d.Correspondent == nil || !strings.Contains(d.Correspondent.Name, "Stadtwerke") {
		t.Errorf("%q %v %+v", d.Title, d.DocDate, d.Correspondent)
	}
	f := facts(d)
	if f["gross"] != "119.00" || f["due_date"] != "2026-04-01" || f["iban"] != "DE89370400440532013000" {
		t.Errorf("facts %v", f)
	}
	if d.Category == nil || d.Category.Key == nil || *d.Category.Key != "electricity" {
		t.Errorf("category %+v", d.Category)
	}
	if len(d.Tags) != 0 || len(d.SuggestedTags) == 0 {
		t.Errorf("tags %v, suggested %v", d.Tags, d.SuggestedTags)
	}
	if got := e.roles(d.ID); got != "archive1 original1 thumbnail1" {
		t.Errorf("files %s", got)
	}
	if n := e.count(`select count(*) from chunks where document_id = $1 and embedding is not null`, d.ID); n == 0 {
		t.Error("no vectors")
	}
	if n := e.count(`select count(*) from deadlines where document_id = $1 and kind = 'due'`, d.ID); n != 1 {
		t.Errorf("%d deadlines", n)
	}
	if len(e.fake.Requests("ocr")) != 0 {
		t.Error("a page with text was sent to OCR")
	}
	if status, _ := e.As(ben).JSON("GET", "/documents/"+string(d.ID), nil, nil); status != http.StatusNotFound {
		t.Errorf("Ben gets %d", status)
	}
	if _, status := e.upload(ben, map[string]string{"tenantId": string(anna.Tenant)}, file{"x.pdf", textPDF("x")}); status != http.StatusNotFound {
		t.Errorf("Ben uploads to Anna: %d", status)
	}
	if n := e.count(`select count(*) from documents`); n != 1 {
		t.Errorf("%d documents", n)
	}
}

// Review Focus 4.
func TestTheSameFileTwice(t *testing.T) {
	t.Parallel()
	e := start(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	data := textPDF(letter)
	results := make(chan model.UploadResult, 8)
	for i := range cap(results) {
		go func() {
			res, err := e.App.Services.Ingestor().Ingest(e.AsTenant(anna.Tenant), model.IngestRequest{Tenant: anna.Tenant,
				Files: []model.IngestFile{{Name: fmt.Sprintf("%d.pdf", i), Data: bytes.NewReader(data)}}})
			if err != nil || len(res.Items) != 1 {
				t.Error(res, err)
				results <- model.UploadResult{}
				return
			}
			results <- res.Items[0]
		}()
	}
	fresh := 0
	var id model.ID
	for range cap(results) {
		r := <-results
		if r.DocumentID != "" {
			fresh++
		}
		if one := r.DocumentID + r.DuplicateOf; id != "" && one != id {
			t.Errorf("another document: %+v", r)
		} else {
			id = one
		}
	}
	e.WaitForJobs()
	if n := e.count(`select count(*) from documents`); fresh != 1 || n != 1 {
		t.Errorf("%d new, %d documents", fresh, n)
	}
	if n := len(e.fake.Requests("chat")); n != 1 {
		t.Errorf("asked %d times", n)
	}
	// Somebody else has the same file without knowing of the first one.
	if d := e.add(ben, "a.pdf", data); d.ID == id {
		t.Error("Ben got Anna's document")
	}
	// Uploading it again brings it back from the trash.
	e.As(anna).JSON("DELETE", "/documents/"+string(id), nil, nil)
	items, _ := e.upload(anna, nil, file{"again.pdf", data})
	if items[0].DuplicateOf != id || e.get(anna, id).Status != model.StatusInbox {
		t.Errorf("%+v %s", items, e.get(anna, id).Status)
	}
}

func TestSeveralFilesOneFails(t *testing.T) {
	t.Parallel()
	e := start(t, configure(func(c *config.Config) { c.MaxUpload = 50 << 10 }))
	anna := e.User("Anna")
	items, status := e.upload(anna, nil,
		file{"gut.pdf", textPDF(letter)}, file{"leer.pdf", nil}, file{"groß.pdf", bytes.Repeat([]byte("%PDF-"), 20<<10)},
		file{"foto.heic", []byte("\x00\x00\x00\x18ftypheic\x00\x00\x00\x00mif1heic")}, file{"programm.exe", []byte("MZ\x90\x00\x03\x00\x00\x00")},
		file{"notiz.txt", []byte("Eine Notiz über den Garten")})
	if status != http.StatusOK || len(items) != 6 {
		t.Fatal(status, items)
	}
	for i, want := range []string{"", "empty", "too_large", "unsupported", "unsupported", ""} {
		if items[i].Error != want || (want == "") != (items[i].DocumentID != "") {
			t.Errorf("%d: %+v, want %q", i, items[i], want)
		}
	}
	// The same once more, for the numbers of the operator.
	e.upload(anna, map[string]string{"source": "camera"}, file{"gut.pdf", textPDF(letter)})
	m := e.App.Metrics
	for name, c := range map[string]struct {
		counter prometheus.Collector
		want    float64
	}{
		"documents":  {m.Ingested.WithLabelValues("upload"), 2},
		"failures":   {m.IngestFailures.WithLabelValues("upload"), 4},
		"camera":     {m.Ingested.WithLabelValues("camera"), 0},
		"duplicates": {m.Duplicates, 1},
	} {
		if got := testutil.ToFloat64(c.counter); got != c.want {
			t.Errorf("%s: counted %v, want %v", name, got, c.want)
		}
	}
	if items[2].Filename != "groß.pdf" {
		t.Errorf("name %q", items[2].Filename)
	}
	e.WaitForJobs()
}

// Review Focus for everybody: nothing of a document without AI reaches a
// provider. The same document with AI shows that the check would notice.
func TestWithoutAI(t *testing.T) {
	t.Parallel()
	e := start(t)
	anna, ben := e.User("Anna"), e.User("Ben")
	e.Tag(anna.Tenant, "Behandlungsmappe")
	secret := []string{"Zwiebelfisch", "Quastenflosser", "Mondkalb"}
	text := strings.Replace(letter, "Stromrechnung 2025", "Rechnung Zwiebelfisch", 1)
	mailWith := func(body string) []byte {
		return []byte("From: Praxis <praxis@example.org>\r\nTo: a@example.org\r\nSubject: Quastenflosser\r\nMessage-ID: <1@example.org>\r\nDate: Mon, 2 Mar 2026 10:00:00 +0100\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n" + body)
	}
	var none []model.ID
	for _, f := range []file{
		{"Mondkalb.pdf", scanned(t, text)}, {"Mondkalb-2.pdf", textPDF(text)}, {"Mondkalb.eml", mailWith("Der Zwiebelfisch ist da und wir bitten um Rückruf.")},
	} {
		none = append(none, e.add(anna, f.name, f.data, "aiPolicy", "none").ID)
	}
	if n := len(e.fake.Requests("")); n != 0 {
		t.Fatalf("%d requests", n)
	}
	for _, id := range none {
		d := e.get(anna, id)
		if d.AIPolicy != model.AINone || d.Status != model.StatusInbox || d.Title == "" || d.Processing != nil {
			t.Errorf("%+v", d.Document)
		}
		if !strings.Contains(e.text(id), "Zwiebelfisch") {
			t.Errorf("no text: %q", e.text(id))
		}
	}
	// Its names stay out of the questions about others.
	e.Exec(`insert into document_tags (tenant_id, document_id, tag_id) select $1, $2, id from tags where name = 'Behandlungsmappe'`, anna.Tenant, none[0])
	e.Exec(`update documents set correspondent_name = 'Praxis Mondkalb' where id = $1`, none[0])
	e.add(anna, "strom.pdf", scanned(t, letter))
	for _, s := range append(secret, "Behandlungsmappe") {
		if e.fake.Saw(s) {
			t.Errorf("the provider saw %s", s)
		}
	}
	// The control: with AI all of it is sent.
	e.fake.Reset()
	e.add(ben, "Mondkalb.pdf", scanned(t, text))
	e.add(ben, "Mondkalb.eml", mailWith("Der Zwiebelfisch ist da und wir bitten um Rückruf."))
	for _, s := range secret {
		if !e.fake.Saw(s) {
			t.Errorf("the check does not notice %s", s)
		}
	}
	// A tenant or a channel can decide it for everything.
	e.fake.Reset()
	e.Exec(`update tenants set ai_policy_default = 'none' where id = $1`, ben.Tenant)
	if d := e.add(ben, "b.txt", []byte("Ein Brief über den Garten und die Hecke.")); d.AIPolicy != model.AINone {
		t.Error("the default of the tenant does not count")
	}
	if d := e.add(ben, "c.txt", []byte("Ein Brief über den Garten und den Zaun."), "aiPolicy", "standard"); d.AIPolicy != model.AIStandard {
		t.Error("a person cannot decide otherwise")
	}
	if e.fake.Saw("Hecke") {
		t.Error("the provider saw the letter")
	}
}

// Review Focus 3.
func TestTheProviderIsDown(t *testing.T) {
	t.Parallel()
	for name, f := range map[string]fakeai.Failure{
		"down": {Status: 503, Times: -1}, "limit": {Path: "chat", Status: 429, Times: 3}, "garbage": {Path: "chat", Garbage: true, Times: -1}, "cut": {Path: "chat", Cut: true, Times: -1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := start(t)
			anna := e.User("Anna")
			e.fake.Fail(f)
			d := e.add(anna, "Stromrechnung Musterhausen.pdf", textPDF(letter))
			if d.Status != model.StatusInbox || d.Title == "" || !strings.Contains(e.text(d.ID), "4711") {
				t.Errorf("%+v", d.Document)
			}
			if name != "limit" && (d.Processing == nil || d.Processing.Error != model.ProblemAIUnavailable || !strings.HasPrefix(d.Title, "Stromrechnung")) {
				t.Errorf("%q %+v", d.Title, d.Processing)
			}
			e.fake.Reset()
			if name == "limit" {
				return
			}
			// Hours later.
			e.Exec(`update jobs set run_at = now() where state = 'queued'`)
			e.Exec(`update document_ingest set tried_at = now() - interval '1 day'`)
			e.sweep()
			e.WaitForJobs()
			if d = e.get(anna, d.ID); d.Processing != nil || facts(d)["gross"] != "119.00" {
				t.Errorf("not made up for: %+v %v", d.Processing, facts(d))
			}
		})
	}
}

func (e *env) sweep() {
	e.t.Helper()
	if err := ingest.Sweep(context.Background(), e.App); err != nil {
		e.t.Fatal(err)
	}
}

// The time until a document is ready comes from its id. One without a time in
// it, such as from another program, must arrive all the same.
func TestArrivesWithAnyID(t *testing.T) {
	t.Parallel()
	e := start(t)
	anna := e.User("Anna")
	doc := dbtest.Get[model.ID](e.Env, `insert into documents (id, tenant_id, title, status, source_kind) values (gen_random_uuid(), $1, 'Brief', 'inbox', 'upload') returning id`, anna.Tenant)
	if err := ingest.Arrive(e.Context(anna), e.App, doc); err != nil {
		t.Fatal(err)
	}
	if n := dbtest.Get[int](e.Env, `select count(*) from document_ingest where document_id = $1 and arrived_at is not null`, doc); n != 1 {
		t.Error("it did not arrive")
	}
}
