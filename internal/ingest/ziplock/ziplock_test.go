package ziplock_test

import (
	"archive/zip"
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"aktenfuchs/internal/ingest/ziplock"
)

const text = "Gehaltsabrechnung Januar, streng vertraulich. "

func pack(t *testing.T, kind, password string) []byte {
	t.Helper()
	if _, err := exec.LookPath("bsdtar"); err != nil {
		t.Skip("bsdtar is not installed")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Lohn.txt"), []byte(strings.Repeat(text, 5000)), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "bsdtar", "-c", "-f", "out.zip", "--format", "zip", "--options", "zip:encryption="+kind, "--passphrase", password, "Lohn.txt")
	cmd.Dir = dir
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, b)
	}
	b, err := os.ReadFile(filepath.Join(dir, "out.zip"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func entry(t *testing.T, b []byte) *zip.File {
	t.Helper()
	z, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatal(err)
	}
	return z.File[0]
}

func TestOpen(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"zipcrypt", "aes128", "aes256"} {
		for _, password := range []string{"geheim", "Größe 7"} {
			t.Run(kind+" "+password, func(t *testing.T) {
				t.Parallel()
				b := pack(t, kind, password)
				e := entry(t, b)
				if e.Flags&1 == 0 {
					t.Fatal("the archive is not encrypted")
				}
				r, err := ziplock.Open(e, []string{"falsch", "auch falsch", password}, 1<<20)
				if err != nil {
					t.Fatal(err)
				}
				got, err := io.ReadAll(r)
				if err != nil || string(got) != strings.Repeat(text, 5000) {
					t.Errorf("%d bytes, %v", len(got), err)
				}
				wrong := make([]string, 0, 600) // the old encryption lets some of them pass at first
				for i := range cap(wrong) {
					wrong = append(wrong, strings.Repeat("x", 1+i%30)+string(rune('a'+i/30)))
				}
				if kind != "zipcrypt" {
					wrong = wrong[:20]
				}
				if _, err := ziplock.Open(e, wrong, 1<<20); !errors.Is(err, ziplock.ErrPassword) {
					t.Errorf("wrong passwords: %v", err)
				}
				// One changed bit.
				at, err := e.DataOffset()
				if err != nil {
					t.Fatal(err)
				}
				broken := bytes.Clone(b)
				broken[at+int64(e.CompressedSize64)/2] ^= 1
				if _, err := ziplock.Open(entry(t, broken), []string{password}, 1<<20); err == nil {
					t.Error("a changed file was accepted")
				}
			})
		}
	}
}

func TestSizeIsLimited(t *testing.T) {
	t.Parallel()
	r, err := ziplock.Open(entry(t, pack(t, "aes256", "geheim")), []string{"geheim"}, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := io.Copy(io.Discard, io.LimitReader(r, 1001)); n != 1001 || err != nil {
		t.Errorf("the caller cannot see that it is too large: %d %v", n, err)
	}
}
