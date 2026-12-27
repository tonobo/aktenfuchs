package export

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/export/files"
	"aktenfuchs/internal/model"
)

// python checks a ZIP file with a reader that is not ours: all checksums, and
// what the headers say. It prints one line for each file.
const pythonZIP = `
import sys, zipfile
z = zipfile.ZipFile(sys.argv[1])
bad = z.testzip()
assert bad is None, bad
if len(sys.argv) > 2: print(len(z.infolist()))
else:
    for i in z.infolist(): print(i.filename, i.compress_type, i.flag_bits, i.file_size, "%04d-%02d-%02d" % i.date_time[:3], sep="|")
`

func python(t *testing.T, args ...string) string {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is not installed")
	}
	out, err := exec.Command("python3", append([]string{"-I", "-c", pythonZIP}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("python: %v\n%s", err, out)
	}
	return string(out)
}

// tested lets the tools that are there read the file: unzip, and bsdtar from a
// pipe, which cannot use the table at the end as some programs on phones.
func tested(t *testing.T, name string) {
	t.Helper()
	if _, err := exec.LookPath("unzip"); err == nil {
		if out, err := exec.Command("unzip", "-tqq", name).CombinedOutput(); err != nil {
			t.Errorf("unzip: %v\n%s", err, out)
		}
	}
	if _, err := exec.LookPath("bsdtar"); err == nil {
		f, err := os.Open(name)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.Close() }()
		cmd := exec.Command("bsdtar", "-xOf", "-")
		cmd.Stdin = io.MultiReader(f) // not the file itself: bsdtar would seek
		var errOut bytes.Buffer
		cmd.Stderr = &errOut
		if err := cmd.Run(); err != nil || errOut.Len() > 0 {
			t.Errorf("bsdtar: %v\n%s", err, errOut.String())
		}
	}
}

func onlyFile(t *testing.T, dir string) string {
	t.Helper()
	list, err := os.ReadDir(dir)
	if err != nil || len(list) != 1 {
		t.Fatalf("%v, %v", list, err)
	}
	return filepath.Join(dir, list[0].Name())
}

func TestZIP(t *testing.T) {
	t.Parallel()
	s := start(t, nil, false)
	archive(t, s)
	name := onlyFile(t, mustExport(t, s, "--tenant", "Anna", "--format", "zip"))
	tested(t, name)
	lines := strings.Split(strings.TrimSpace(python(t, name)), "\n")
	if !strings.HasPrefix(lines[0], "README.txt|8|2048|") {
		t.Errorf("first: %s", lines[0])
	}
	for _, want := range []string{billFile + "|0|2048|3000|2025-03-15", schoolFile + ".eml|0|2048|25|2024-12-31", billDetails + metadataName + "|8|2048|"} {
		if !slices.ContainsFunc(lines, func(l string) bool { return strings.HasPrefix(l, want) }) {
			t.Errorf("no %s in\n%s", want, strings.Join(lines, "\n"))
		}
	}
	complete(t, unpack(t, name, new([]string)))

	other := start(t, nil, false)
	other.User("Clara")
	if out, _, err := runCLI(t, other, restore, "--tenant", "Clara", name); err != nil || !strings.Contains(out, "2 documents restored") {
		t.Fatalf("%v\n%s", err, out)
	}
	compare(t, tree(t, mustExport(t, s, "--tenant", "Anna")), tree(t, mustExport(t, other, "--tenant", "Clara")), func(b []byte) []byte { return b })

	stdout, _, err := runCLI(t, s, export, "--tenant", "Anna", "--format", "zip", "--output", "-")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := zip.NewReader(strings.NewReader(stdout), int64(len(stdout))); err != nil {
		t.Errorf("standard output: %v", err)
	}
}

// One flipped byte costs one document and not the whole export. Without the
// table at the end nothing can be read, and the error says so.
func TestDamagedZIP(t *testing.T) {
	t.Parallel()
	s := start(t, nil, false)
	archive(t, s)
	good, err := os.ReadFile(onlyFile(t, mustExport(t, s, "--tenant", "Anna", "--format", "zip")))
	if err != nil {
		t.Fatal(err)
	}
	r, err := zip.NewReader(bytes.NewReader(good), int64(len(good)))
	if err != nil {
		t.Fatal(err)
	}
	other := start(t, nil, false)
	other.User("Clara")
	try := func(b []byte) (string, error) {
		name := filepath.Join(t.TempDir(), "x.zip")
		if err := os.WriteFile(name, b, 0o600); err != nil {
			t.Fatal(err)
		}
		out, _, err := runCLI(t, other, restore, "--dry-run", "--tenant", "Clara", name)
		return out, err
	}
	for _, f := range r.File {
		if f.Name != billFile && f.Name != billDetails+metadataName { // stored and compressed
			continue
		}
		at, err := f.DataOffset()
		if err != nil {
			t.Fatal(err)
		}
		b := bytes.Clone(good)
		b[at+int64(f.CompressedSize64)/2] ^= 0xff
		if out, err := try(b); err == nil || !strings.Contains(out, "1 documents would be restored") || !strings.Contains(out, "damaged") {
			t.Errorf("%s: %v\n%s", f.Name, err, out)
		}
	}
	if out, err := try(good[:len(good)-100]); err == nil || !strings.Contains(err.Error(), "incomplete") {
		t.Errorf("cut off: %v\n%s", err, out)
	}
}

func makeZIP(t *testing.T, entries map[string]string, order ...string) string {
	t.Helper()
	name := filepath.Join(t.TempDir(), "x.zip")
	f, err := os.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	z := zip.NewWriter(f)
	for _, n := range order {
		w, err := z.Create(n)
		if err == nil {
			_, err = io.WriteString(w, entries[n])
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(z.Close(), f.Close()); err != nil {
		t.Fatal(err)
	}
	return name
}

func TestHostileZIP(t *testing.T) {
	t.Parallel()
	bad := []string{"../a", "/etc/passwd", `..\a`, `C:\a`, "a/../../b", "ok"}
	src, done, err := files.Open(makeZIP(t, map[string]string{"ok": "12345"}, bad...))
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	for _, name := range bad[:5] {
		if _, err := src.Open(name); err == nil {
			t.Errorf("%s was opened", name)
		}
	}
	read := func(f files.File) (n int64, err error) {
		err = files.Read(src, f, func(r io.Reader) error { n, err = io.Copy(io.Discard, r); return err })
		return n, err
	}
	if n, err := read(files.File{Path: "ok", SHA256: checksum([]byte("12345")), Size: 5}); n != 5 || err != nil {
		t.Errorf("%d, %v", n, err)
	}
	// More than announced is never read to its end.
	if n, err := read(files.File{Path: "ok", SHA256: checksum([]byte("12")), Size: 2}); n != 3 || !errors.Is(err, files.ErrChecksum) {
		t.Errorf("%d, %v", n, err)
	}
	if _, _, err := files.Open(makeZIP(t, nil, "a", "a")); err == nil {
		t.Error("two files with one name were accepted")
	}
}

func TestByYear(t *testing.T) {
	t.Parallel()
	s := start(t, nil, true)
	anna := s.User("Anna")
	for i, day := range []string{"2025-05-01", "2023-01-01", "2025-01-01", "2023-12-31", "2023-06-01"} {
		doc := s.Document(anna.Tenant, "Brief")
		s.Exec(`update documents set doc_date = $2::date where id = $1`, doc, day)
		addFile(t, s, anna.Tenant, doc, "original", "a.pdf", pdf, 1, random(400_000, uint64(i)))
	}
	dir := mustExport(t, s, "--tenant", "Anna", "--format", "zip", "--by-year", "--volume-size", "1.2M")
	want := map[string]int{"1of3-2023": 2, "2of3-2023": 1, "3of3-2025": 2}
	list, _ := os.ReadDir(dir)
	for _, e := range list {
		m := complete(t, unpack(t, filepath.Join(dir, e.Name()), new([]string)))
		for part, n := range want {
			if strings.HasSuffix(e.Name(), "-"+part+".zip") {
				if len(m.Documents) != n {
					t.Errorf("%s: %d documents", e.Name(), len(m.Documents))
				}
				delete(want, part)
			}
		}
	}
	if len(want) != 0 || len(list) != 3 {
		t.Errorf("missing %v in %v", want, list)
	}

	// The same in the app, where the years are shown.
	c := s.As(anna)
	if status, code := c.JSON("POST", "/exports", map[string]any{"tenantId": anna.Tenant, "format": "zip", "byYear": true, "volumeSize": 500_000_000}, nil); status != 201 {
		t.Fatalf("%d %s", status, code)
	}
	s.WaitForJobs()
	v := apptest.Get[model.Page[model.Export]](c, "/exports").Items[0].Volumes
	if len(v) != 2 || *v[0].FromYear != 2023 || *v[1].ToYear != 2025 {
		t.Fatalf("%+v", v)
	}
	resp := c.Request("GET", fmt.Sprintf("/exports/%s/volumes/2", apptest.Get[model.Page[model.Export]](c, "/exports").Items[0].ID), nil, nil)
	b, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if _, zerr := zip.NewReader(bytes.NewReader(b), int64(len(b))); err != nil || zerr != nil || int64(len(b)) != v[1].Size {
		t.Errorf("%d bytes of %d, %v, %v", len(b), v[1].Size, err, zerr)
	}
}

type kept struct {
	bytes.Buffer
	closed bool
}

func (k *kept) Close() error { k.closed = true; return nil }

func TestExporterService(t *testing.T) {
	t.Parallel()
	s := start(t, nil, false)
	anna, _, _, _ := archive(t, s)
	export := func(r model.ExportRequest) (model.ExportResult, map[string]*kept) {
		made := map[string]*kept{}
		r.Tenant = anna.Tenant
		// The context has no actor: a backup runs for nobody in particular.
		res, err := s.App.Services.Exporter().Export(t.Context(), r, func(name string) (io.WriteCloser, error) {
			made[name] = &kept{}
			return made[name], nil
		})
		if err != nil {
			t.Fatal(err)
		}
		for name, k := range made {
			if _, err := zip.NewReader(bytes.NewReader(k.Bytes()), int64(k.Len())); err != nil || !k.closed {
				t.Errorf("%s: closed %v, %v", name, k.closed, err)
			}
		}
		return res, made
	}
	for _, c := range []struct {
		r    model.ExportRequest
		want model.ExportResult
	}{
		{model.ExportRequest{}, model.ExportResult{Documents: 2, Volumes: 1}},
		{model.ExportRequest{ByYear: true}, model.ExportResult{Documents: 2, Volumes: 2}},
		{model.ExportRequest{Year: 2025}, model.ExportResult{Documents: 1, Volumes: 1}},
		{model.ExportRequest{Year: 1999}, model.ExportResult{Volumes: 1}},
	} {
		if res, made := export(c.r); res != c.want || len(made) != c.want.Volumes {
			t.Errorf("%+v: %+v, %d files", c.r, res, len(made))
		}
	}
	s.Exec(`delete from blob_chunks where tenant_id = $1 and sha256 = $2`, anna.Tenant, checksum(random(5000, 2)))
	if res, _ := export(model.ExportRequest{}); res.Damaged != 1 {
		t.Errorf("%+v", res)
	}
	var none app.Services
	if _, err := none.Exporter().Export(t.Context(), model.ExportRequest{}, nil); !errors.Is(err, app.ErrUnavailable) {
		t.Errorf("err = %v", err)
	}
}

// Exports of version 1 had a folder for each document. They stay readable.
func TestVersion1(t *testing.T) {
	t.Parallel()
	s := start(t, nil, false)
	anna, _, _, _ := archive(t, s)
	dir := mustExport(t, s, "--tenant", "Anna")
	var m Manifest
	readJSON(t, filepath.Join(dir, manifestName), &m)
	m.Version = 1
	moved := map[string]string{}
	for i, d := range m.Documents {
		old := fmt.Sprintf("2025/03/doc%d", i)
		var meta Metadata
		readJSON(t, filepath.Join(dir, d.Path, metadataName), &meta)
		meta.Version = 1
		if err := os.MkdirAll(filepath.Join(dir, old), 0o700); err != nil {
			t.Fatal(err)
		}
		for j, f := range meta.Files {
			f.Name = string(f.Role) + filepath.Ext(f.Path)
			if err := os.Rename(filepath.Join(dir, f.Path), filepath.Join(dir, old, f.Name)); err != nil {
				t.Fatal(err)
			}
			moved[f.Path], f.Path = old+"/"+f.Name, ""
			meta.Files[j] = f
		}
		b := bytes.ReplaceAll(encode(t, meta), []byte(`"path":"",`), nil)
		if err := os.WriteFile(filepath.Join(dir, old, metadataName), b, 0o600); err != nil {
			t.Fatal(err)
		}
		moved[d.Path+"/"+metadataName] = old + "/" + metadataName
		for j, f := range m.Files {
			if f.Path == d.Path+"/"+metadataName {
				m.Files[j].SHA256, m.Files[j].Size = checksum(b), int64(len(b))
			}
		}
		m.Documents[i].Path = old
	}
	for i, f := range m.Files {
		if to := moved[f.Path]; to != "" {
			m.Files[i].Path = to
		}
	}
	if err := os.WriteFile(filepath.Join(dir, manifestName), encode(t, m), 0o600); err != nil {
		t.Fatal(err)
	}

	s.User("Clara")
	if out, _, err := runCLI(t, s, restore, "--tenant", "Clara", dir); err != nil || !strings.Contains(out, "2 documents restored") || strings.Contains(out, "derived") {
		t.Errorf("%v\n%s", err, out)
	}
	a, err := files.OpenArchive(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	for _, role := range []string{"original", "archive", "rendered", "thumbnail"} {
		sum := dbtest.Get[string](s.Env, `select max(sha256) from document_files where tenant_id = $1 and role = $2 and version = (select max(version) from document_files where role = $2)`, anna.Tenant, role)
		f, ok := a.Find(sum)
		if !ok {
			t.Errorf("%s was not found", role)
			continue
		}
		if err := a.Read(f, func(r io.Reader) error { _, err := io.Copy(io.Discard, r); return err }); err != nil {
			t.Errorf("%s: %v", role, err)
		}
	}
}

func readJSON(t *testing.T, name string, v any) {
	t.Helper()
	b, err := os.ReadFile(name)
	if err == nil {
		err = json.Unmarshal(b, v)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func encode(t *testing.T, v any) []byte {
	t.Helper()
	b, err := model.MarshalJSON(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// sparse leaves holes for zeros, so that a huge file takes no space.
type sparse struct{ f *os.File }

func (s sparse) Write(p []byte) (int, error) {
	if len(p) >= 4096 && bytes.Count(p, []byte{0}) == len(p) {
		_, err := s.f.Seek(int64(len(p)), io.SeekCurrent)
		return len(p), err
	}
	return s.f.Write(p)
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

// Files over 4 GiB, offsets beyond it and more than 65535 files need ZIP64.
func TestZIP64(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("reads several GB")
	}
	const huge, many = 4<<30 + 12345, 66_000
	at := time.Date(2025, 3, 14, 0, 0, 0, 0, time.UTC)
	made := func(path string, size int64) entry {
		return entry{path: path, size: size, at: at, open: func(context.Context) (io.ReadCloser, error) {
			return io.NopCloser(io.LimitReader(zeros{}, size)), nil
		}}
	}
	entries := []entry{made("first.txt", 10), made("huge.pdf", huge), made("after.pdf", 10)}
	for i := range many {
		entries = append(entries, made(fmt.Sprintf("many/%d.txt", i), 1))
	}
	name := filepath.Join(t.TempDir(), "x.zip")
	f, err := os.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(writeZIP(t.Context(), entries, sparse{f}), f.Close()); err != nil {
		t.Fatal(err)
	}
	p := &plan{request: request{format: formatZIP}}
	planned, err := p.measure(&volume{entries: entries})
	if st, serr := os.Stat(name); err != nil || serr != nil || st.Size() > planned || st.Size() < huge {
		t.Errorf("planned %d, %v, %v", planned, err, st)
	}
	if got := strings.TrimSpace(python(t, name, "count")); got != fmt.Sprint(len(entries)) {
		t.Errorf("python: %s", got)
	}
	tested(t, name)
	src, done, err := files.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	for path, size := range map[string]int64{"huge.pdf": huge, "many/65999.txt": 1} {
		r, err := src.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		if n, err := io.Copy(io.Discard, r); n != size || err != nil {
			t.Errorf("%s: %d, %v", path, n, err)
		}
	}
}

// Times that the format cannot express must not stop an export.
func TestZIPTimes(t *testing.T) {
	t.Parallel()
	for _, year := range []int{1, 1969, 1980, 2025, 2037, 2100, 9999} {
		h := zipHeader(entry{path: "a", at: time.Date(year, 7, 4, 13, 14, 16, 0, time.UTC)})
		if got, want := h.ModTime().Year(), min(max(year, 1980), 2037); got != want { //nolint:staticcheck // the old field is meant
			t.Errorf("%d: %d", year, got)
		}
	}
}
