package paperless

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/documents"
	"aktenfuchs/internal/model"
)

// standIn takes the place of package ingest. It stores what the import depends
// on and keeps the requests. TestTogether uses the real one.
type standIn struct {
	app.Ingestor
	app      *app.App
	requests map[string]model.IngestRequest // by filename
	archives map[string]string
	before   func(name string) error
}

func (s *standIn) Ingest(ctx context.Context, r model.IngestRequest) (res model.IngestResult, err error) {
	f := r.Files[0]
	if s.before != nil {
		if err := s.before(f.Name); err != nil {
			return res, err
		}
	}
	b, err := io.ReadAll(f.Data)
	if err != nil {
		return res, err
	}
	if s.requests == nil {
		s.requests, s.archives = map[string]model.IngestRequest{}, map[string]string{}
	}
	s.requests[f.Name] = r
	if r.Preset.ArchivePDF != nil {
		b, _ := io.ReadAll(r.Preset.ArchivePDF)
		s.archives[f.Name] = string(b)
	}
	h := sha256.Sum256(b)
	sum, id, out := hex.EncodeToString(h[:]), model.NewID(), model.UploadResult{Filename: f.Name}
	err = s.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		status := model.StatusInbox
		if r.Preset.Filed {
			status = model.StatusFiled
		}
		policy := or(string(r.AIPolicy), "standard")
		err := tx.QueryRow(ctx, `insert into documents (id, tenant_id, channel_id, title, status, ai_policy, original_sha256, source_kind)
			values ($1, $2, $3, $4, $5, $6, $7, 'import') on conflict (tenant_id, original_sha256) where original_sha256 is not null do nothing returning id`,
			id, r.Tenant, r.Channel, r.Preset.Title, string(status), policy, sum).Scan(&out.DocumentID)
		if errors.Is(err, pgx.ErrNoRows) {
			if policy == "none" {
				if _, err := tx.Exec(ctx, `update documents set ai_policy = 'none' where tenant_id = $1 and original_sha256 = $2`, r.Tenant, sum); err != nil {
					return err
				}
			}
			return tx.QueryRow(ctx, `select id from documents where tenant_id = $1 and original_sha256 = $2`, r.Tenant, sum).Scan(&out.DuplicateOf)
		}
		if err != nil {
			return err
		}
		for _, name := range r.Preset.Tags {
			if _, err := tx.Exec(ctx, `with t as (insert into tags (tenant_id, name) values ($1, $3) on conflict (tenant_id, lower(name)) do update set name = tags.name returning id)
				insert into document_tags (tenant_id, document_id, tag_id, source) select $1, $2, id, 'import' from t`, r.Tenant, id, name); err != nil {
				return err
			}
		}
		return nil
	})
	return model.IngestResult{Items: []model.UploadResult{out}}, err
}

func (s *standIn) Reprocess(context.Context, pgx.Tx, model.ID, model.ReprocessOptions) error {
	return nil
}

type home struct {
	*apptest.Server
	in               *standIn
	anna, ben        dbtest.Person
	shop, parents    model.ID
	slept            time.Duration
	mapping, exports string
}

func newHome(t *testing.T, s *sheet) *home {
	in := &standIn{}
	h := &home{in: in, Server: apptest.New(t, apptest.Options{Modules: []func(*app.App) error{Register, documents.Register, func(a *app.App) error {
		in.app = a
		a.Services.SetIngestor(in)
		return nil
	}}})}
	h.anna, h.ben = h.User("Anna"), h.User("Ben")
	h.shop, h.parents = h.Tenant("business", "Laden"), h.Tenant("virtual", "Eltern")
	h.Member(h.parents, h.ben.ID, "viewer", "active")
	h.setMapping(t, mappingText)
	if s != nil {
		h.exports = s.write(t)
	}
	return h
}

func (h *home) setMapping(t *testing.T, text string) {
	h.mapping = filepath.Join(t.TempDir(), "mapping.json")
	if err := os.WriteFile(h.mapping, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (h *home) run(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	c := &cli{out: &out, err: io.Discard, sleep: func(_ context.Context, d time.Duration) error { h.slept += d; return nil }}
	err := c.run(t.Context(), app.Env{App: h.App, Config: h.App.Config}, append(append([]string{"--mapping", h.mapping}, args...), h.exports))
	return out.String(), err
}

func (h *home) mustRun(t *testing.T, args ...string) string {
	t.Helper()
	out, err := h.run(t, args...)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return out
}

func has(t *testing.T, out string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(out, w) {
			t.Errorf("%q is missing in\n%s", w, out)
		}
	}
}

func TestImport(t *testing.T) {
	t.Parallel()
	variants := map[string]func(*sheet){
		"plain 2":        func(*sheet) {},
		"split 2":        func(s *sheet) { s.split = true },
		"split prefixed": func(s *sheet) { s.split, s.prefix = true, true },
		"zip 3":          func(s *sheet) { s.version = "3" },
	}
	for name, change := range variants {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := household("2")
			change(s)
			if s.version == "3" {
				s = household("3")
			}
			h := newHome(t, s)
			if s.version == "3" {
				h.exports = zipped(t, h.exports)
			}

			out := h.mustRun(t, "--dry-run")
			has(t, out, "6 documents", "Anna: 2 documents, 1 of them without AI, 1 to the inbox, 1 shared", "Ben: 2 documents, 1 of them without AI", "Laden: 1 documents",
				"original is missing in the export, not imported (1):\n  4", "Tags left behind: Inbox, gpt-auto, mail-work")
			if n := dbtest.Get[int](h.Env, `select count(*) from documents`) + dbtest.Get[int](h.Env, `select count(*) from import_items`) +
				dbtest.Get[int](h.Env, `select count(*) from channels where kind = 'import'`); n != 0 {
				t.Fatalf("a dry run wrote %d rows", n)
			}

			out = h.mustRun(t)
			has(t, out, "Imported", "Anna: 2 documents", "1 links between documents made, 2 not possible", "original is missing")
			h.checkBill(t)
			for file, want := range map[string]struct {
				tenant model.ID
				policy model.AIPolicy
				filed  bool
			}{
				"doctor.pdf": {h.anna.Tenant, model.AINone, false}, "ben.pdf": {h.ben.Tenant, model.AINone, true},
				"shop.docx": {h.shop, "", true}, "nobody.pdf": {h.ben.Tenant, "", true},
			} {
				r := h.in.requests[file]
				if r.Preset == nil || r.Tenant != want.tenant || r.AIPolicy != want.policy || r.Preset.Filed != want.filed || r.Preset.Classify == (want.policy == model.AINone) {
					t.Errorf("%s: %+v %+v", file, r, r.Preset)
				}
			}
			if h.in.archives["shop.docx"] != "%PDF-1.4 archive of shop.docx" || len(h.in.archives) != 1 {
				t.Errorf("PDF versions: %v", h.in.archives)
			}
			if p := h.in.requests["ben.pdf"].Preset.Pages; p != nil {
				t.Errorf("a document without text has pages %q", p)
			}
			if got := dbtest.Get[string](h.Env, `select string_agg(d.title || '>' || t.name || ':' || g.permission, ',') from document_grants g
				join documents d on d.id = g.document_id join tenants t on t.id = g.target_tenant`); got != "Energy bill>Eltern:read" {
				t.Errorf("shared: %s", got)
			}
			if got := dbtest.Get[string](h.Env, `select t.color || ' ' || p.name from tags t join tags p on p.id = t.parent_id where t.name = 'Invoice'`); got != "#00ff00 Finance" {
				t.Errorf("tag: %s", got)
			}
			if n := dbtest.Get[int](h.Env, `select count(*) from jobs`); n != 0 {
				t.Errorf("the import queued %d jobs, perhaps notifications", n)
			}

			// Again: nothing is done twice, not even the link somebody deleted
			// or the document somebody gave away.
			h.Exec(`delete from links`)
			clear(h.in.requests)
			out = h.mustRun(t)
			has(t, out, "Anna: 0 documents")
			if len(h.in.requests) != 0 || dbtest.Get[int](h.Env, `select count(*) from links`) != 0 {
				t.Errorf("a second run imported %d again\n%s", len(h.in.requests), out)
			}
		})
	}
}

func (h *home) checkBill(t *testing.T) {
	t.Helper()
	r := h.in.requests["energy.pdf"]
	if r.Preset == nil {
		t.Fatal("the bill was not imported")
	}
	p := r.Preset
	if r.Tenant != h.anna.Tenant || r.AIPolicy != "" || r.Source.Kind != model.SourceImport || r.Source.From != "mail-work" || !p.Filed || !p.Classify {
		t.Errorf("request %+v", r)
	}
	if !r.AddedAt.Equal(time.Date(2025, 1, 3, 10, 0, 0, 0, time.UTC)) || p.DocDate != "2025-01-01" {
		t.Errorf("added %v, dated %s", r.AddedAt, p.DocDate)
	}
	if p.Title != "Energy bill" || p.Correspondent != "Example Energy" || !slices.Equal(p.Tags, []string{"Invoice", "Contract"}) || !slices.Equal(p.Pages, []string{"page one", "page two"}) {
		t.Errorf("preset %+v", p)
	}
	facts := map[string]string{}
	for _, f := range p.Facts {
		facts[f.Key] = string(f.Type) + " " + f.Value + " " + f.Currency
		if len(f.Value) > maxNote {
			t.Errorf("%s has %d bytes", f.Key, len(f.Value))
		}
	}
	for key, want := range map[string]string{"gross": "money 89.90 EUR", "Room": "text Cellar ", "due_date": "date 2025-02-01 ", "Archive number": "number 77 "} {
		if facts[key] != want {
			t.Errorf("%s = %q", key, facts[key])
		}
	}
	var note strings.Builder
	for _, key := range []string{"Note", "Note 2", "Note 3"} {
		note.WriteString(strings.TrimPrefix(strings.TrimSuffix(facts[key], " "), "text ") + " ")
	}
	if note.String() != strings.Repeat("long note ", 40) {
		t.Errorf("note %q", note.String())
	}
	if len(p.Links) != 3 || p.Links[0].URL != "https://example.org/portal" || p.Links[1].TargetID != "123" || p.Links[2].TargetID != "456" || p.Links[2].URL == "" {
		t.Errorf("links %+v", p.Links)
	}
}

// Versions of paperless 3: one document with the newest file and text.
func TestVersionsAndTrash(t *testing.T) {
	t.Parallel()
	s := household("3")
	s.document(10, "v0.pdf", "%PDF-1.4 v0", fields{"title": "Lease", "tags": []int{2}, "content": "old"})
	s.document(12, "v2.pdf", "%PDF-1.4 v2", fields{"title": "ignored", "root_document": 10, "version_index": 2, "content": "newest"})
	s.document(13, "v1.pdf", "%PDF-1.4 v1", fields{"root_document": 10, "version_index": 1, "content": "older"})
	s.document(14, "gone.pdf", "%PDF-1.4 gone", fields{"deleted_at": "2025-01-01T00:00:00Z"})
	h := newHome(t, s)
	has(t, h.mustRun(t), "7 documents, 1 in the trash and 2 older versions left out")
	r := h.in.requests["v2.pdf"]
	if r.Preset == nil || r.Preset.Title != "Lease" || !slices.Equal(r.Preset.Pages, []string{"newest"}) || !slices.Equal(r.Preset.Tags, []string{"Invoice"}) {
		t.Errorf("%+v", r.Preset)
	}
	for _, name := range []string{"v0.pdf", "v1.pdf", "gone.pdf"} {
		if _, ok := h.in.requests[name]; ok {
			t.Errorf("%s was imported", name)
		}
	}
}

func TestMappingMustBeComplete(t *testing.T) {
	t.Parallel()
	h := newHome(t, household("2"))
	replace := func(old, new string) string {
		if !strings.Contains(mappingText, old) {
			t.Fatalf("%q is not in the mapping", old)
		}
		return strings.Replace(mappingText, old, new, 1)
	}
	for name, c := range map[string]struct{ text, want string }{
		"owner missing":       {replace(`, "ben": "Ben"`, ""), `owner "ben" is not in the mapping`},
		"owner open":          {replace(`"ben": "Ben"`, `"ben": "?"`), "not decided"},
		"owner unknown":       {replace(`"ben": "Ben"`, `"ben": "Carl"`), `no person or business "Carl"`},
		"virtual owner":       {replace(`"ben": "Ben"`, `"ben": "Eltern"`), `no person or business "Eltern"`},
		"group missing":       {replace(`"Parents": {"share": "Eltern"},`, ""), `group "Parents" is not in the mapping`},
		"rule without effect": {replace("MEDICAL", "medicla"), `noAI, rule 1 fits no document: {"tags":["medicla"]}`},
		"field missing":       {replace(`"Room": "fact:Room", `, ""), `custom field "Room" is not in the mapping`},
	} {
		h.setMapping(t, c.text)
		if out, err := h.run(t); err == nil || !strings.Contains(out, c.want) {
			t.Errorf("%s: %v\n%s", name, err, out)
		}
	}
	for name, text := range map[string]string{
		"typing error": replace(`"noAI"`, `"noAi_"`), "empty rule": replace(`{"tags": ["MEDICAL"]}`, "{}"), "bad pattern": replace("MEDICAL", "[x"),
		"share and owner": replace(`{"share": "Eltern"}`, `{"share": "Eltern", "owner": "Ben"}`), "time zone": replace("Europe/Berlin", "Europe/Nowhere"),
		"two values": mappingText + "{}",
	} {
		h.setMapping(t, text)
		if _, err := h.run(t); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if len(h.in.requests) > 0 || dbtest.Get[int](h.Env, `select count(*) from documents`) > 0 {
		t.Error("something was imported with an incomplete mapping")
	}
}

// The template can be read back, and nothing that a person has to decide has a
// silent answer.
func TestTemplate(t *testing.T) {
	t.Parallel()
	h := newHome(t, household("2"))
	name := filepath.Join(t.TempDir(), "mapping.json")
	c := &cli{out: io.Discard, err: io.Discard}
	env := app.Env{App: h.App, Config: h.App.Config}
	if err := c.run(t.Context(), env, []string{"--write-mapping", name, h.exports}); err != nil {
		t.Fatal(err)
	}
	if err := c.run(t.Context(), env, []string{"--write-mapping", name, h.exports}); !errors.Is(err, os.ErrExist) {
		t.Errorf("wrote over a mapping: %v", err)
	}
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	m, err := parseMapping(b)
	if err != nil {
		t.Fatalf("%v\n%s", err, b)
	}
	if m.Owners["anna"] != "Anna" || m.NoOwner != "?" || m.Groups["Parents"].Share != "?" || m.Tags["Inbox"] != "-" || m.CustomFields["Amount"] != "fact:gross" ||
		m.CustomFields["Related"] != "documents" || m.CustomFields["Firefly"] != "firefly" {
		t.Errorf("%+v", m)
	}
	h.mapping = name
	if out, err := h.run(t, "--dry-run"); err == nil || !strings.Contains(out, "noOwner is not decided yet (2 documents)") {
		t.Errorf("%v\n%s", err, out)
	}
}

// Stopped in the middle, the next run goes on where it was, finishes the
// document it was at and tells no lies about duplicates.
func TestResume(t *testing.T) {
	t.Parallel()
	h := newHome(t, household("2"))
	stop := errors.New("power cut")
	h.in.before = func(name string) error {
		if name == "ben.pdf" {
			return stop
		}
		return nil
	}
	if _, err := h.run(t); !errors.Is(err, stop) {
		t.Fatalf("err = %v", err)
	}
	// As if the cut had come right after the first one was stored.
	h.Exec(`update import_items set finished_at = null where external_id = '1'`)
	h.Exec(`update shares set revoked_at = now()`)
	h.in.before = nil
	clear(h.in.requests)
	out := h.mustRun(t)
	if _, ok := h.in.requests["doctor.pdf"]; ok {
		t.Error("a finished document was imported again")
	}
	if strings.Contains(out, "was there already") {
		t.Errorf("its own document is called a duplicate\n%s", out)
	}
	if n := dbtest.Get[int](h.Env, `select count(*) from document_grants`); n != 1 {
		t.Errorf("%d shares after resuming", n)
	}
	if n := dbtest.Get[int](h.Env, `select count(*) from documents`); n != 5 {
		t.Errorf("%d documents", n)
	}
}

// A file that is private in one place is private everywhere, and a rule that is
// added later still counts.
func TestNoAI(t *testing.T) {
	t.Parallel()
	s := household("2")
	s.document(20, "copy-a.pdf", "%PDF-1.4 same", nil)
	s.document(21, "copy-b.pdf", "%PDF-1.4 same", fields{"tags": []int{5}})
	s.document(22, "there.pdf", "%PDF-1.4 there", fields{"tags": []int{5}})
	h := newHome(t, s)
	sum := sha256.Sum256([]byte("%PDF-1.4 there"))
	h.Exec(`insert into documents (tenant_id, title, status, original_sha256) values ($1, 'Uploaded before', 'inbox', $2)`, h.anna.Tenant, hex.EncodeToString(sum[:]))
	out := h.mustRun(t)
	has(t, out, "was there already, title and tags of paperless are not used (2):\n  21 22")
	if p := h.in.requests["copy-a.pdf"].AIPolicy; p != model.AINone {
		t.Errorf("the first copy went in with policy %q", p)
	}
	policy := func(title string) string {
		return dbtest.Get[string](h.Env, `select ai_policy from documents where title = $1`, title)
	}
	if policy("Uploaded before") != "none" {
		t.Error("the rule does not reach a file that was there")
	}
	if policy("Energy bill") != "standard" {
		t.Error("the bill has no AI")
	}
	h.setMapping(t, strings.Replace(mappingText, `"noAI": [`, `"noAI": [{"correspondents": ["example*"]}, `, 1))
	has(t, h.mustRun(t, "--dry-run"), `Set to "no AI" now`)
	if policy("Energy bill") != "standard" {
		t.Error("a dry run changed a document")
	}
	h.mustRun(t)
	if policy("Energy bill") != "none" {
		t.Error("a new rule has no effect")
	}
}

func TestLimitAndRate(t *testing.T) {
	t.Parallel()
	s := household("2")
	for i := range 4 {
		s.document(30+i, fmt.Sprintf("big%d.pdf", i), "%PDF-1.4 "+strings.Repeat(fmt.Sprint(i), 500_000), nil)
	}
	h := newHome(t, s)
	h.mustRun(t, "--limit", "1")
	if len(h.in.requests) != 1 {
		t.Errorf("%d documents with a limit of 1", len(h.in.requests))
	}
	h.mustRun(t, "--rate", "1") // 2 MB at 1 MB per minute, time stands still for the test
	if h.slept < 2*time.Minute {
		t.Errorf("waited %v", h.slept)
	}
	h.slept = 0
	clear(h.in.requests)
	h.mustRun(t, "--rate", "0")
	if h.slept != 0 {
		t.Errorf("waited %v without a limit", h.slept)
	}
}

func TestSharedTagsAreNamed(t *testing.T) {
	t.Parallel()
	h := newHome(t, household("2"))
	h.Exec(`insert into shares (owner_tenant, tag_id, target_tenant) values ($1, $2, $3)`, h.anna.Tenant, h.Tag(h.anna.Tenant, "invoice"), h.ben.Tenant)
	has(t, h.mustRun(t, "--dry-run"), "These tags are shared", "Anna: invoice → Ben")
}

func TestNotAnExport(t *testing.T) {
	t.Parallel()
	h := newHome(t, nil)
	h.exports = t.TempDir()
	if _, err := h.run(t); err == nil || !strings.Contains(err.Error(), "not an export of paperless-ngx") {
		t.Errorf("err = %v", err)
	}
	for _, content := range []string{"{}", `[{"model": "documents.document", "pk": 1, "fields": {}}`, `[{"pk": 1}, 5]`} {
		if err := os.WriteFile(filepath.Join(h.exports, "manifest.json"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := h.run(t); err == nil {
			t.Errorf("%s was accepted", content)
		}
	}
	// A manifest cannot make us read files outside of the export.
	s := household("2")
	s.docs[0]["__exported_file_name__"] = "../../../../../../etc/hostname"
	h.exports = s.write(t)
	h.setMapping(t, mappingText)
	has(t, h.mustRun(t), "original is missing in the export, not imported (2):\n  1 4")
}

// Seven thousand documents with a page or two of text must not be in memory at
// once.
func TestMemory(t *testing.T) { //nolint:paralleltest // measures the whole process
	const n = 7000
	dir := t.TempDir()
	f, err := os.Create(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(f, `[{"model": "auth.user", "pk": 1, "fields": {"username": "anna"}}`)
	text := strings.Repeat("lorem ipsum ", 170) // 2 KB, 14 MB in all
	for i := 1; i <= n; i++ {
		_, _ = fmt.Fprintf(f, `, {"model": "documents.document", "pk": %d, "fields": {"title": "Document %d", "owner": 1, "tags": [], "content": "%s"}, "__exported_file_name__": "%d.pdf"}`, i, i, text, i)
	}
	_, _ = io.WriteString(f, "]")
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := readSource(os.DirFS(dir))
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	var most uint64
	if err := s.texts(func(_ *document, got string) error {
		if len(got) != len(text) {
			return errors.New("the text is not complete")
		}
		if seen++; seen%1000 == 0 {
			runtime.GC()
			var m runtime.MemStats
			runtime.ReadMemStats(&m)
			most = max(most, m.HeapAlloc)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if seen != n || most > 9<<20 {
		t.Errorf("%d documents, %d MB in memory", seen, most>>20)
	}
}
