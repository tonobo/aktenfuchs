package export

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/deadlines"
	"aktenfuchs/internal/documents"
	"aktenfuchs/internal/firefly"
	"aktenfuchs/internal/ingest"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/push"
	"aktenfuchs/internal/webhooks"
)

func startAll(t *testing.T) *apptest.Server {
	return apptest.New(t, apptest.Options{Jobs: true, Modules: []func(*app.App) error{
		Register, documents.Register, deadlines.Register, push.Register, webhooks.Register, firefly.Register, ingest.Register,
	}})
}

// Restored with the real modules: a document from the inbox comes back without
// a word to anybody, and what was done stays done.
func TestTogether(t *testing.T) {
	t.Parallel()
	s := startAll(t)
	anna := s.User("Anna")
	doc := s.Document(anna.Tenant, "Post")
	addFile(t, s, anna.Tenant, doc, "original", "a.txt", "text/plain", 1, []byte("Rechnung über 12,30 EUR, fällig am 1.2.2025"))
	s.Exec(`update documents set status = 'inbox', filed_at = null, source_kind = 'smtp', added_at = '2025-01-10', lang = 'de', doc_date = '2025-01-01', correspondent_name = 'Example Energy',
		category_id = (select id from categories c where c.tenant_id = documents.tenant_id and key = 'electricity') where id = $1`, doc)
	s.Exec(`insert into pages (document_id, n, text, source) values ($1, 1, 'Rechnung über 12,30 EUR, fällig am 1.2.2025', 'text')`, doc)
	s.Exec(`insert into facts (document_id, key, type, value, source) values
		($1, 'due_date', 'date', '2025-02-01', 'ai'), ($1, 'cancel_by', 'date', '2025-03-01', 'ai'), ($1, 'warranty_until', 'date', '2031-02-01', 'ai')`, doc)
	if err := s.App.DB.Tx(s.AsTenant(anna.Tenant), func(ctx context.Context, tx pgx.Tx) error { return s.App.Services.Deadlines().Derive(ctx, tx, doc) }); err != nil {
		t.Fatal(err)
	}
	s.Exec(`update deadlines set done_at = now() where kind = 'due'`)
	s.Exec(`update deadlines set reminded_at = now() where kind = 'cancel_by'`)

	const state = `select concat_ws('|', d.title, d.status, d.correspondent_name, d.category_key, d.lang, d.source_kind, d.doc_date, (select string_agg(concat_ws(' ', kind, date,
		done_at is not null, reminded_at is not null), ', ' order by date) from deadlines x where x.document_id = d.id)) from documents d`
	dir := mustExport(t, s, "--tenant", "Anna")
	other := startAll(t)
	other.User("Clara")
	if out, _, err := runCLI(t, other, restore, "--tenant", "Clara", dir); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	other.WaitForJobs()
	before, after := dbtest.Get[string](s.Env, state), dbtest.Get[string](other.Env, state)
	if before != after || !strings.Contains(before, "due 2025-02-01 t f, cancel_by 2025-03-01 f t") {
		t.Errorf("before %s\nafter  %s", before, after)
	}
	if got := dbtest.Get[string](other.Env, `select coalesce(string_agg(kind, ','), '') from jobs where kind not in ('process', 'stacks.find', 'duplicates.find')`); got != "" {
		t.Errorf("the restore caused jobs: %s", got)
	}
}

// Both files of a document with a password come back, and the original is still
// known as the one that asks for it.
func TestProtectedOriginal(t *testing.T) {
	t.Parallel()
	s := startAll(t)
	anna := s.User("Anna")
	doc := s.Document(anna.Tenant, "Gehalt")
	s.Exec(`update documents set mime = 'application/pdf', doc_date = '2025-01-31' where id = $1`, doc)
	locked := addFile(t, s, anna.Tenant, doc, "original", "Lohn.pdf", "application/pdf", 1, random(3000, 1))
	made := addFile(t, s, anna.Tenant, doc, "archive", "archive.pdf", "application/pdf", 1, random(2900, 2))
	s.Exec(`update document_files set protection = 'password' where role = 'original'`)
	dir := mustExport(t, s, "--tenant", "Anna")
	found := tree(t, dir)
	main, original := "2025/Ohne-Absender/2025-01-31_Gehalt.pdf", "details/2025/2025-01-31_Gehalt/original-Passwort.pdf"
	if checksum(found[main]) != made || checksum(found[original]) != locked {
		t.Errorf("the files are in the wrong places")
	}
	if browser, err := exec.LookPath("chromium"); err == nil {
		page := string(dump(t, browser, filepath.Join(dir, "index.html")))
		own, first := strings.Index(page, `href="`+main+`" class="">Version`), strings.Index(page, `href="`+original+`" class="">Original`)
		if !strings.Contains(page, `href="`+main+`" class="title"`) || own < 0 || first < own {
			t.Errorf("index.html does not lead to the file without a password: %d %d %s", own, first, listPattern.Find([]byte(page)))
		}
	}

	other := startAll(t)
	other.User("Clara")
	if out, _, err := runCLI(t, other, restore, "--tenant", "Clara", dir); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if got := dbtest.Get[string](other.Env, `select string_agg(concat_ws(' ', role, sha256, protection), ', ' order by role desc) from document_files where role in ('original', 'archive')`); got != "original "+locked+" password, archive "+made {
		t.Errorf("came back as %s", got)
	}
}

// What is damaged in the export is really made again.
func TestDamagedDerivedFilesAreMadeAgain(t *testing.T) {
	t.Parallel()
	s := startAll(t)
	anna := s.User("Anna")
	var picture bytes.Buffer
	if err := png.Encode(&picture, image.NewGray(image.Rect(0, 0, 300, 400))); err != nil {
		t.Fatal(err)
	}
	for _, f := range []model.IngestFile{{Name: "a.png", Data: &picture}, {Name: "b.eml", Data: strings.NewReader("From: a@example.org\r\nSubject: Hi\r\nContent-Type: text/plain\r\n\r\nHello there\r\n")}} {
		res, err := s.App.Services.Ingestor().Ingest(s.AsTenant(anna.Tenant), model.IngestRequest{Tenant: anna.Tenant, Files: []model.IngestFile{f},
			Preset: &model.Preset{Title: f.Name, Pages: []string{"known text"}, Filed: true}})
		if err != nil || len(res.Items) != 1 || res.Items[0].Error != "" {
			t.Fatalf("%+v, %v", res, err)
		}
	}
	s.WaitForJobs()
	const roles = `select string_agg(role, ',' order by role) from document_files`
	if got := dbtest.Get[string](s.Env, roles); got != "archive,original,original,rendered,thumbnail" {
		t.Fatalf("made: %s", got)
	}
	for name, damaged := range map[string][]string{"all": {"2*/*/*.pdf", "details/*/*/thumbnail.jpg", "2*/*/*.html"}, "archive only": {"2*/*/*.pdf"}, "thumbnail only": {"details/*/*/thumbnail.jpg"}} {
		t.Run(name, func(t *testing.T) {
			dir := mustExport(t, s, "--tenant", "Anna")
			for _, file := range damaged {
				list, err := filepath.Glob(filepath.Join(dir, file))
				if err != nil || len(list) != 1 {
					t.Fatalf("%s: %v, %v", file, list, err)
				}
				if err := os.WriteFile(list[0], []byte("broken"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			other := startAll(t)
			other.User("Clara")
			if out, _, err := runCLI(t, other, restore, "--tenant", "Clara", dir); err != nil || !strings.Contains(out, fmt.Sprintf("%d derived files", len(damaged))) {
				t.Fatalf("%v\n%s", err, out)
			}
			other.WaitForJobs()
			if got := dbtest.Get[string](other.Env, roles); got != "archive,original,original,rendered,thumbnail" {
				t.Errorf("after the restore: %s", got)
			}
			if n := dbtest.Get[int](other.Env, `select count(*) from document_files a join document_files t on t.document_id = a.document_id and t.version = a.version
				where a.role = 'archive' and t.role = 'thumbnail'`); n != 1 {
				t.Error("the thumbnail does not belong to the archive file")
			}
		})
	}
}

// What a person has removed stays away after a restore, also when the document
// is read again. The control is a document that the machine never saw.
func TestRestoreKeepsWhatWasRemoved(t *testing.T) {
	t.Parallel()
	const words = "Stadtwerke Beispiel\nRechnung Nr. 4711\nRechnungsdatum: 15.01.2025\nBetrag 12,30 EUR, bitte überweisen Sie den Betrag."
	for name, c := range map[string]struct {
		auto   string // of the machine, "" if the export does not have it
		filled bool
	}{
		"removed":    {`{"fields": {"date": {"value": "2025-01-15", "by": 1}, "category": {"value": "CATEGORY", "by": 2}}, "facts": ["gross"], "tags": ["TAG"]}`, false},
		"never seen": {`{"fields": null, "facts": null, "tags": null}`, true},
		"old export": {"", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := startAll(t)
			anna := s.User("Anna")
			doc := s.Document(anna.Tenant, "Post")
			addFile(t, s, anna.Tenant, doc, "original", "a.txt", "text/plain", 1, []byte(words))
			s.Exec(`update documents set status = 'filed', source_kind = 'upload', doc_date = null, category_id = null where id = $1`, doc)
			s.Exec(`insert into pages (document_id, n, text, source) values ($1, 1, $2, 'text')`, doc, words)
			auto := strings.ReplaceAll(c.auto, "TAG", string(s.Tag(anna.Tenant, "Strom")))
			auto = strings.ReplaceAll(auto, "CATEGORY", dbtest.Get[string](s.Env, `select id::text from categories where tenant_id = $1 and key = 'electricity'`, anna.Tenant))
			s.Exec(`insert into document_ingest (document_id, classified_at, arrived_at, auto) values ($1, now(), now(), coalesce(nullif($2, '')::jsonb, '{}'))`, doc, auto)
			dir := mustExport(t, s, "--tenant", "Anna")
			if c.auto == "" {
				forgetMachine(t, dir)
			}
			other := startAll(t)
			clara := other.User("Clara")
			if out, _, err := runCLI(t, other, restore, "--tenant", "Clara", dir); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			other.WaitForJobs()
			again := dbtest.Get[model.ID](other.Env, `select id from documents`)
			if err := other.App.DB.Tx(other.AsTenant(clara.Tenant), func(ctx context.Context, tx pgx.Tx) error {
				return other.App.Services.Ingestor().Reprocess(ctx, tx, again, model.ReprocessOptions{OCR: true})
			}); err != nil {
				t.Fatal(err)
			}
			other.WaitForJobs()
			if date := dbtest.Get[string](other.Env, `select coalesce(doc_date::text, '') from documents`); (date != "") != c.filled {
				t.Errorf("date %q", date)
			}
			if name == "removed" {
				if got := dbtest.Get[string](other.Env, `select concat_ws(' ', auto ->> 'facts', (select key from categories where id::text = auto #>> '{fields,category,value}'),
					(select name from tags where id::text = auto #>> '{tags,0}')) from document_ingest`); got != `["gross"] electricity Strom` {
					t.Errorf("remembered: %s", got)
				}
			}
		})
	}
}

// A file that lies only in the trash is not there, and the report says so.
func TestRestoreNamesTheTrash(t *testing.T) {
	t.Parallel()
	s := startAll(t)
	anna := s.User("Anna")
	doc := s.Document(anna.Tenant, "Post")
	addFile(t, s, anna.Tenant, doc, "original", "a.txt", "text/plain", 1, []byte("words"))
	dir := mustExport(t, s, "--tenant", "Anna")
	s.Exec(`update documents set status = 'trashed', trashed_from = 'inbox', trashed_at = now()`)
	for _, args := range [][]string{{"--dry-run", dir}, {dir}} {
		out, _, err := runCLI(t, s, restore, args...)
		if err != nil || !strings.Contains(out, "0 were there already") || !strings.Contains(out, "1 documents lie in the trash of this owner") {
			t.Errorf("%v\n%s", err, out)
		}
	}
}

// forgetMachine makes an export look like one from before Metadata.Machine.
func forgetMachine(t *testing.T, dir string) {
	t.Helper()
	all := tree(t, dir)
	for name, b := range all {
		if !strings.HasSuffix(name, "/"+metadataName) {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		if m["machine"] == nil {
			t.Fatal("the export does not say what the machine did")
		}
		delete(m, "machine")
		old, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		manifest := bytes.ReplaceAll(all[manifestName], []byte(checksum(b)), []byte(checksum(old)))
		for file, content := range map[string][]byte{name: old, manifestName: manifest} {
			if err := os.WriteFile(filepath.Join(dir, file), content, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
}
