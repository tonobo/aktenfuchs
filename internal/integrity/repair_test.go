package integrity

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/export"
)

// Damaged files come back from an export by their checksum. One that is damaged
// in the export as well stays a problem, and wrong content is never stored.
func TestRepairFromExport(t *testing.T) {
	t.Parallel()
	for _, format := range []string{"dir", "zip", "tar"} {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			s := apptest.New(t, apptest.Options{Modules: []func(*app.App) error{Register, export.Register}})
			h := &home{Server: s, c: &checker{app: s.App}, in: &standIn{}, anna: s.User("Anna").Tenant}
			large := strings.Repeat("0123456789abcdef", 150_000) // three chunks
			docs := map[string]string{"changed": "", "lost": "", "longer": large, "fine": "", "hopeless": "", "mail": ""}
			for title, more := range docs {
				id := h.document(t, title, "text/plain")
				sum := h.blob(t, title+more)
				h.Exec(`insert into document_files (tenant_id, document_id, role, sha256, mime, size) values ($1, $2, 'original', $3, 'text/plain', $4)`, h.anna, id, sum, len(title+more))
				h.Exec(`update documents set original_sha256 = $2 where id = $1`, id, sum)
			}
			mail := dbtest.Get[string](h.Env, `select id::text from documents where title = 'mail'`)
			page := h.blob(t, "<html><head></head><body>Mail</body></html>")
			h.Exec(`insert into document_files (tenant_id, document_id, role, sha256, mime, size) values ($1, $2, 'rendered', $3, 'text/html; charset=utf-8', 43)`, h.anna, mail, page)

			dir := filepath.Join(t.TempDir(), "x")
			for _, c := range s.App.Commands() {
				if c.Name == "export" {
					if err := c.Run(t.Context(), app.Env{App: s.App, Config: s.App.Config}, []string{"--tenant", "Anna", "--format", format, "--output", dir}); err != nil {
						t.Fatal(err)
					}
				}
			}
			if format != "dir" {
				list, err := filepath.Glob(filepath.Join(dir, "*."+format))
				if err != nil || len(list) != 1 {
					t.Fatalf("%v, %v", list, err)
				}
				dir = list[0]
				b, err := os.ReadFile(dir)
				if err != nil {
					t.Fatal(err)
				}
				at := strings.LastIndex(string(b), "hopeless"+strings.Repeat("\x00", 20)) // the content, not the names
				if format == "zip" {
					at = contentOf(t, b, "hopeless.txt")
				}
				b[at] = 'H'
				if err := os.WriteFile(dir, b, 0o600); err != nil {
					t.Fatal(err)
				}
			} else {
				list, err := filepath.Glob(filepath.Join(dir, "2*/*/*hopeless*"))
				if err != nil || len(list) != 1 {
					t.Fatalf("%v, %v", list, err)
				}
				if err := os.WriteFile(list[0], []byte("Hopeless"), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			const of = ` where sha256 = (select original_sha256 from documents where title = $1)`
			h.Exec(`update blob_chunks set data = 'CHANGED'`+of, "changed")
			h.Exec(`update blob_chunks set data = 'HOPELESS'`+of, "hopeless")
			h.Exec(`delete from blob_chunks`+of, "lost")
			h.Exec(`delete from blob_chunks`+of+` and idx = 1`, "longer")
			h.Exec(`update blob_chunks set data = 'x' where sha256 = $1`, page)

			if out, err := h.check(t); err == nil || strings.Count(out, "hash: ") != 5 {
				t.Fatalf("%v\n%s", err, out)
			}
			out, err := h.check(t, "--repair-from", dir)
			if err == nil || strings.Count(out, "repaired: file") != 4 || strings.Count(out, "hash: ") != 1 {
				t.Errorf("%v\n%s", err, out)
			}
			out, err = h.check(t)
			hopeless := dbtest.Get[string](h.Env, `select original_sha256 from documents where title = 'hopeless'`)
			if err == nil || strings.Count(out, "hash: ") != 1 || !strings.Contains(out, "damaged file "+hopeless) {
				t.Errorf("afterwards: %v\n%s", err, out)
			}
			if n := dbtest.Get[int](h.Env, `select count(*) from blobs`); n != 7 {
				t.Errorf("%d files stored, want 7", n)
			}
			if _, err := h.check(t, "--repair-from", t.TempDir()); err == nil {
				t.Error("an empty directory was accepted as an export")
			}
		})
	}
}

// contentOf returns where the content of a file begins in a ZIP file.
func contentOf(t *testing.T, b []byte, name string) int {
	t.Helper()
	r, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range r.File {
		if strings.HasSuffix(f.Name, name) {
			at, err := f.DataOffset()
			if err != nil {
				t.Fatal(err)
			}
			return int(at)
		}
	}
	t.Fatalf("no %s", name)
	return 0
}
