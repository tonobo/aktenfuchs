package ingest

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/config"
)

func bare(t *testing.T) *service {
	t.Helper()
	c := &config.Config{TempDir: t.TempDir(), MaxUpload: 100 << 20}
	s := newServiceWithLimits(c)
	s.app = &app.App{Config: c}
	return s
}

type entries [][2]string

func (e entries) zip(t testing.TB) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for _, f := range e {
		w, err := z.Create(f[0])
		if err == nil {
			_, err = io.WriteString(w, f[1])
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func letterWithFile(name string, data []byte) []byte {
	return []byte("From: x@example.org\r\nSubject: s\r\nMessage-Id: <1@example.org>\r\nMIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=B\r\n\r\n" +
		"--B\r\nContent-Type: text/plain\r\n\r\nhello\r\n--B\r\nContent-Type: application/octet-stream\r\nContent-Disposition: attachment; filename=" + name +
		"\r\nContent-Transfer-Encoding: base64\r\n\r\n" + base64.StdEncoding.EncodeToString(data) + "\r\n--B--\r\n")
}

func (x *unpacking) sizes() (memory, disk int64) {
	for _, f := range x.files {
		if f.file == nil {
			memory += f.size
		} else {
			disk += f.size
		}
	}
	return memory, disk
}

// Whatever a zip in a mail holds, memory, disk and number stay within the limits.
func TestUnpackingIsBounded(t *testing.T) {
	t.Parallel()
	zeros := strings.Repeat("\x00", 3<<20)
	many := func(tiny, large int) (e entries) {
		for i := range tiny {
			e = append(e, [2]string{fmt.Sprintf("a%d.txt", i), "x"})
		}
		for i := range large {
			e = append(e, [2]string{fmt.Sprintf("b%d.txt", i), zeros})
		}
		return e
	}
	for name, c := range map[string]struct {
		data []byte
		held int64 // at most, in all
	}{
		"large ones after the last that is allowed": {many(600, 40).zip(t), 1 << 20},
		"just within the number":                    {many(0, 120).zip(t), 400 << 20},
		"more than all bytes":                       {many(0, 250).zip(t), 500 << 20},
		"the same content under many names":         {repeatedEntries(t, zeros, 450, 0), 500 << 20},
		"larger than it says":                       {repeatedEntries(t, zeros, 450, 5), 500 << 20},
	} {
		s := bare(t)
		x := s.unpack(nil)
		items, err := x.top(t.Context(), item{file: inMemory(letterWithFile("a.zip", c.data)), kind: kindMail, name: "m.eml", mime: mimeMail})
		if err != nil {
			t.Fatal(name, err)
		}
		memory, disk := x.sizes()
		if memory > s.limits.held || memory+disk > c.held+int64(len(c.data)) || len(x.files) > s.limits.entries || x.bytes < 0 {
			t.Errorf("%s: %d files, %d MiB in memory, %d MiB on disk, %d MiB left", name, len(x.files), memory>>20, disk>>20, x.bytes>>20)
		}
		if left := items[len(items)-1].left; len(left) > maxLeftList+5 {
			t.Errorf("%s: %d names of what was left out", name, len(left))
		}
		if files, _ := os.ReadDir(s.app.Config.TempDir); len(files) > 0 {
			t.Errorf("%s: a killed process would leave %d files", name, len(files))
		}
		x.close()
	}
}

// repeatedEntries makes a zip whose names all stand for the same bytes. claimed is
// the size it tells, or 0 for the right one.
func repeatedEntries(t testing.TB, content string, count int, claimed uint32) []byte {
	t.Helper()
	b := entries{{"000000.txt", content}}.zip(t)
	at := bytes.LastIndex(b, []byte("PK\x01\x02"))
	end := bytes.LastIndex(b, []byte("PK\x05\x06"))
	head := bytes.Clone(b[at:end])
	if claimed > 0 {
		binary.LittleEndian.PutUint32(head[24:], claimed)
	}
	tail := bytes.Clone(b[end:])
	out := bytes.Clone(b[:at])
	for i := range count {
		copy(head[46:], fmt.Sprintf("%06d.txt", i%1_000_000))
		out = append(out, head...)
	}
	binary.LittleEndian.PutUint16(tail[8:], uint16(count))  //nolint:gosec // the format counts modulo 65536
	binary.LittleEndian.PutUint16(tail[10:], uint16(count)) //nolint:gosec
	binary.LittleEndian.PutUint32(tail[12:], uint32(count*len(head)))
	return append(out, tail...)
}

func allocated(fn func()) uint64 {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	fn()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

// A zip that is only a list of names, also if it tells less of them.
func TestListOfNames(t *testing.T) { // not parallel: it measures
	data := repeatedEntries(t, "x", 65536*6+3, 0)
	if n := allocated(func() {
		if _, err := openZip(bytes.NewReader(data), int64(len(data))); !errors.Is(err, errTooLarge) {
			t.Error(err)
		}
	}); n > 60<<20 {
		t.Errorf("%d MiB for a look at %d MiB", n>>20, len(data)>>20)
	}
	s := bare(t)
	if k, _ := sniffZip(inMemory(data)); k != kindZip {
		t.Error(k)
	}
	x := s.unpack(nil)
	defer x.close()
	if _, err := x.top(t.Context(), item{file: inMemory(data), kind: kindZip}); !errors.Is(err, errTooLarge) {
		t.Error(err)
	}
	items, err := x.top(t.Context(), item{file: inMemory(letterWithFile("a.zip", data)), kind: kindMail})
	if err != nil || len(items) != 1 || leftProblem(items[0].left) != "left_limit" {
		t.Errorf("%+v %v", items, err)
	}
	if z, err := openZip(bytes.NewReader(repeatedEntries(t, "x", 20_000, 0)), 1<<40); err == nil {
		t.Error("a wrong size", len(z.File))
	}
	if data := repeatedEntries(t, "x", 20_000, 0); true {
		if z, err := openZip(bytes.NewReader(data), int64(len(data))); err != nil || len(z.File) != 20_000 {
			t.Error("an archive with 20,000 files cannot be read", err)
		}
	}
	// One name with a million directories.
	deep := entries{{"mimetype", "application/vnd.oasis.opendocument.text"}}
	for i := range 40 {
		deep = append(deep, [2]string{fmt.Sprint(i, "/") + strings.Repeat("a/", 30_000) + "x", ""})
	}
	data = deep.zip(t)
	if n := allocated(func() { sniffZip(inMemory(data)) }); n > 30<<20 {
		t.Errorf("%d MiB for the directories of %d KB", n>>20, len(data)>>10)
	}
}

// Nobody goes around openZip.
func TestOneWayToOpenArchives(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range files {
		b, err := os.ReadFile(name) //nolint:gosec // our own source
		if err != nil {
			t.Fatal(err)
		}
		if n := bytes.Count(b, []byte("zip.New"+"Reader(")); !strings.HasSuffix(name, "_test.go") && (n > 1 || n == 1 && name != "guard.go") || bytes.Contains(b, []byte("zip.Open"+"Reader(")) {
			t.Errorf("%s opens an archive without the limits of openZip", name)
		}
	}
}

func TestOfficeFileOfOneLargePart(t *testing.T) {
	t.Parallel()
	picture := "\x89PNG\r\n\x1a\n" + strings.Repeat("\x00", 3<<20)
	var random bytes.Buffer // does not get smaller
	for i := range uint64(3 << 17) {
		_ = binary.Write(&random, binary.LittleEndian, i*0x9E3779B97F4A7C15)
	}
	data := repeatedEntries(t, picture[:8]+random.String(), 2000, 0)
	n := &countWriter{}
	if err := cleanPackage(n, bytes.NewReader(data), int64(len(data)), 1, new(int64)); !errors.Is(err, errLinks) || n.n > maxOfficeSize {
		t.Errorf("%d MiB written of %d MiB: %v", n.n>>20, len(data)>>20, err)
	}
}

type countWriter struct{ n int64 }

func (c *countWriter) Write(p []byte) (int, error) { c.n += int64(len(p)); return len(p), nil }

func TestMailsMadeToBeLarge(t *testing.T) { // not parallel: it measures
	head := "From: a@example.org\r\nSubject: s\r\nMIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=B\r\n"
	for name, raw := range map[string]string{
		"a header of many lines":       head + strings.Repeat("a:\n", 3<<20) + "\r\nHallo",
		"the same in a part":           head + "\r\n--B\r\n" + strings.Repeat("a:\n", 3<<20) + "\r\nHallo\r\n--B--",
		"many parts":                   head + "\r\n" + strings.Repeat("--B\n\nHallo\n", 1<<20) + "--B--",
		"containers within containers": head + "\r\n" + strings.Repeat("--B\nContent-Type: multipart/mixed; boundary=C\n\n--C\n\nx\n--C--\n", 1<<18) + "--B--",
	} {
		start := time.Now()
		n := allocated(func() {
			if m := parseMail([]byte(raw)); !m.cut {
				t.Errorf("%s: nothing says that there is more", name)
			}
		})
		if n > 250<<20 || time.Since(start) > 20*time.Second {
			t.Errorf("%s: %d MiB for a mail of %d MiB in %s", name, n>>20, len(raw)>>20, time.Since(start))
		}
	}
	// Real ones have a long header, too.
	if m := parseMail([]byte(head + "To: " + strings.Repeat("Anna <anna@example.org>,\r\n ", 10_000) + "\r\n\r\n--B\r\n\r\nHallo\r\n--B--")); m.cut || m.body() != "Hallo" {
		t.Errorf("%.50q", m.body())
	}
}

// Elements that nobody closes come again in every block that follows.
func TestPagesMadeToBeLarge(t *testing.T) { // not parallel: it measures
	var open strings.Builder
	for i := range 300 {
		fmt.Fprintf(&open, "<font color=c%d>", i)
	}
	blocks := strings.Repeat("<p>x", 100_000)
	for name, page := range map[string]string{
		"open elements":           "<p>" + open.String() + blocks,
		"closed out of reach":     "<p>" + open.String() + "<table><tr><td>" + strings.Repeat("</font>", 300) + "</td></tr></table>" + blocks,
		"closed in a list":        "<p>" + open.String() + "<select>" + strings.Repeat("</font>", 300) + "</select>" + blocks,
		"hidden in a picture":     "<svg><title><p>" + open.String() + blocks,
		"hidden behind a script":  "<script><!--</script><p>" + open.String() + blocks,
		"nothing but empty nodes": strings.Repeat("<p>", 3_400_000),
	} {
		if n := allocated(func() { parseHTML(page) }); n > 600<<20 {
			t.Errorf("%s: %d MiB for %d KB", name, n>>20, len(page)>>10)
		}
	}
	// A long report, and a newsletter with everything in tables, stay whole.
	row := `<tr><td><font size=1><a href="https://example.org/1"><b>Posten</b></a></font></td><td><span style="color:#000">12,00</span></td></tr>`
	page := "<html><head><style>p{}</style></head><body><font face=Arial><center><table>" + strings.Repeat(row, 20_000) + "</table></center><p>Ende"
	if out, cut := cutHTML(page); cut || out != page {
		t.Errorf("a page of %d KB was cut to %d KB", len(page)>>10, len(out)>>10)
	}
	if text := htmlText(parseHTML(`<p>Vorher <svg width="1"/> nachher</p><math><mi>x</mi></math><p>Ende`)); !strings.Contains(text, "nachher") || !strings.Contains(text, "Ende") {
		t.Errorf("%q", text)
	}
}

// Two mails with 100 MB of photos are not in memory at the same time.
func TestOneLargeFileAtATime(t *testing.T) {
	t.Parallel()
	s := bare(t)
	end, err := s.largeTurn(t.Context(), largeFile+1)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	large := item{file: inMemory(letterWithFile("a.bin", make([]byte, largeFile))), kind: kindMail, name: "m.eml", mime: mimeMail}
	x := s.unpack(nil)
	defer x.close()
	if _, err := x.top(ctx, large); !errors.Is(err, context.DeadlineExceeded) {
		t.Error("the second one did not wait", err)
	}
	if _, err := x.top(t.Context(), item{file: inMemory(letterWithFile("a.txt", []byte("klein"))), kind: kindMail}); err != nil {
		t.Error("a small one waits", err)
	}
	end()
	for range 2 {
		x := s.unpack(nil)
		if _, err := x.top(t.Context(), large); err != nil {
			t.Error(err)
		}
		x.close()
	}
}
