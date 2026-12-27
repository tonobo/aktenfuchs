package paperless

import (
	"archive/zip"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fields = map[string]any

type row = map[string]any

// sheet builds an export in the format of the document_exporter. All people and
// documents are invented.
type sheet struct {
	version string // 2 or 3
	split   bool
	prefix  bool

	common []row
	docs   []row
	extra  map[int][]row // notes and fields by document
	files  map[string]string
	pk     int
}

func (s *sheet) next() int { s.pk++; return s.pk }

func (s *sheet) add(model string, pk int, f fields) {
	s.common = append(s.common, row{"model": model, "pk": pk, "fields": f})
}

func (s *sheet) with(doc int, model string, f fields) {
	if s.extra == nil {
		s.extra = map[int][]row{}
	}
	f["document"] = doc
	s.extra[doc] = append(s.extra[doc], row{"model": model, "pk": s.next(), "fields": f})
}

func (s *sheet) field(doc, field int, column string, value any) {
	f := fields{"field": field, "created": "2025-01-01T00:00:00Z", "value_text": nil, "value_monetary": nil, "value_document_ids": nil}
	f[column] = value
	s.with(doc, "documents.customfieldinstance", f)
}

// see lets a group read a document, or change it.
func (s *sheet) see(doc, group int, codename string) {
	s.add("guardian.groupobjectpermission", s.next(), fields{"permission": map[string]int{"view_document": 11, "change_document": 12}[codename], "content_type": 7, "object_pk": fmt.Sprint(doc), "group": group})
}

// document adds a document; content of the file is empty if it is missing.
func (s *sheet) document(id int, name, content string, f fields) {
	sum := hex.EncodeToString(md5sum(content))
	if s.version == "3" {
		h := sha256.Sum256([]byte(content))
		sum = hex.EncodeToString(h[:])
	}
	all := fields{"title": name, "content": "Text of " + name, "mime_type": "application/pdf", "checksum": sum, "created": "2025-01-02", "added": "2025-01-03T10:00:00Z",
		"original_filename": name, "tags": []int{}, "owner": 1, "correspondent": nil, "document_type": nil, "archive_serial_number": nil}
	for k, v := range f {
		all[k] = v
	}
	file := fmt.Sprintf("%04d %s", id, name)
	if s.prefix {
		file = "originals/" + file
	}
	if content != "" {
		s.files[file] = content
	}
	r := row{"model": "documents.document", "pk": id, "fields": all, "__exported_file_name__": file, "__exported_thumbnail_name__": file + "-thumbnail.webp"}
	if strings.HasSuffix(name, ".docx") {
		r["__exported_archive_name__"] = file + "-archive.pdf"
		s.files[file+"-archive.pdf"] = "%PDF-1.4 archive of " + name
	}
	s.docs = append(s.docs, r)
}

func md5sum(s string) []byte { h := md5.Sum([]byte(s)); return h[:] }

func (s *sheet) write(t testing.TB) string {
	t.Helper()
	dir := t.TempDir()
	put := func(name string, b []byte) {
		name = filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	encode := func(v any) []byte {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	rows := s.common
	for _, d := range s.docs {
		id, file := d["pk"].(int), d["__exported_file_name__"].(string)
		if !s.split {
			rows = append(append(rows, s.extra[id]...), d)
			continue
		}
		name := strings.TrimSuffix(file, filepath.Ext(file)) + "-manifest.json"
		if s.prefix {
			name = "json/" + strings.TrimPrefix(name, "originals/")
		}
		put(name, encode(append([]row{d}, s.extra[id]...)))
	}
	put("manifest.json", encode(rows))
	put("metadata.json", encode(row{"version": map[string]string{"2": "2.20.0", "3": "3.0.0"}[s.version]}))
	for name, content := range s.files {
		put(name, []byte(content))
	}
	return dir
}

func zipped(t testing.TB, dir string) string {
	t.Helper()
	name := filepath.Join(t.TempDir(), "export.zip")
	f, err := os.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	z := zip.NewWriter(f)
	if err := z.AddFS(os.DirFS(dir).(fs.StatFS)); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return name
}

// household is an export with everything that needs a decision.
func household(version string) *sheet {
	s := &sheet{version: version, files: map[string]string{}, pk: 1000}
	s.add("contenttypes.contenttype", 7, fields{"app_label": "documents", "model": "document"})
	s.add("contenttypes.contenttype", 8, fields{"app_label": "documents", "model": "tag"})
	s.add("auth.permission", 11, fields{"name": "Can view", "content_type": 7, "codename": "view_document"})
	s.add("auth.permission", 12, fields{"name": "Can change", "content_type": 7, "codename": "change_document"})
	s.add("auth.user", 1, fields{"username": "anna"})
	s.add("auth.user", 2, fields{"username": "ben"})
	s.add("auth.group", 1, fields{"name": "Parents", "permissions": []int{}})
	s.add("auth.group", 2, fields{"name": "Shop", "permissions": []int{}})
	for i, t := range []fields{
		{"name": "Inbox", "is_inbox_tag": true, "color": "#ff0000"},
		{"name": "Invoice", "color": "#00FF00", "tn_parent": 7},
		{"name": "invoices", "color": "#0000ff"},
		{"name": "gpt-auto", "color": "#0000ff"},
		{"name": "medical", "color": "#0000ff"},
		{"name": "mail-work", "color": "#0000ff"},
		{"name": "Finance", "color": "#0000ff"},
	} {
		s.add("documents.tag", i+1, t)
	}
	s.add("documents.correspondent", 1, fields{"name": "Example Energy"})
	s.add("documents.correspondent", 2, fields{"name": "Example Energy Ltd."})
	s.add("documents.documenttype", 1, fields{"name": "Contract"})
	s.add("documents.customfield", 1, fields{"name": "Amount", "data_type": "monetary"})
	s.add("documents.customfield", 2, fields{"name": "Portal", "data_type": "url"})
	s.add("documents.customfield", 3, fields{"name": "Related", "data_type": "documentlink"})
	s.add("documents.customfield", 4, fields{"name": "Firefly", "data_type": "string"})
	s.add("documents.customfield", 5, fields{"name": "Room", "data_type": "select", "extra_data": fields{"select_options": []fields{{"id": "aa", "label": "Kitchen"}, {"id": "bb", "label": "Cellar"}}}})
	s.add("documents.customfield", 6, fields{"name": "Due", "data_type": "date"})
	s.add("auditlog.logentry", 1, fields{"anything": []int{1, 2, 3}})

	s.document(1, "energy.pdf", "%PDF-1.4 one", fields{"title": "Energy bill", "tags": []int{2, 3, 4, 6}, "correspondent": 2, "document_type": 1, "archive_serial_number": 77,
		"created": "2024-12-31T23:00:00Z", "content": "page one\fpage\x00 two\f"})
	s.field(1, 1, "value_monetary", "EUR89.90")
	s.field(1, 2, "value_url", "https://example.org/portal")
	s.field(1, 3, "value_document_ids", []int{2, 3, 99})
	s.field(1, 4, "value_text", "123, https://firefly.example.org/transactions/show/456")
	s.field(1, 5, "value_select", "bb")
	s.field(1, 6, "value_date", "2025-02-01")
	s.with(1, "documents.note", fields{"note": strings.Repeat("long note ", 40), "created": "2025-01-05T00:00:00Z", "user": 1})
	s.see(1, 1, "view_document")
	s.document(2, "doctor.pdf", "%PDF-1.4 two", fields{"title": "Doctor", "tags": []int{5, 1}})
	s.document(3, "ben.pdf", "%PDF-1.4 three", fields{"title": "Ben's letter", "owner": 2, "content": ""})
	s.document(4, "missing.pdf", "", nil)
	s.document(5, "shop.docx", "PK office", fields{"title": "Offer", "owner": nil})
	s.see(5, 2, "change_document")
	s.document(6, "nobody.pdf", "%PDF-1.4 six", fields{"title": "Nobody's", "owner": nil})
	return s
}

const mappingText = `// a comment
{
  "owners": {"anna": "Anna", "ben": "Ben"},
  "noOwner": "Anna",
  "groups": {
    // another one
    "Parents": {"share": "Eltern"},
    "Shop": {"owner": "Laden"}
  },
  "assign": [{"to": "Ben", "titles": ["nobody*"]}],
  "noAI": [{"tags": ["MEDICAL"]}, {"titles": ["ben's *"], "owners": ["ben"]}],
  "tags": {"invoices": "Invoice", "Inbox": "-"},
  "dropTags": ["gpt-*"],
  "mailTags": ["mail-*"],
  "correspondents": {"Example Energy Ltd.": "Example Energy"},
  "documentTypes": {"Contract": "tag:Contract"},
  "customFields": {"Amount": "fact:gross", "Portal": "link", "Related": "documents", "Firefly": "firefly", "Room": "fact:Room", "Due": "fact:due_date"},
  "notes": "Note",
  "archiveNumber": "Archive number",
  "keepInbox": true,
  "classify": true,
  "timeZone": "Europe/Berlin"
}`
