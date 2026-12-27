package iso9660_test

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"aktenfuchs/internal/iso9660"
)

var created = time.Date(2025, 3, 14, 15, 9, 26, 0, time.UTC)

func content(n int, seed byte) []byte {
	b := make([]byte, n)
	_, _ = rand.NewChaCha8([32]byte{seed}).Read(b)
	return b
}

func file(path string, b []byte) iso9660.File {
	return iso9660.File{Path: path, Size: int64(len(b)), ModTime: created,
		Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(b)), nil }}
}

func write(t *testing.T, im *iso9660.Image) string {
	t.Helper()
	var buf bytes.Buffer
	n, err := im.WriteTo(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if n != im.Size() || int64(buf.Len()) != n || n%iso9660.SectorSize != 0 {
		t.Fatalf("wrote %d, returned %d, Size() %d", buf.Len(), n, im.Size())
	}
	name := filepath.Join(t.TempDir(), "x.iso")
	if err := os.WriteFile(name, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return name
}

func bsdtar(t *testing.T, args ...string) string {
	t.Helper()
	path, err := exec.LookPath("bsdtar")
	if err != nil {
		t.Skip("bsdtar is not installed")
	}
	cmd := exec.Command(path, args...)
	cmd.Env = append(os.Environ(), "LC_ALL=C.UTF-8")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil || stderr.Len() > 0 {
		t.Fatalf("bsdtar %v: %v\n%s", args, err, &stderr)
	}
	return string(out)
}

// bsdtar is an independent reader: names, sizes and content must arrive.
func TestRoundTrip(t *testing.T) {
	t.Parallel()
	want := map[string][]byte{
		"README.txt": []byte("hello"),
		"empty":      {},
		"2025/03/2025-03-14_Stadtwerke_Rechnung/original.pdf": content(iso9660.SectorSize, 1),
		"2025/03/2025-03-14_Stadtwerke_Rechnung/meta.json":    content(iso9660.SectorSize+1, 2),
		"2025/04/Größe und Maß.txt":                           content(5000, 3),
		"2025/04/" + strings.Repeat("n", 60) + ".pdf":         content(3*iso9660.SectorSize-1, 4),
		"2025/04/" + strings.Repeat("n", 60) + ".txt":         content(1, 5),
	}
	im := iso9660.New("AKTENFUCHS", created)
	for name, b := range want {
		if err := im.Add(file(name, b)); err != nil {
			t.Fatal(err)
		}
	}
	iso := write(t, im)
	dir := t.TempDir()
	bsdtar(t, "-xf", iso, "-C", dir)
	found := 0
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		found++
		rel, _ := filepath.Rel(dir, path)
		b, err := os.ReadFile(path)
		if w, ok := want[rel]; !ok || !bytes.Equal(b, w) {
			t.Errorf("%s: %d bytes, want %d, known %v", rel, len(b), len(w), ok)
		}
		if st, serr := os.Stat(path); serr == nil && !st.ModTime().Equal(created) {
			t.Errorf("%s: time %v", rel, st.ModTime())
		}
		return err
	})
	if err != nil || found != len(want) {
		t.Errorf("found %d files, want %d, err %v", found, len(want), err)
	}

	// Readers without Joliet get short, unique, upper-case names.
	short := strings.Fields(bsdtar(t, "-tf", iso, "--options", "!joliet"))
	files := 0
	for line := range strings.Lines(bsdtar(t, "-tvf", iso, "--options", "!joliet")) {
		if strings.HasPrefix(line, "-") {
			files++
		}
	}
	for _, name := range short {
		for part := range strings.SplitSeq(name, "/") {
			if len(part) > 31 || strings.ToUpper(part) != part {
				t.Errorf("primary name %q", part)
			}
		}
	}
	if slices.Sort(short); files != len(want) || len(slices.Compact(short)) != len(short) {
		t.Errorf("primary names: %v", short)
	}
}

// Directories larger than a sector and more than one level of them.
func TestManyDirectories(t *testing.T) {
	t.Parallel()
	im := iso9660.New("MANY", created)
	sums := map[string]string{}
	for i := range 700 {
		b := content(i*7, byte(i))
		name := fmt.Sprintf("%d/%02d/2020-01-01_Company with a long name_Title number %d/original.bin", 2000+i%7, i%12+1, i)
		sums[name] = fmt.Sprintf("%x", sha256.Sum256(b))
		if err := im.Add(file(name, b)); err != nil {
			t.Fatal(err)
		}
	}
	iso := write(t, im)
	dir := t.TempDir()
	bsdtar(t, "-xf", iso, "-C", dir)
	for name, sum := range sums {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || fmt.Sprintf("%x", sha256.Sum256(b)) != sum {
			t.Fatalf("%s: %d bytes, %v", name, len(b), err)
		}
	}
	if n := strings.Count(bsdtar(t, "-tf", iso, "--options", "!joliet"), "ORIGINAL.BIN"); n != 700 {
		t.Errorf("%d files without Joliet", n)
	}
}

func TestRejects(t *testing.T) {
	t.Parallel()
	im := iso9660.New("X", created)
	if err := im.Add(file("a/b.txt", nil)); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"", "/abs", "a/../b", "a//b", "a/b.txt", "a/B.TXT", "a", "a/b.txt/c", "x:y", "q?", "back\\slash",
		"tab\t", strings.Repeat("x", 65), "emoji\U0001F98A", "1/2/3/4/5/6/7/8/file"} {
		if err := im.Add(file(name, nil)); err == nil {
			t.Errorf("%q was accepted", name)
		}
	}
	big := file("big", nil)
	big.Size = 4 << 30
	if err := im.Add(big); !errors.Is(err, iso9660.ErrFileTooLarge) {
		t.Errorf("4 GiB file: %v", err)
	}
}

// A file that is not as long as announced would shift everything behind it.
func TestWrongSize(t *testing.T) {
	t.Parallel()
	for _, delta := range []int64{-1, 1} {
		im := iso9660.New("X", created)
		f := file("a", content(100, 1))
		f.Size += delta
		if err := im.Add(f); err != nil {
			t.Fatal(err)
		}
		if _, err := im.WriteTo(io.Discard); err == nil {
			t.Errorf("size off by %d was accepted", delta)
		}
	}
}
