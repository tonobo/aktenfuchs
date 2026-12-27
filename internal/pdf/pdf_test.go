package pdf_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/image/tiff"

	"aktenfuchs/internal/fakeai"
	"aktenfuchs/internal/pdf"
)

func open(t *testing.T, data []byte) *pdf.File {
	t.Helper()
	f, err := (&pdf.Tools{TempDir: t.TempDir()}).Open(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Close)
	return f
}

func scan(t *testing.T, pages ...string) []byte {
	t.Helper()
	b, err := fakeai.ScanPDF(pages...)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func qpdf(t *testing.T, data []byte, args ...string) []byte {
	t.Helper()
	dir := t.TempDir()
	in, out := filepath.Join(dir, "in.pdf"), filepath.Join(dir, "out.pdf")
	if err := os.WriteFile(in, data, 0o600); err != nil {
		t.Fatal(err)
	}
	list := append([]string{in}, args...)
	if b, err := exec.CommandContext(t.Context(), "qpdf", append(list, out)...).CombinedOutput(); err != nil {
		t.Fatalf("qpdf: %v: %s", err, b)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// noPages is a sound file without any page.
func noPages() []byte {
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n")
	first := b.Len()
	b.WriteString("1 0 obj\n<</Type/Catalog/Pages 2 0 R>>\nendobj\n")
	second := b.Len()
	b.WriteString("2 0 obj\n<</Type/Pages/Count 0/Kids[]>>\nendobj\n")
	index := b.Len()
	fmt.Fprintf(&b, "xref\n0 3\n0000000000 65535 f \n%010d 00000 n \n%010d 00000 n \ntrailer\n<</Root 1 0 R/Size 3>>\nstartxref\n%d\n%%%%EOF\n", first, second, index)
	return b.Bytes()
}

func TestPrepare(t *testing.T) {
	t.Parallel()
	good := scan(t, "one", "two")
	for name, c := range map[string]struct {
		data      []byte
		passwords []string
		want      error
		pages     int
		changed   bool
	}{
		"good":              {data: good, pages: 2},
		"empty password":    {data: qpdf(t, good, "--encrypt", "", "owner", "256", "--"), pages: 2, changed: true},
		"known password":    {data: qpdf(t, good, "--encrypt", "geheim ß", "o", "256", "--"), passwords: []string{"no", "geheim ß"}, pages: 2, changed: true},
		"unknown password":  {data: qpdf(t, good, "--encrypt", "geheim", "o", "256", "--"), passwords: []string{"no"}, want: pdf.ErrEncrypted},
		"no page":           {data: noPages(), want: pdf.ErrEmpty},
		"garbage":           {data: []byte("%PDF-1.7\nnothing here"), want: pdf.ErrBroken},
		"without its index": {data: bytes.Replace(good, []byte("startxref"), []byte("startxxxx"), 1), pages: 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := open(t, c.data)
			if err := f.Prepare(t.Context(), c.passwords); !errors.Is(err, c.want) {
				t.Fatalf("got %v, want %v", err, c.want)
			}
			if f.Pages != c.pages || c.changed && !f.Changed {
				t.Errorf("%d pages, changed %v", f.Pages, f.Changed)
			}
		})
	}
}

func TestPrepareEndsWithItsContext(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := open(t, scan(t, "one")).Prepare(ctx, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("got %v", err)
	}
}

// corner makes a picture with a dark top left corner, turned as a camera
// stores it for the given orientation.
func corner(orientation int) image.Image {
	const w, h = 300, 200 // upright
	upright := func(x, y int) color.Gray {
		if x < 100 && y < 60 {
			return color.Gray{Y: 10}
		}
		return color.Gray{Y: 240}
	}
	sw, sh := w, h
	if orientation >= 5 {
		sw, sh = h, w
	}
	img := image.NewGray(image.Rect(0, 0, sw, sh))
	for y := range sh {
		for x := range sw {
			ux, uy := x, y
			switch orientation {
			case 2:
				ux = w - 1 - x
			case 3:
				ux, uy = w-1-x, h-1-y
			case 4:
				uy = h - 1 - y
			case 5:
				ux, uy = y, x
			case 6: // the first row is the right side, the first column the top
				ux, uy = w-1-y, x
			case 7:
				ux, uy = w-1-y, h-1-x
			case 8:
				ux, uy = y, h-1-x
			}
			img.SetGray(x, y, upright(ux, uy))
		}
	}
	return img
}

func withOrientation(t *testing.T, img image.Image, o int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	exif := []byte("Exif\x00\x00MM\x00*\x00\x00\x00\x08\x00\x01\x01\x12\x00\x03\x00\x00\x00\x01\x00\x00\x00\x00\x00\x00\x00\x00")
	exif[6+8+2+9] = byte(o)
	seg := binary.BigEndian.AppendUint16([]byte{0xFF, 0xE1}, uint16(len(exif)+2))
	return append(append(append([]byte{0xFF, 0xD8}, seg...), exif...), b.Bytes()[2:]...)
}

// Review Focus 1: the pixels tell, not a text recognition that turns pages by
// itself.
func TestPhotosAreUpright(t *testing.T) {
	t.Parallel()
	for o := 1; o <= 8; o++ {
		made, err := fromImage(withOrientation(t, corner(o), o), "image/jpeg")
		if err != nil {
			t.Fatal(o, err)
		}
		checkCorner(t, made, 1, o)
	}
}

func checkCorner(t *testing.T, made []byte, page, o int) {
	t.Helper()
	f := open(t, made)
	if err := f.Prepare(t.Context(), nil); err != nil {
		t.Fatal(o, err)
	}
	b, err := f.Image(t.Context(), page, 300, 90)
	if err != nil {
		t.Fatal(o, err)
	}
	img, err := jpeg.Decode(bytes.NewReader(b))
	if err != nil {
		t.Fatal(o, err)
	}
	if s := img.Bounds().Size(); s.X != 300 || s.Y < 198 || s.Y > 201 {
		t.Errorf("orientation %d: size %v", o, s)
	}
	for _, p := range []struct {
		x, y int
		dark bool
	}{{20, 20, true}, {80, 45, true}, {120, 20, false}, {20, 80, false}, {280, 20, false}, {20, 180, false}, {280, 180, false}} {
		if g := color.GrayModel.Convert(img.At(p.x, p.y)).(color.Gray).Y; (g < 100) != p.dark {
			t.Errorf("orientation %d: %d at %d,%d", o, g, p.x, p.y)
		}
	}
}

func TestPhotosKeepTheirData(t *testing.T) {
	t.Parallel()
	photo := withOrientation(t, corner(6), 6)
	made, err := fromImage(append(bytes.Clone(photo), "a video that the phone has appended"...), "image/jpeg")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(made, photo) || bytes.Contains(made, []byte("a video")) {
		t.Error("the photo was changed or has a tail")
	}
	// Most files end with the marker for the end of the picture.
	if made, err = fromImage(photo, "image/jpeg"); err != nil || !bytes.Contains(made, photo) {
		t.Errorf("a photo without anything behind it lost its end: %v", err)
	}
}

func TestOtherImages(t *testing.T) {
	t.Parallel()
	var p, transparent, tif bytes.Buffer
	if err := png.Encode(&p, corner(1)); err != nil {
		t.Fatal(err)
	}
	clear := image.NewNRGBA(image.Rect(0, 0, 300, 200))
	for y := range 60 {
		for x := range 100 {
			clear.Set(x, y, color.NRGBA{R: 90, A: 255})
		}
	}
	if err := png.Encode(&transparent, clear); err != nil {
		t.Fatal(err)
	}
	if err := tiff.Encode(&tif, corner(1), &tiff.Options{Compression: tiff.Deflate}); err != nil {
		t.Fatal(err)
	}
	for mime, data := range map[string][]byte{"image/png": p.Bytes(), "image/tiff": tif.Bytes()} {
		made, err := fromImage(data, mime)
		if err != nil {
			t.Fatal(mime, err)
		}
		checkCorner(t, made, 1, 1)
	}
	made, err := fromImage(transparent.Bytes(), "image/png")
	if err != nil {
		t.Fatal(err)
	}
	checkCorner(t, made, 1, 1) // nothing is white, not black
}

func fromImage(data []byte, mime string) ([]byte, error) {
	var b bytes.Buffer
	err := pdf.FromImage(context.Background(), &b, data, mime)
	return b.Bytes(), err
}

// claims makes a TIFF of n pages that all show the same data.
func claims(t *testing.T, size, n int) []byte {
	t.Helper()
	var one bytes.Buffer
	if err := tiff.Encode(&one, image.NewGray(image.Rect(0, 0, size, size)), &tiff.Options{Compression: tiff.Deflate}); err != nil {
		t.Fatal(err)
	}
	b, le := one.Bytes(), binary.LittleEndian
	at := int(le.Uint32(b[4:]))
	end := at + 2 + 12*int(le.Uint16(b[at:]))
	dir := bytes.Clone(b[at : end+4])
	for range n - 1 {
		le.PutUint32(b[end:], uint32(len(b)))
		end = len(b) + len(dir) - 4
		b = append(b, dir...)
	}
	return b
}

type discard struct{ n int }

func (d *discard) Write(p []byte) (int, error) { d.n += len(p); return len(p), nil }

func TestTurn(t *testing.T) { // not parallel: there is one for all
	end, err := pdf.Turn(t.Context(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pdf.Turn(t.Context(), time.Millisecond); !errors.Is(err, pdf.ErrBusy) {
		t.Error(err)
	}
	end()
	if end, err = pdf.Turn(t.Context(), time.Second); err != nil {
		t.Fatal(err)
	}
	end()
	if pdf.Decodes("image/jpeg") || !pdf.Decodes("image/tiff") || pdf.Decodes("application/pdf") {
		t.Error("only what is not a photo is decoded")
	}
}

// A small file can claim many large pages. Not parallel: it looks at the memory
// of the whole process.
func TestManyPagesNeedLittleMemory(t *testing.T) {
	var peak atomic.Uint64
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		var m runtime.MemStats
		for {
			select {
			case <-stop:
				return
			case <-time.After(5 * time.Millisecond):
				runtime.ReadMemStats(&m)
				peak.Store(max(peak.Load(), m.HeapInuse))
			}
		}
	}()
	noise := image.NewGray(image.Rect(0, 0, 1000, 1000))
	for i := range noise.Pix {
		noise.Pix[i] = byte(rand.Uint32())
	}
	var one bytes.Buffer
	if err := tiff.Encode(&one, noise, nil); err != nil {
		t.Fatal(err)
	}
	b, le := one.Bytes(), binary.LittleEndian
	at := int(le.Uint32(b[4:]))
	end := at + 2 + 12*int(le.Uint16(b[at:]))
	dir := bytes.Clone(b[at : end+4])
	for range 39 {
		le.PutUint32(b[end:], uint32(len(b)))
		end = len(b) + len(dir) - 4
		b = append(b, dir...)
	}
	var out discard
	if err := pdf.FromImage(t.Context(), &out, b, "image/tiff"); err != nil {
		t.Fatal(err)
	}
	close(stop)
	<-done
	if out.n < 35<<20 {
		t.Fatalf("only %d bytes", out.n)
	}
	if peak.Load() > 25<<20 {
		t.Errorf("%d MB of memory for a PDF of %d MB", peak.Load()>>20, out.n>>20)
	}
}

// Many pages of a scanner: 300 of A4 at 300 dpi have 2.6 billion pixels.
func TestLongTIFF(t *testing.T) {
	if os.Getenv("AKTENFUCHS_SLOW_TESTS") == "" {
		t.Skip("takes a minute; set AKTENFUCHS_SLOW_TESTS")
	}
	if err := pdf.FromImage(t.Context(), &discard{}, claims(t, 2950, 300), "image/tiff"); err != nil {
		t.Error(err)
	}
}

func TestTooManyPixels(t *testing.T) {
	t.Parallel()
	if err := pdf.FromImage(t.Context(), &discard{}, claims(t, 13000, 2), "image/tiff"); !errors.Is(err, pdf.ErrUnsupported) {
		t.Errorf("a page that is too large: %v", err)
	}
	if err := pdf.FromImage(t.Context(), &discard{}, claims(t, 10, 501), "image/tiff"); !errors.Is(err, pdf.ErrUnsupported) {
		t.Errorf("501 pages: %v", err)
	}
	// Each page is fine, but all of them would take a quarter of an hour. Nothing
	// is decoded to find that out.
	large := claims(t, 12000, 500)
	start := time.Now()
	if err := pdf.FromImage(t.Context(), &discard{}, large, "image/tiff"); !errors.Is(err, pdf.ErrUnsupported) || time.Since(start) > 10*time.Second {
		t.Errorf("500 large pages: %v after %s", err, time.Since(start))
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := pdf.FromImage(ctx, &discard{}, claims(t, 10, 2), "image/tiff"); !errors.Is(err, context.Canceled) {
		t.Errorf("after the end: %v", err)
	}
}

func TestTimeoutIsNotDamage(t *testing.T) {
	t.Parallel()
	f, err := (&pdf.Tools{TempDir: t.TempDir(), InkTime: 1}).Open(bytes.NewReader(scan(t, "a page")))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := f.Prepare(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Ink(t.Context(), 1); !errors.Is(err, pdf.ErrTimeout) || errors.Is(err, pdf.ErrBroken) {
		t.Errorf("got %v", err)
	}
}

// A TIFF of a scanner has all pages of a letter.
func TestTIFFWithSeveralPages(t *testing.T) {
	t.Parallel()
	var one bytes.Buffer
	if err := tiff.Encode(&one, corner(1), nil); err != nil {
		t.Fatal(err)
	}
	b := one.Bytes()
	le := binary.LittleEndian
	// The second directory is a copy of the first one.
	at := int(le.Uint32(b[4:]))
	n := int(le.Uint16(b[at:]))
	dir := bytes.Clone(b[at : at+2+12*n+4])
	le.PutUint32(b[at+2+12*n:], uint32(len(b)))
	made, err := fromImage(append(b, dir...), "image/tiff")
	if err != nil {
		t.Fatal(err)
	}
	checkCorner(t, made, 2, 1)
}

func TestImagesThatAreRefused(t *testing.T) {
	t.Parallel()
	// 60000 x 60000 pixels in a few bytes: refused before any memory is used.
	bomb := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\x0dIHDR\x00\x00\xea\x60\x00\x00\xea\x60\x08\x02\x00\x00\x00")
	bomb = append(bomb, 0, 0, 0, 0)
	if _, err := fromImage(bomb, "image/png"); err == nil {
		t.Error("the bomb was taken")
	}
	if _, err := fromImage([]byte("\xFF\xD8\xFF\xE0 cut off"), "image/jpeg"); !errors.Is(err, pdf.ErrBroken) {
		t.Errorf("got %v", err)
	}
	if _, err := fromImage([]byte("x"), "image/heic"); !errors.Is(err, pdf.ErrUnsupported) {
		t.Errorf("got %v", err)
	}
}

func TestSelectMergeAndInk(t *testing.T) {
	t.Parallel()
	f := open(t, scan(t, "first page of a letter\nwith some lines\nof text on it", "", "third"))
	if err := f.Prepare(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	text, err := f.Ink(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	blank, err := f.Ink(t.Context(), 2)
	if err != nil || blank > 0.0003 || text < 0.0005 {
		t.Errorf("ink %v and %v, %v", text, blank, err)
	}
	refs := []pdf.PageRef{{N: 3, Rotate: 90}, {N: 1}}
	a, err := f.Select(t.Context(), refs)
	if err != nil {
		t.Fatal(err)
	}
	if b, err := f.Select(t.Context(), refs); err != nil || !bytes.Equal(a, b) {
		t.Errorf("not the same bytes, %v", err)
	}
	part := open(t, a)
	if err := part.Prepare(t.Context(), nil); err != nil || part.Pages != 2 {
		t.Fatal(part.Pages, err)
	}
	img, err := part.Image(t.Context(), 1, 400, 80)
	if err != nil {
		t.Fatal(err)
	}
	if c, err := jpeg.DecodeConfig(bytes.NewReader(img)); err != nil || c.Width != 400 {
		t.Errorf("not turned: %dx%d, %v", c.Width, c.Height, err)
	}
	merged, err := f.Merge(t.Context(), part)
	if err != nil {
		t.Fatal(err)
	}
	all := open(t, merged)
	if err := all.Prepare(t.Context(), nil); err != nil || all.Pages != 5 {
		t.Error(all.Pages, err)
	}
	if _, err := f.Select(t.Context(), []pdf.PageRef{{N: 4}}); err == nil {
		t.Error("there is no page 4")
	}
	if texts, err := f.Text(t.Context()); err != nil || len(texts) != 3 || strings.Join(texts, "") != "" {
		t.Errorf("%q, %v", texts, err)
	}
}
