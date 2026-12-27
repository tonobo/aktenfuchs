package paperless

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/deadlines"
	"aktenfuchs/internal/documents"
	"aktenfuchs/internal/ingest"
	"aktenfuchs/internal/model"
)

const allToAnna = `{"owners": {"anna": "Anna"}, "noOwner": "Anna", "timeZone": "Europe/Berlin"}`

// realHome has the real ingest.
func realHome(t *testing.T, s *sheet) *home {
	h := &home{exports: s.write(t), Server: apptest.New(t, apptest.Options{Jobs: true, Config: func(c *config.Config) { c.MaxUpload = 1 << 20 },
		Modules: []func(*app.App) error{Register, documents.Register, deadlines.Register, ingest.Register}})}
	h.anna, h.ben = h.User("Anna"), h.User("Ben")
	h.shop, h.parents = h.Tenant("business", "Laden"), h.Tenant("virtual", "Eltern")
	h.Member(h.parents, h.ben.ID, "viewer", "active")
	h.setMapping(t, allToAnna)
	return h
}

func notes(n int) *sheet {
	s := &sheet{version: "2", files: map[string]string{}, pk: 1000}
	s.add("auth.user", 1, fields{"username": "anna"})
	for i := 1; i <= n; i++ {
		s.document(i, fmt.Sprintf("note%d.txt", i), fmt.Sprintf("words of note %d", i), fields{"title": fmt.Sprintf("Note %d", i)})
	}
	return s
}

// same checks that a dry run announces what the run does, and returns the
// report. What the run itself changes is only the verb.
func (h *home) same(t *testing.T, args ...string) string {
	t.Helper()
	dry, dryErr := h.run(t, append(args, "--dry-run")...)
	out, err := h.run(t, args...)
	if want := strings.Replace(dry, "This would be imported", "Imported", 1); out != want {
		t.Errorf("dry run:\n%s\nrun:\n%s", dry, out)
	}
	if (dryErr == nil) != (err == nil) {
		t.Errorf("dry run: %v, run: %v", dryErr, err)
	}
	h.WaitForJobs()
	return out
}

func (h *home) owners() string {
	return dbtest.Get[string](h.Env, `select coalesce(string_agg(d.title || '@' || t.name, ', ' order by d.title, t.name), '') from documents d join tenants t on t.id = d.tenant_id`)
}

func (h *home) upload(t *testing.T, content string) model.ID {
	t.Helper()
	res, err := h.App.Services.Ingestor().Ingest(as(t.Context(), h.anna.Tenant), model.IngestRequest{Tenant: h.anna.Tenant,
		Files: []model.IngestFile{{Name: "test.pdf", Data: strings.NewReader(content)}}})
	if err != nil || res.Items[0].DocumentID == "" {
		t.Fatal(err, res)
	}
	h.WaitForJobs()
	return res.Items[0].DocumentID
}

// Everything at once: no number of paperless may be missing in the report.
func TestNothingVanishes(t *testing.T) {
	t.Parallel()
	s := household("2")
	s.document(20, "large.txt", strings.Repeat("large ", 200_000), fields{"title": "Large"})
	s.document(21, "copy.pdf", "%PDF-1.4 one", nil)
	s.document(22, "test.pdf", "%PDF-1.4 test", fields{"tags": []int{5}})
	s.document(23, "linked.txt", "linked", fields{"title": "Linked", "owner": 2})
	s.field(23, 3, "value_document_ids", []int{1, 20})
	h := realHome(t, s)
	h.setMapping(t, mappingText)
	doc := h.upload(t, "%PDF-1.4 test")
	h.Exec(`update documents set status = 'trashed', trashed_from = 'inbox', trashed_at = now() where id = $1`, doc)

	out := h.same(t)
	has(t, out, "Anna: 2 documents", "not imported (1):\n  4", "larger than MAX_UPLOAD_MB allows. Raise that and start again (1):\n  20", "lies in the trash of aktenfuchs. Restore it or delete it for good, and start again (1):\n  22",
		"was there already, title and tags of paperless are not used (1):\n  21", "without that link (2):\n  1 23", "1 links between documents made, 4 not possible")
	if got := dbtest.Get[string](h.Env, `select status || ' ' || ai_policy from documents where id = $1`, doc); got != "trashed none" {
		t.Errorf("the document in the trash: %s", got)
	}

	// Again: nothing new, and what needs somebody is still there.
	before := h.owners()
	out = h.same(t)
	has(t, out, "Anna: 0 documents", "3 imported before", "start again (1):\n  20", "start again (1):\n  22")
	if got := h.owners(); got != before {
		t.Errorf("the second run changed %s to %s", before, got)
	}

	// Deleted for good, it comes with what paperless knows.
	h.Exec(`delete from documents where id = $1`, doc)
	has(t, h.same(t), "Anna: 1 documents")
	if got := h.owners(); !strings.Contains(got, "test.pdf@Anna") {
		t.Errorf("documents: %s", got)
	}
}

func TestStoppedRunTellsWhatItDid(t *testing.T) {
	t.Parallel()
	h := newHome(t, household("2"))
	h.in.before = func(name string) error {
		if name == "shop.docx" {
			return fmt.Errorf("power cut")
		}
		return nil
	}
	out, err := h.run(t)
	if err == nil {
		t.Fatal("no error")
	}
	has(t, out, "Without text in paperless, will be read again (1):\n  3", "not imported (1):\n  4")
	h.in.before = nil
	has(t, h.mustRun(t, "--limit", "1"), "1 documents are left for the next run")
}

// The docs say: try a few, look at them, then import everything. Here the look
// shows that a document has another owner.
func TestCorrectedOwner(t *testing.T) {
	t.Parallel()
	for name, mapping := range map[string]string{
		"one document": `{"owners": {"anna": "Anna"}, "noOwner": "Anna", "assign": [{"to": "Ben", "documents": [1]}], "timeZone": "Europe/Berlin"}`,
		"all":          `{"owners": {"anna": "Ben"}, "noOwner": "Ben", "timeZone": "Europe/Berlin"}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := realHome(t, notes(3))
			h.same(t, "--limit", "2")
			h.setMapping(t, mapping)
			list := map[string]string{"one document": "(1):\n  1", "all": "(2):\n  1 2"}[name]
			has(t, h.same(t), "They stay there, move them by hand "+list)
			want := map[string]string{"one document": "Note 1@Anna, Note 2@Anna, Note 3@Anna", "all": "Note 1@Anna, Note 2@Anna, Note 3@Ben"}[name]
			if got := h.owners(); got != want {
				t.Errorf("documents: %s", got)
			}
			// Moved by hand, as the report says: then there is nothing to say.
			h.Exec(`delete from documents where title in ('Note 1', 'Note 2')`)
			h.Exec(`insert into documents (tenant_id, title, status, original_sha256) select $1, 'moved', 'filed', sha256 from import_items where external_id in ('1', '2')`, h.ben.Tenant)
			if out := h.same(t); strings.Contains(out, "by hand") || name == "all" && strings.Contains(out, "Imported before") {
				t.Errorf("still a complaint:\n%s", out)
			}
			h.Exec(`delete from documents where title = 'moved'`)
			has(t, h.same(t), "Not imported again (2):\n  1 2")
		})
	}
}

// Two installations under one name, and a new version of a document.
func TestAnotherInstallation(t *testing.T) {
	t.Parallel()
	h := realHome(t, notes(3))
	h.same(t)
	other := &sheet{version: "2", files: map[string]string{}, pk: 1000}
	other.add("auth.user", 1, fields{"username": "anna"})
	other.add("documents.tag", 5, fields{"name": "medical"})
	other.document(1, "will.txt", "the will", fields{"title": "Last will", "tags": []int{5}})
	other.document(50, "fifty.txt", "fifty", fields{"title": "Fifty"})
	h.exports = other.write(t)
	mapping := strings.Replace(allToAnna, "{", `{"noAI": [{"tags": ["medical"]}], `, 1)
	h.setMapping(t, mapping)
	has(t, h.same(t), `"source" of its own in the mapping (1):`+"\n  1", "Anna: 1 documents")
	if n := dbtest.Get[int](h.Env, `select count(*) from documents where ai_policy = 'none'`); n != 0 {
		t.Error("a rule for one document has changed another one")
	}
	h.setMapping(t, strings.Replace(mapping, "{", `{"source": "second", `, 1))
	h.same(t)
	if got := h.owners(); got != "Fifty@Anna, Last will@Anna, Note 1@Anna, Note 2@Anna, Note 3@Anna" {
		t.Errorf("documents: %s", got)
	}

	s := notes(3)
	s.document(9, "note2-new.txt", "new words", fields{"root_document": 2, "version_index": 1})
	h.exports = s.write(t)
	h.setMapping(t, allToAnna)
	has(t, h.same(t), "the newer version in paperless is not taken over (1):\n  2")
}

// What does not fit is kept as text or named. The facts stored are those planned.
func TestValuesThatDoNotFit(t *testing.T) {
	t.Parallel()
	s := notes(0)
	for id, f := range map[int]fields{1: {"name": "Amount", "data_type": "monetary"}, 8: {"name": "Paid", "data_type": "boolean"},
		9: {"name": "Birth", "data_type": "date"}, 10: {"name": "Km", "data_type": "float"}, 11: {"name": "Account", "data_type": "string"}, 12: {"name": "net", "data_type": "string"},
		13: {"name": "Room", "data_type": "select"}, 14: {"name": "Number", "data_type": "string"}, 15: {"name": "Note 2", "data_type": "string"}, 16: {"name": "Tax", "data_type": "string"}} {
		s.add("documents.customfield", id, f)
	}
	long := strings.Repeat("x", 60)
	s.add("documents.tag", 20, fields{"name": long + " one"})
	s.add("documents.tag", 21, fields{"name": long + " two"})
	s.add("documents.tag", 22, fields{"name": "mail-work"})
	s.add("documents.tag", 23, fields{"name": "mail-home"})
	s.document(10, "ten.txt", "words of ten", fields{"title": "Ten", "tags": []int{20, 21, 22, 23}, "storage_path": 3, "created": "soon"})
	s.field(10, 1, "value_monetary", "USD12.50")
	s.field(10, 8, "value_bool", false)
	s.field(10, 9, "value_date", "1899-12-31")
	s.field(10, 10, "value_float", 12.5)
	s.field(10, 11, "value_text", "DE00 1234")
	s.field(10, 12, "value_text", "ca. 30 Euro")
	s.field(10, 13, "value_select", "gone")
	s.field(10, 14, "value_text", strings.TrimSpace(strings.Repeat("123456789 ", 25)))
	s.field(10, 15, "value_text", "second")
	s.field(10, 16, "value_text", "19 $")
	s.with(10, "documents.note", fields{"note": "first " + strings.Repeat("y", 200), "created": "2025-01-05T00:00:00Z", "user": 1})
	h := realHome(t, s)
	h.setMapping(t, strings.Replace(allToAnna, "{", `{"mailTags": ["mail-*"], "notes": "Note", "customFields": {"Amount": "fact:gross", "Paid": "fact:Paid", "Birth": "fact:Birth",
		"Km": "fact:Km", "Account": "fact:iban", "net": "fact:net", "Room": "fact:Room", "Number": "fact:invoice_number", "Note 2": "fact:Note 2", "Tax": "fact:tax"}, `, 1))
	out := h.same(t)
	for _, field := range []string{"Birth", "Account", "net", "Number"} {
		has(t, out, fmt.Sprintf("Custom field %q: the value does not fit and is kept as text (1):\n  10", field))
	}
	has(t, out, `Custom field "Room": the choice is not in the list`, "The date cannot be read", "1 documents have a storage path",
		`tag "`+long+` one" is longer than 60 characters`, `tags: ["`+long+` one" "`+long+` two"] become one`)
	got := dbtest.Get[string](h.Env, `select string_agg(key || '=' || value || coalesce(' ' || currency, ''), '|' order by key collate "C") from facts`)
	want := []string{"Account=DE00 1234", "Birth=1899-12-31", "Km=12.5", "Note=first", "Note 2=second", "Note 3=" + strings.Repeat("y", 180), "Note 4=" + strings.Repeat("y", 20),
		"Number=" + strings.TrimSpace(strings.Repeat("123456789 ", 18)), "Number 2=" + strings.TrimSpace(strings.Repeat("123456789 ", 7)), "Paid=false", "Room=gone",
		"gross=12.50 USD", "net (paperless)=ca. 30 Euro", "tax=19 USD"}
	if have := strings.Split(got, "|"); !slices.Equal(have, want) {
		t.Errorf("facts:\n%s\nwant:\n%s", strings.Join(have, "\n"), strings.Join(want, "\n"))
	}
	if from := dbtest.Get[string](h.Env, `select source->>'from' from documents`); from != "mail-work, mail-home" {
		t.Errorf("origin %q", from)
	}
}

// Two fields for one fact need a decision, but only where a document has both.
func TestTwoFieldsForOneFact(t *testing.T) {
	t.Parallel()
	s := notes(2)
	s.add("documents.customfield", 1, fields{"name": "Amount", "data_type": "monetary"})
	s.add("documents.customfield", 2, fields{"name": "Total", "data_type": "monetary"})
	s.field(1, 1, "value_monetary", "EUR1.00")
	s.field(2, 2, "value_monetary", "EUR2.00")
	h := realHome(t, s)
	h.setMapping(t, strings.Replace(allToAnna, "{", `{"customFields": {"Amount": "fact:gross", "Total": "fact:gross"}, `, 1))
	h.mustRun(t, "--dry-run")
	s.field(1, 2, "value_monetary", "EUR3.00")
	h.exports = s.write(t)
	out, err := h.run(t)
	if err == nil || !strings.Contains(out, `custom fields "Amount" and "Total" both become "gross", give one of them another name (1 documents)`) {
		t.Errorf("%v\n%s", err, out)
	}
	src, err := readSource(os.DirFS(h.exports))
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	if err := writeTemplate(&b, src, nil, "Europe/Berlin"); err != nil {
		t.Fatal(err)
	}
	has(t, b.String(), `"Amount": "fact:gross"`, `"Total": "fact:Total"`)
}
