package tesseract_test

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"aktenfuchs/internal/ai/tesseract"
	"aktenfuchs/internal/fakeai"
)

const letter = `Stadtwerke Falkenbrück GmbH
Musterweg 12, 12345 Falkenbrück

Rechnung Nr. SW-2026-0815
Rechnungsdatum: 14.11.2026

für die Lieferung von Strom im Oktober berechnen wir
Ihnen den folgenden Betrag. Bitte überweisen Sie ihn auf
das unten genannte Konto. Vielen Dank für Ihr Vertrauen.

Gesamtbetrag: 84,75 EUR`

func scan(t *testing.T, text string, turns int) *image.Gray {
	t.Helper()
	img, err := fakeai.ScanImage(text, turns)
	if err != nil {
		t.Fatal(err)
	}
	return img
}

func TestLanguagesLeaveOutOSD(t *testing.T) {
	t.Parallel()
	langs, err := new(tesseract.Reader).Languages(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(langs) == 0 || slices.Contains(langs, "osd") {
		t.Errorf("languages = %v", langs)
	}
}

func TestReadsImagesInAllOrientations(t *testing.T) {
	t.Parallel()
	for turns := range 4 {
		var b bytes.Buffer
		if err := png.Encode(&b, scan(t, letter, turns)); err != nil {
			t.Fatal(err)
		}
		pages, err := new(tesseract.Reader).Read(t.Context(), b.Bytes(), "image/png", "de")
		if err != nil {
			t.Fatal(err)
		}
		if len(pages) != 1 || pages[0].N != 1 || !strings.Contains(pages[0].Text, "Falkenbrück") || !strings.Contains(pages[0].Text, "84,75") {
			t.Fatalf("%d turns: %+v", turns, pages)
		}
		if c := pages[0].Confidence; c == nil || *c < 0.7 || *c > 1 {
			t.Errorf("%d turns: confidence %v", turns, c)
		}
	}
}

func TestReadsEveryPageOfAPDF(t *testing.T) {
	t.Parallel()
	pdf, err := fakeai.ImagePDF(scan(t, letter, 0), scan(t, "", 0), scan(t, strings.ReplaceAll(letter, "84,75", "71,56"), 1))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	pages, err := (&tesseract.Reader{TempDir: dir, Lang: "xyz+deu"}).Read(t.Context(), pdf, "application/pdf", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(pages) != 3 || pages[2].N != 3 {
		t.Fatalf("pages: %+v", pages)
	}
	if !strings.Contains(pages[0].Text, "84,75") || strings.TrimSpace(pages[1].Text) != "" || !strings.Contains(pages[2].Text, "71,56") {
		t.Errorf("wrong text: %+v", pages)
	}
	if pages[1].Failed || pages[1].Confidence != nil {
		t.Errorf("the empty page did not simply stay empty: %+v", pages[1])
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Errorf("left files behind: %v", left)
	}
}

func TestBrokenFiles(t *testing.T) {
	t.Parallel()
	for name, data := range map[string]string{"application/pdf": "%PDF-1.4 nothing", "image/png": "not an image"} {
		if _, err := new(tesseract.Reader).Read(t.Context(), []byte(data), name, ""); !errors.Is(err, tesseract.ErrBroken) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestTimeouts(t *testing.T) {
	t.Parallel()
	pdf, err := fakeai.ScanPDF(letter)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (&tesseract.Reader{PageTimeout: time.Millisecond}).Read(t.Context(), pdf, "application/pdf", ""); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("page timeout: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := new(tesseract.Reader).Read(ctx, pdf, "application/pdf", ""); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled: %v", err)
	}
}

// Not parallel: it changes PATH, to run stand-ins for the tools.
func TestASlowPageDoesNotLoseTheOthers(t *testing.T) {
	bin := t.TempDir()
	tool := func(name, script string) {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+script), 0o700); err != nil { //nolint:gosec // must be executable
			t.Fatal(err)
		}
	}
	tool("pdfinfo", `printf 'Page    1 size: 595 x 842 pts\nPage    2 size: 595 x 842 pts\n'`)
	tool("pdftoppm", `echo "$2" > page.pgm`)
	tool("tesseract", `case "$1" in --list-langs) printf 'List\neng\n'; exit;; esac
case "$4$6" in eng3) ;; *) exit 1;; esac
if grep -q 1 "$1"; then exec sleep 20; fi
printf '1\t1\t0\t0\t0\t0\t0\t0\t9\t9\t-1\t\n5\t1\t1\t1\t1\t1\t0\t0\t9\t9\t90.0\tHello\n'`)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	pages, err := (&tesseract.Reader{PageTimeout: 700 * time.Millisecond}).Read(t.Context(), []byte("%PDF-"), "application/pdf", "de")
	if err != nil {
		t.Fatal(err)
	}
	if len(pages) != 2 || !pages[0].Failed || pages[0].Text != "" || pages[1].Text != "Hello" || *pages[1].Confidence != 0.9 {
		t.Errorf("pages: %+v", pages)
	}

	t.Setenv("PATH", t.TempDir())
	if _, err := new(tesseract.Reader).Read(t.Context(), []byte("%PDF-"), "application/pdf", ""); !errors.Is(err, tesseract.ErrMissing) {
		t.Errorf("without tools: %v", err)
	}
}
