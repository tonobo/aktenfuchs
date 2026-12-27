package export

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/export/files"
	"aktenfuchs/internal/export/names"
	"aktenfuchs/internal/model"
)

const (
	pdf = "application/pdf"

	// Where archive's documents end up.
	billFile    = "2025/Stadtwerke-Beispiel/2025-03-14_Stadtwerke-Beispiel_Stromrechnung-Maerz-b.pdf"
	billDetails = "details/2025/2025-03-14_Stadtwerke-Beispiel_Stromrechnung-Maerz-b/"
	schoolFile  = "2024/Ohne-Absender/2024-12-31_Post-von-der-Schule"
)

// quietIngestor stands in for package ingest and notes what is reprocessed.
type quietIngestor struct{ app.Ingestor }

func (quietIngestor) Reprocess(ctx context.Context, tx pgx.Tx, id model.ID, o model.ReprocessOptions) error {
	if o.OCR {
		return errors.New("a restore must not recognize text again")
	}
	_, err := tx.Exec(ctx, `insert into chunks (tenant_id, document_id, idx, text) select tenant_id, id, 0, 'made anew' from documents where id = $1`, id)
	return err
}

func start(t *testing.T, change func(*config.Config), jobs bool) *apptest.Server {
	return apptest.New(t, apptest.Options{Modules: []func(*app.App) error{Register, func(a *app.App) error {
		a.Services.SetIngestor(quietIngestor{})
		return nil
	}}, Config: change, Jobs: jobs})
}

func random(n int, seed uint64) []byte {
	b := make([]byte, n)
	r := rand.New(rand.NewPCG(seed, 1))
	for i := range b {
		b[i] = byte(r.Uint32())
	}
	return b
}

func addFile(t *testing.T, s *apptest.Server, tenant, doc model.ID, role, filename, mime string, version int, b []byte) string {
	t.Helper()
	var sum string
	err := s.App.DB.Tx(s.AsTenant(tenant), func(ctx context.Context, tx pgx.Tx) error {
		ref, err := s.App.Blobs.Put(ctx, tx, tenant, bytes.NewReader(b))
		if err != nil {
			return err
		}
		sum = ref.SHA256
		_, err = tx.Exec(ctx, `insert into document_files (tenant_id, document_id, role, version, sha256, mime, size, filename) values ($1, $2, $3, $4, $5, $6, $7, $8)`,
			tenant, doc, role, version, sum, mime, ref.Size, filename)
		if err == nil && role == "original" {
			_, err = tx.Exec(ctx, `update documents set original_sha256 = $2, mime = $3, size = $4 where id = $1`, doc, sum, mime, ref.Size)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return sum
}

// archive gives anna two linked documents with everything a document can have,
// and things that must stay out of her export.
func archive(t *testing.T, s *apptest.Server) (anna, ben dbtest.Person, invoice, mail model.ID) {
	anna, ben = s.User("Anna"), s.User("Ben")
	invoice, mail = s.Document(anna.Tenant, "Stromrechnung März <b>"), s.Document(anna.Tenant, "Post von der Schule")
	s.Exec(`update documents set doc_date = '2025-03-14', lang = 'de', correspondent_name = 'Stadtwerke Beispiel', page_count = 2, source_kind = 'smtp',
		source = '{"from": "scan@example.org", "channelName": "Drucker"}', category_id = (select id from categories where tenant_id = $2 and key = 'electricity'),
		added_at = '2025-03-15 08:00:00.123456+00', filed_at = '2025-03-16 08:00+00' where id = $1`, invoice, anna.Tenant)
	s.Exec(`update documents set ai_policy = 'none', status = 'inbox', filed_at = null, added_at = '2024-12-31 10:00+00' where id = $1`, mail)
	s.Exec(`update correspondents set ibans = '{DE02120300000000202051}', aliases = '{SWB}' where tenant_id = $1`, anna.Tenant)
	original := random(3000, 1)
	addFile(t, s, anna.Tenant, invoice, "original", "Rechnung 03.pdf", pdf, 1, original)
	addFile(t, s, anna.Tenant, invoice, "archive", "", pdf, 1, original)
	addFile(t, s, anna.Tenant, invoice, "archive", "", pdf, 2, random(5000, 2))
	addFile(t, s, anna.Tenant, invoice, "thumbnail", "", "image/jpeg", 2, random(500, 3))
	addFile(t, s, anna.Tenant, mail, "original", "schule.eml", "message/rfc822", 1, []byte("Subject: Ausflug\r\n\r\nHallo"))
	addFile(t, s, anna.Tenant, mail, "rendered", "", "text/html", 1, []byte("<!doctype html><html><head><title>x</title></head><body>Ausflug</body></html>"))
	house, bill, maybe := s.Tag(anna.Tenant, "Haus"), s.Tag(anna.Tenant, "Rechnung"), s.Tag(anna.Tenant, "Vielleicht")
	s.Exec(`update tags set parent_id = $2, color = '#112233' where id = $1`, bill, house)
	s.Exec(`insert into document_tags (tenant_id, document_id, tag_id, state, source, confirmed_by_filing) values
		($1, $2, $3, 'confirmed', 'ai', true), ($1, $2, $4, 'suggested', 'ai', false)`, anna.Tenant, invoice, bill, maybe)
	s.Exec(`insert into facts (document_id, key, type, value, currency, source, confidence) values
		($1, 'gross', 'money', '89.90', 'EUR', 'einvoice', 1), ($1, 'due_date', 'date', '2025-04-01', null, 'ai', 0.75), ($1, 'Zählernummer', 'text', '4711', null, 'user', 1)`, invoice)
	s.Exec(`insert into pages (document_id, n, text, source, confidence) values ($1, 1, 'Ihr Verbrauch: Größe 42 kWh', 'mistral_ocr', 0.5), ($1, 2, 'Seite zwei', 'mistral_ocr', null), ($2, 1, 'Ausflug ins Museum', 'mail', null)`, invoice, mail)
	s.Exec(`insert into document_origins (document_id, source_kind, source, arrived_at) values ($1, 'smtp', '{"from": "scan@example.org"}', '2025-03-15 08:00+00')`, invoice)
	s.Exec(`insert into deadlines (tenant_id, document_id, kind, date, note) values ($1, $2, 'reminder', '2030-01-01', 'Zähler ablesen')`, anna.Tenant, invoice)
	s.Exec(`insert into links (document_id, kind, target_document_id, title) values ($1, 'document', $2, 'Post')`, invoice, mail)
	s.Exec(`insert into links (document_id, kind, url, title) values ($1, 'url', 'https://example.org/x', 'Portal')`, invoice)
	s.Exec(`insert into audit_log (tenant_id, document_id, user_id, actor_name, action, detail, at) values ($1, $2, $3, 'Anna', 'filed', '{"auto": false}', '2025-03-16 08:00+00')`, anna.Tenant, invoice, anna.ID)

	// Ben's document is shared with Anna, who tags it, and is linked to hers.
	secret := s.Document(ben.Tenant, "Bens Geheimnis")
	addFile(t, s, ben.Tenant, secret, "original", "geheim.pdf", pdf, 1, random(100, 9))
	s.ShareDocument(ben.Tenant, secret, anna.Tenant, "read")
	s.Exec(`insert into document_tags (tenant_id, document_id, tag_id) values ($1, $2, $3)`, anna.Tenant, secret, bill)
	s.Exec(`insert into links (document_id, kind, target_document_id, title) values ($1, 'document', $2, 'Bens Geheimnis')`, invoice, secret)
	// Ben has a tag of his own on Anna's.
	s.ShareDocument(anna.Tenant, invoice, ben.Tenant, "read")
	s.Exec(`insert into document_tags (tenant_id, document_id, tag_id) values ($1, $2, $3)`, ben.Tenant, invoice, s.Tag(ben.Tenant, "Bens Geheimnis"))
	s.Exec(`update documents set status = 'trashed', trashed_at = now() where id = $1`, s.Document(anna.Tenant, "Im Müll"))
	return anna, ben, invoice, mail
}

func runCLI(t *testing.T, s *apptest.Server, fn func(*cli) func(context.Context, app.Env, []string) error, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	var out, errOut bytes.Buffer
	c := &cli{out: &out, err: &errOut}
	err = fn(c)(t.Context(), app.Env{App: s.App, Config: s.App.Config}, args)
	return out.String(), errOut.String(), err
}

func export(c *cli) func(context.Context, app.Env, []string) error  { return c.export }
func restore(c *cli) func(context.Context, app.Env, []string) error { return c.restore }

func mustExport(t *testing.T, s *apptest.Server, args ...string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "out")
	if _, errOut, err := runCLI(t, s, export, append([]string{"--output", dir}, args...)...); err != nil {
		t.Fatalf("export: %v\n%s", err, errOut)
	}
	return dir
}

// tree reads all files below dir.
func tree(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	files := map[string][]byte{}
	err := fs.WalkDir(os.DirFS(dir), ".", func(name string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			files[name], err = os.ReadFile(filepath.Join(dir, name))
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// complete checks a volume against its own lists.
func complete(t *testing.T, files map[string][]byte) Manifest {
	t.Helper()
	var m Manifest
	if err := json.Unmarshal(files[manifestName], &m); err != nil {
		t.Fatal(err)
	}
	sums := strings.Split(strings.TrimSpace(string(files[checksumsName])), "\n")
	if len(sums) != len(files)-1 || len(m.Files) != len(files)-2 {
		t.Errorf("%d checksums and %d files in the manifest for %d files", len(sums), len(m.Files), len(files))
	}
	for _, line := range sums {
		sum, name, _ := strings.Cut(line, "  ")
		if b, ok := files[name]; !ok || checksum(b) != sum {
			t.Errorf("%s: wrong checksum or missing", name)
		}
	}
	for _, name := range []string{"README.txt", "index.html", manifestName} {
		if text := strings.ToLower(string(files[name])); !strings.Contains(text, "not encrypted") {
			t.Errorf("%s does not warn", name)
		}
	}
	for name := range files {
		if len(name) > names.MaxPath {
			t.Errorf("%s is too long for Windows", name)
		}
	}
	return m
}

func TestExportHoldsOwnDocumentsOnly(t *testing.T) {
	t.Parallel()
	s := start(t, nil, false)
	archive(t, s)
	files := tree(t, mustExport(t, s, "--tenant", "anna"))
	m := complete(t, files)
	if len(m.Documents) != 2 || m.Tenant.Name != "Anna" {
		t.Errorf("manifest: %+v", m.Documents)
	}
	for name, b := range files {
		for _, foreign := range []string{"Geheimnis", "Im Müll"} {
			if bytes.Contains(b, []byte(foreign)) || strings.Contains(name, "Geheim") {
				t.Errorf("%s holds %q", name, foreign)
			}
		}
	}
	for _, name := range []string{billFile, billDetails + "archive.pdf", billDetails + "thumbnail.jpg", billDetails + metadataName, schoolFile + ".eml"} {
		if files[name] == nil {
			t.Errorf("%s is missing", name)
		}
	}
	if !bytes.Equal(files[billDetails+"archive.pdf"], random(5000, 2)) {
		t.Error("the archive file is not the newest version")
	}
	if b := files[schoolFile+".html"]; !bytes.Contains(b, []byte("Content-Security-Policy")) {
		t.Errorf("a rendered mail without protection: %s", b)
	}
}

var idPattern = regexp.MustCompile(`"(id|documentId)":"[0-9a-f-]{36}"`)

// What comes back is what was exported, down to the last field: a second export
// of the restored documents has the same metadata.
func TestRoundTrip(t *testing.T) {
	t.Parallel()
	s := start(t, nil, false)
	archive(t, s)
	first := mustExport(t, s, "--tenant", "Anna")
	before := tree(t, first)

	other := start(t, nil, false)
	clara := other.User("Clara")
	if _, _, err := runCLI(t, other, restore, first); err == nil {
		t.Error("an unknown owner was accepted")
	}
	out, _, err := runCLI(t, other, restore, "--dry-run", "--tenant", "Clara", first)
	if err != nil || !strings.Contains(out, "2 documents would be restored") || dbtest.Get[int](other.Env, `select count(*) from documents`) != 0 {
		t.Fatalf("dry run: %v\n%s", err, out)
	}
	for i, want := range []string{"2 documents restored, 0 were there", "0 documents restored, 2 were there"} {
		if out, _, err := runCLI(t, other, restore, "--tenant", "Clara", first); err != nil || !strings.Contains(out, want) {
			t.Fatalf("run %d: %v\n%s", i, err, out)
		}
	}
	after := tree(t, mustExport(t, other, "--tenant", "Clara"))
	compare(t, before, after, func(b []byte) []byte { return b }) // even the ids
	if n := dbtest.Get[int](other.Env, `select count(*) from chunks where tenant_id = $1`, clara.Tenant); n != 2 {
		t.Errorf("%d documents were indexed", n)
	}
	if n := dbtest.Get[int](other.Env, `select count(*) from document_ingest where not classify and arrived_at is not null`); n != 2 {
		t.Errorf("%d restored documents are left alone by AI and notifications", n)
	}
	var m1, m2 Manifest
	_ = json.Unmarshal(before[manifestName], &m1)
	_ = json.Unmarshal(after[manifestName], &m2)
	if v1, v2 := fmt.Sprint(m1.Vocabulary), fmt.Sprint(m2.Vocabulary); v1 != v2 {
		t.Errorf("vocabulary:\n%s\n%s", v1, v2)
	}

	// In the same database the ids are taken, and nothing is said about whose
	// they are.
	s.User("Clara")
	if out, _, err := runCLI(t, s, restore, "--tenant", "Clara", first); err != nil || !strings.Contains(out, "2 documents restored") {
		t.Fatalf("%v\n%s", err, out)
	}
	compare(t, before, tree(t, mustExport(t, s, "--tenant", "Clara")), func(b []byte) []byte { return idPattern.ReplaceAll(b, nil) })
	if n := dbtest.Get[int](s.Env, `select count(*) from document_grants g join documents d on d.id = g.document_id join tenants t on t.id = d.tenant_id where t.name = 'Clara'`); n != 0 {
		t.Errorf("a restored document is shared with %d others", n)
	}
}

func compare(t *testing.T, before, after map[string][]byte, normal func([]byte) []byte) {
	t.Helper()
	docs := 0
	for name, b := range before {
		if !strings.HasPrefix(name, "20") && !strings.HasPrefix(name, "details/") {
			continue
		}
		docs++
		if got := after[name]; !bytes.Equal(normal(b), normal(got)) {
			t.Errorf("%s differs:\n%.3000s\n%.3000s", name, b, got)
		}
	}
	if docs != 7 {
		t.Errorf("compared %d files", docs)
	}
}

func TestRestoreKeepsTheStricterRule(t *testing.T) {
	t.Parallel()
	s := start(t, nil, false)
	anna, _, _, mail := archive(t, s)
	dir := mustExport(t, s, "--tenant", "Anna")
	// The document was switched to AI after the export: the export wins.
	s.Exec(`update documents set ai_policy = 'standard' where id = $1`, mail)
	if out, _, err := runCLI(t, s, restore, dir); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if p := dbtest.Get[string](s.Env, `select ai_policy from documents where id = $1`, mail); p != "none" {
		t.Errorf("policy %s", p)
	}
	// An owner without AI gets everything without AI.
	clara := s.User("Clara")
	s.Exec(`update tenants set ai_policy_default = 'none' where id = $1`, clara.Tenant)
	// And tags that the owner shares are named, because they share again.
	s.Exec(`insert into shares (owner_tenant, tag_id, target_tenant) values ($1, $2, $3)`, clara.Tenant, s.Tag(clara.Tenant, "rechnung"), anna.Tenant)
	out, _, err := runCLI(t, s, restore, "--tenant", "Clara", dir)
	if err != nil || !strings.Contains(out, "rechnung → Anna") {
		t.Errorf("%v\n%s", err, out)
	}
	if n := dbtest.Get[int](s.Env, `select count(*) from documents where tenant_id = $1 and ai_policy = 'none'`, clara.Tenant); n != 2 {
		t.Errorf("%d documents without AI", n)
	}
}

func TestRestoreRefusesDamagedAndForeignPaths(t *testing.T) {
	t.Parallel()
	s := start(t, nil, false)
	archive(t, s)
	s.User("Clara")
	dir := mustExport(t, s, "--tenant", "Anna")
	name := filepath.Join(dir, billFile)
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	b[100]++
	if err := os.WriteFile(name, b, 0o600); err != nil {
		t.Fatal(err)
	}
	out, _, err := runCLI(t, s, restore, "--tenant", "Clara", dir)
	if err == nil || !strings.Contains(out, "1 documents restored, 0 were there already, 1 failed") || !strings.Contains(out, "damaged") {
		t.Errorf("%v\n%s", err, out)
	}
	if n := dbtest.Get[int](s.Env, `select count(*) from documents d join tenants t on t.id = d.tenant_id where t.name = 'Clara'`); n != 1 {
		t.Errorf("%d documents, half of one may be stored", n)
	}

	outside := filepath.Join(filepath.Dir(dir), "outside.pdf")
	if err := os.WriteFile(outside, b, 0o600); err != nil {
		t.Fatal(err)
	}
	src, done, err := files.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	for _, path := range []string{"../outside.pdf", outside} {
		if f, err := src.Open(path); err == nil {
			_ = f.Close()
			t.Errorf("%s was opened", path)
		}
	}
}

// Only the original is irreplaceable. A damaged or lost derived file is left out,
// made again and reported.
func TestRestoreWithDamagedDerivedFiles(t *testing.T) {
	t.Parallel()
	s := start(t, nil, false)
	archive(t, s)
	dir := mustExport(t, s, "--tenant", "Anna")
	for _, name := range []string{billDetails + "archive.pdf", schoolFile + ".html"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("broken"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(filepath.Join(dir, billDetails+"thumbnail.jpg")); err != nil {
		t.Fatal(err)
	}
	other := start(t, nil, false)
	other.User("Clara")
	for _, args := range [][]string{{"--dry-run"}, {}} {
		out, _, err := runCLI(t, other, restore, append(args, "--tenant", "Clara", dir)...)
		if err != nil || !strings.Contains(out, "0 failed") || !strings.Contains(out, billDetails+"archive.pdf") ||
			!strings.Contains(out, billDetails+"thumbnail.jpg") || !strings.Contains(out, schoolFile+".html") {
			t.Errorf("%v: %v\n%s", args, err, out)
		}
	}
	if got := dbtest.Get[string](other.Env, `select string_agg(role, ',' order by role) from document_files`); got != "original,original" {
		t.Errorf("files: %s", got)
	}
	if n := dbtest.Get[int](other.Env, `select count(*) from blobs`); n != 2 {
		t.Errorf("%d files stored, the damaged ones must not be", n)
	}
	if n := dbtest.Get[int](other.Env, `select count(*) from chunks`); n != 2 {
		t.Errorf("%d documents are processed again", n)
	}
}

// Volumes: as many as needed, none larger than allowed, each complete, and all
// of them together have everything.
func TestVolumes(t *testing.T) {
	t.Parallel()
	s := start(t, nil, false)
	anna := s.User("Anna")
	const n = 40
	for i := range n {
		doc := s.Document(anna.Tenant, fmt.Sprintf("Dokument %d", i))
		s.Exec(`update documents set doc_date = date '2020-01-01' + $2::int * 20 where id = $1`, doc, i)
		s.Exec(`insert into pages (document_id, n, text, source) values ($1, 1, repeat('wort ' || $2 || ' ', 500), 'text')`, doc, fmt.Sprint(i))
		addFile(t, s, anna.Tenant, doc, "original", "a.pdf", pdf, 1, random(50_000+i*2000, uint64(i)))
	}
	for _, format := range []string{formatZIP, formatTar, formatISO} {
		t.Run(format, func(t *testing.T) {
			dir := mustExport(t, s, "--tenant", "Anna", "--format", format, "--volume-size", "1M")
			list, err := os.ReadDir(dir)
			if err != nil || len(list) < 4 || len(list) > 7 {
				t.Fatalf("%d volumes, %v", len(list), err)
			}
			seen := map[model.ID]bool{}
			var unpacked []string
			for _, e := range list {
				info, err := e.Info()
				if err != nil || info.Size() > 1_000_000 {
					t.Errorf("%s has %d bytes, %v", e.Name(), info.Size(), err)
				}
				files := unpack(t, filepath.Join(dir, e.Name()), &unpacked)
				m := complete(t, files)
				if m.Volumes != len(list) {
					t.Errorf("volume %d of %d, there are %d", m.Volume, m.Volumes, len(list))
				}
				for _, d := range m.Documents {
					seen[d.ID] = true
				}
			}
			if len(seen) != n {
				t.Errorf("%d documents in all volumes", len(seen))
			}
			other := start(t, nil, false)
			other.User("Clara")
			out, _, err := runCLI(t, other, restore, append([]string{"--tenant", "Clara"}, unpacked...)...)
			if err != nil || !strings.Contains(out, "40 documents restored") {
				t.Errorf("%v\n%s", err, out)
			}
		})
	}
	if _, _, err := runCLI(t, s, export, "--tenant", "Anna", "--iso", "--volume-size", "100K", "--output", t.TempDir()); err == nil {
		t.Error("a tiny volume was accepted")
	}
}

// unpack reads a volume with bsdtar and adds what the import can read to paths.
func unpack(t *testing.T, name string, paths *[]string) map[string][]byte {
	t.Helper()
	if _, err := exec.LookPath("bsdtar"); err != nil {
		t.Skip("bsdtar is not installed")
	}
	dir := t.TempDir()
	if out, err := exec.Command("bsdtar", "-xf", name, "-C", dir).CombinedOutput(); err != nil || len(out) > 0 {
		t.Fatalf("bsdtar: %v\n%s", err, out)
	}
	if filepath.Ext(name) != ".iso" {
		*paths = append(*paths, name) // the import reads ZIP and tar files itself
	} else {
		*paths = append(*paths, dir)
	}
	return tree(t, dir)
}

// A file almost as large as the volume fits, one that is larger gives a clear
// error that names the document by id only.
func TestFileNearVolumeSize(t *testing.T) {
	t.Parallel()
	for _, format := range []string{formatZIP, formatTar, formatISO} {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			s := start(t, nil, false)
			anna := s.User("Anna")
			doc := s.Document(anna.Tenant, "Groß")
			addFile(t, s, anna.Tenant, doc, "original", "a.pdf", pdf, 1, random(1_800_000, 1))
			small := s.Document(anna.Tenant, "Klein")
			addFile(t, s, anna.Tenant, small, "original", "a.pdf", pdf, 1, random(50_000, 2))
			dir := mustExport(t, s, "--tenant", "Anna", "--format", format, "--volume-size", "2M")
			var ignore []string
			for i, name := range []string{"-1of2.", "-2of2."} {
				list, _ := filepath.Glob(filepath.Join(dir, "*"+name+format))
				if len(list) != 1 {
					t.Fatalf("volume %d is missing", i+1)
				}
				complete(t, unpack(t, list[0], &ignore))
			}
			_, _, err := runCLI(t, s, export, "--tenant", "Anna", "--format", format, "--volume-size", "1.8M", "--output", t.TempDir())
			if !errors.Is(err, errTooSmall) || !strings.Contains(err.Error(), string(doc)) || strings.Contains(err.Error(), "Groß") {
				t.Errorf("err = %v", err)
			}
		})
	}
}

func TestSinceAndStandardOutput(t *testing.T) {
	t.Parallel()
	s := start(t, nil, false)
	anna, _, invoice, mail := archive(t, s)
	s.Exec(`update document_changes set changed_at = case when document_id = $1 then '2025-03-16 08:00+00' else timestamptz '2025-01-01' end`, invoice)
	names := func(since string) []model.ID {
		out, _, err := runCLI(t, s, export, "--tenant", string(anna.Tenant), "--format", "tar", "--output", "-", "--since", since)
		if err != nil {
			t.Fatal(err)
		}
		files := map[string][]byte{}
		for r := tar.NewReader(strings.NewReader(out)); ; {
			h, err := r.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			if files[h.Name], err = io.ReadAll(r); err != nil {
				t.Fatal(err)
			}
		}
		m := complete(t, files)
		if m.Since == nil || len(m.Existing) != 2 {
			t.Errorf("since %v, %d existing", m.Since, len(m.Existing))
		}
		var ids []model.ID
		for _, d := range m.Documents {
			ids = append(ids, d.ID)
		}
		return ids
	}
	if ids := names("7d"); len(ids) != 0 {
		t.Errorf("nothing has changed, got %v", ids)
	}
	if ids := names("2025-03-16"); !slices.Equal(ids, []model.ID{invoice}) {
		t.Errorf("filed on that day: %v", ids)
	}
	s.Exec(`insert into document_tags (tenant_id, document_id, tag_id) values ($1, $2, $3)`, anna.Tenant, mail, s.Tag(anna.Tenant, "Neu"))
	if ids := names("1h"); !slices.Equal(ids, []model.ID{mail}) {
		t.Errorf("a new tag: %v", ids)
	}
}

func TestDamagedFileDoesNotStopTheExport(t *testing.T) {
	t.Parallel()
	sum := checksum(random(5000, 2))
	for _, format := range []string{formatDir, formatZIP, formatTar, formatISO} {
		for damage, sql := range map[string]string{
			"lost":    `delete from blob_chunks where tenant_id = $1 and sha256 = $2`,
			"changed": `update blob_chunks set data = set_byte(data, 7, get_byte(data, 7) # 1) where tenant_id = $1 and sha256 = $2`,
		} {
			t.Run(format+" "+damage, func(t *testing.T) {
				t.Parallel()
				s := start(t, nil, false)
				anna, _, _, _ := archive(t, s)
				s.Exec(sql, anna.Tenant, sum)
				dir := filepath.Join(t.TempDir(), "x")
				_, errOut, err := runCLI(t, s, export, "--tenant", "Anna", "--output", dir, "--format", format)
				if err == nil || strings.Count(errOut, "damaged in the database") != 1 || !strings.Contains(errOut, "archive.pdf") {
					t.Errorf("%v\n%s", err, errOut)
				}
				files := map[string][]byte{}
				if format == formatDir {
					files = tree(t, dir)
				} else if list, _ := filepath.Glob(filepath.Join(dir, "*."+format)); len(list) == 1 {
					files = unpack(t, list[0], new([]string))
				}
				size := 0
				for name, b := range files { // names on a disc are shorter
					if strings.HasSuffix(name, "/archive.pdf") {
						size = len(b)
					}
				}
				if size != 5000 {
					t.Errorf("%d bytes in the place of the damaged file", size)
				}
			})
		}
	}
}

func TestAllTenants(t *testing.T) {
	t.Parallel()
	s := start(t, nil, false)
	archive(t, s)
	s.Tenant("virtual", "Eltern")
	dir := mustExport(t, s, "--all")
	list, err := os.ReadDir(dir)
	if err != nil || len(list) != 2 {
		t.Fatalf("%v, %v", list, err)
	}
	for _, e := range list {
		m := complete(t, tree(t, filepath.Join(dir, e.Name())))
		if want := map[string]int{"Anna": 2, "Ben": 1}[m.Tenant.Name]; len(m.Documents) != want {
			t.Errorf("%s: %d documents", m.Tenant.Name, len(m.Documents))
		}
	}
	if _, _, err := runCLI(t, s, export, "--all", "--output", dir); err == nil {
		t.Error("wrote over an older export")
	}
}

func TestBackgroundExport(t *testing.T) {
	t.Parallel()
	for name, shared := range map[string]bool{"directory": true, "database": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := start(t, func(c *config.Config) {
				if !shared {
					c.ExportDir = ""
				}
			}, true)
			anna, ben, _, _ := archive(t, s)
			c := s.As(anna)
			for _, body := range []map[string]any{
				{"tenantId": anna.Tenant, "format": "rar"}, {"tenantId": anna.Tenant, "format": "iso", "volumeSize": 5}, {"format": "tar"}} {
				if status, code := c.JSON("POST", "/exports", body, nil); status != 422 {
					t.Errorf("%v: %d %s", body, status, code)
				}
			}
			var made model.Export
			if status, code := c.JSON("POST", "/exports", map[string]any{"tenantId": anna.Tenant, "format": "iso", "volumeSize": 700_000_000}, &made); status != 201 {
				t.Fatalf("%d %s", status, code)
			}
			s.WaitForJobs()
			list := apptest.Get[model.Page[model.Export]](c, "/exports")
			if len(list.Items) != 1 || list.Items[0].State != "done" || len(list.Items[0].Volumes) != 1 {
				t.Fatalf("%+v", list)
			}
			v := list.Items[0].Volumes[0]
			path := fmt.Sprintf("/exports/%s/volumes/%d", made.ID, v.N)
			resp := c.Request("GET", path, nil, nil)
			b, err := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if err != nil || resp.StatusCode != 200 || int64(len(b)) != v.Size || !strings.Contains(resp.Header.Get("Content-Disposition"), v.Filename) {
				t.Fatalf("%d, %d bytes, %v, %v", resp.StatusCode, len(b), resp.Header, err)
			}
			iso := filepath.Join(t.TempDir(), "x.iso")
			if err := os.WriteFile(iso, b, 0o600); err != nil {
				t.Fatal(err)
			}
			if m := complete(t, unpack(t, iso, new([]string))); len(m.Documents) != 2 {
				t.Errorf("%d documents", len(m.Documents))
			}
			resp = c.Request("GET", path, nil, http.Header{"Range": {"bytes=32769-32773"}})
			b, _ = io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != 206 || string(b) != "CD001" {
				t.Errorf("range: %d %q", resp.StatusCode, b)
			}

			// Ben sees none of it, neither can a mere editor.
			stranger := s.As(ben)
			if l := apptest.Get[model.Page[model.Export]](stranger, "/exports"); len(l.Items) != 0 {
				t.Errorf("a stranger sees %+v", l)
			}
			if status, _ := stranger.JSON("GET", path, nil, nil); status != 404 {
				t.Errorf("a stranger downloads: %d", status)
			}
			if status, _ := stranger.JSON("POST", "/exports", map[string]any{"tenantId": anna.Tenant, "format": "tar"}, nil); status != 404 {
				t.Errorf("a stranger exports: %d", status)
			}
			shop := s.Tenant("business", "Laden")
			s.Member(shop, ben.ID, "editor", "active")
			if status, _ := s.As(ben).JSON("POST", "/exports", map[string]any{"tenantId": shop, "format": "tar"}, nil); status != 404 {
				t.Errorf("an editor exports: %d", status)
			}

			if shared {
				file := dbtest.Get[string](s.Env, `select path from export_volumes`)
				if err := os.Rename(filepath.Join(s.App.Config.ExportDir, file), filepath.Join(t.TempDir(), "x")); err != nil {
					t.Fatal(err)
				}
				if status, code := c.JSON("GET", path, nil, nil); status != 503 || code != "unavailable" {
					t.Errorf("a directory that is not shared: %d %s", status, code)
				}
			}
		})
	}
}

func TestExportTooLargeForTheDatabase(t *testing.T) {
	t.Parallel()
	s := start(t, func(c *config.Config) { c.ExportDir = "" }, false)
	anna, _, _, _ := archive(t, s)
	m := &module{app: s.App, maxInDatabase: 1000, now: time.Now}
	err := m.write(s.AsTenant(anna.Tenant), model.NewID(), request{tenant: anna.Tenant, format: formatTar})
	if !errors.Is(err, errTooLarge) || !strings.Contains(err.Error(), "AKTENFUCHS_EXPORT_DIR") {
		t.Errorf("err = %v", err)
	}
}

func TestFailedExportSaysWhy(t *testing.T) {
	t.Parallel()
	s := start(t, func(c *config.Config) {
		c.ExportDir = filepath.Join(c.ExportDir, "file")
		if err := os.WriteFile(c.ExportDir, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}, true)
	anna, _, _, _ := archive(t, s)
	body := map[string]any{"tenantId": anna.Tenant, "format": "tar"}
	if status, code := s.As(anna).JSON("POST", "/exports", body, nil); status != 201 {
		t.Fatalf("%d %s", status, code)
	}
	s.WaitForJobs()
	s.Eventually("the export to fail", func() bool {
		return dbtest.Get[int](s.Env, `select count(*) from exports where state = 'failed' and error like '%AKTENFUCHS_EXPORT_DIR%'`) == 1
	})
	// The next one may begin.
	if status, code := s.As(anna).JSON("POST", "/exports", body, nil); status != 201 {
		t.Errorf("%d %s", status, code)
	}
	if status, _ := s.As(anna).JSON("POST", "/exports", body, nil); status != 409 {
		t.Errorf("two at once: %d", status)
	}
}

// Exports go when they expire, and with their tenant or the user who made them,
// from the disk and from the database.
func TestCleanup(t *testing.T) {
	t.Parallel()
	s := start(t, nil, false)
	anna, ben := s.User("Anna"), s.User("Ben")
	shop := s.Tenant("business", "Laden")
	dir := s.App.Config.ExportDir
	m := &module{app: s.App, maxInDatabase: maxInDatabase, now: time.Now}

	files := map[string]string{}
	for name, e := range map[string]struct{ tenant, user, state, age string }{
		"fresh":       {string(anna.Tenant), string(anna.ID), "done", "1 day"},
		"old":         {string(anna.Tenant), string(anna.ID), "done", "8 days"},
		"stuck":       {string(anna.Tenant), string(anna.ID), "running", "3 days"},
		"user gone":   {string(shop), string(ben.ID), "done", "1 day"},
		"tenant gone": {string(ben.Tenant), string(anna.ID), "done", "1 day"},
	} {
		id := model.NewID()
		s.Exec(`insert into exports (id, tenant_id, created_by, format, state, created_at, finished_at)
			values ($1, $2, $3, 'tar', $4, now() - $5::interval, case when $4 = 'done' then now() - $5::interval end)`, id, e.tenant, e.user, e.state, e.age)
		var sum string
		if err := s.App.DB.Tx(s.AsTenant(model.ID(e.tenant)), func(ctx context.Context, tx pgx.Tx) error {
			ref, err := s.App.Blobs.Put(ctx, tx, model.ID(e.tenant), strings.NewReader(name))
			sum = ref.SHA256
			return err
		}); err != nil {
			t.Fatal(err)
		}
		s.Exec(`insert into export_volumes (tenant_id, export_id, n, filename, size) values ($1, $2, 1, 'a.tar', 1)`, e.tenant, id)
		s.Exec(`insert into export_volumes (tenant_id, export_id, n, filename, size, sha256) values ($1, $2, 2, 'b.tar', 1, $3)`, e.tenant, id, sum)
		files[name] = filepath.Join(dir, dbtest.Get[string](s.Env, `select path from export_volumes where export_id = $1 and n = 1`, id))
	}
	s.Exec(`update blobs set touched_at = now() - interval '2 hours'`)
	files["not ours"], files["notes"] = filepath.Join(dir, "photos", string(model.NewID()), "x"), filepath.Join(dir, string(anna.Tenant), "notes", "x")
	files["crashed"] = filepath.Join(dir, string(model.NewID()), string(model.NewID()), "x.partial")
	for _, f := range files {
		if err := os.MkdirAll(filepath.Dir(f), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s.Exec(`delete from tenants where id = $1`, ben.Tenant)
	s.Exec(`delete from users where id = $1`, ben.ID)
	if err := m.cleanup(t.Context()); err != nil {
		t.Fatal(err)
	}
	for name, f := range files {
		_, err := os.Stat(f)
		if keep := slices.Contains([]string{"fresh", "stuck", "not ours", "notes"}, name); keep != (err == nil) {
			t.Errorf("%s: kept %v, %v", name, err == nil, err)
		}
	}
	if got := dbtest.Get[string](s.Env, `select string_agg(state, ',' order by created_at) from exports`); got != "failed,done" {
		t.Errorf("exports: %s", got)
	}
	if n := dbtest.Get[int](s.Env, `select count(*) from blobs`); n != 2 {
		t.Errorf("%d volumes in the database", n)
	}
}

func TestParse(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]int64{"4.3G": 4_300_000_000, "700M": 700_000_000, "25gb": 25_000_000_000, "2000000": 2_000_000, "1K": 0, "": 0, "-5M": 0, "x": 0} {
		if n, err := parseSize(in); n != want || (err == nil) != (want > 0) {
			t.Errorf("%q: %d, %v", in, n, err)
		}
	}
	now := time.Date(2025, 5, 10, 12, 0, 0, 0, time.UTC)
	for in, want := range map[string]time.Time{"7d": now.AddDate(0, 0, -7), "36h": now.Add(-36 * time.Hour), "2025-05-01T00:00:00Z": time.Date(2025, 5, 1, 0, 0, 0, 0, time.UTC)} {
		if got, err := parseSince(in, now); err != nil || !got.Equal(want) {
			t.Errorf("%q: %v, %v", in, got, err)
		}
	}
	for _, in := range []string{"", "-7d", "yesterday"} {
		if _, err := parseSince(in, now); err == nil {
			t.Errorf("%q was accepted", in)
		}
	}
}

func checksum(b []byte) string { return files.Checksum(b) }
