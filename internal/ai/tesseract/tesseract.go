// Package tesseract reads text from scans on this machine, with the command
// line tools tesseract, pdfinfo and pdftoppm. Nothing leaves the system.
package tesseract

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"aktenfuchs/internal/tool"
)

const (
	defaultPageTimeout = 2 * time.Minute
	infoTimeout        = 30 * time.Second
	maxPages           = 2000
	dpi                = 300
	minContrast        = 40   // of 256 grey levels, to count as ink
	minInk             = 50   // pixels; less is an empty page
	maxPixels          = 7000 // long side of a rendered page; A4 at 300 dpi has 3508
)

var (
	// ErrMissing means that a tool or its language data is not installed.
	ErrMissing = errors.New("tesseract is not installed")
	// ErrBroken means that the file cannot be read, now or later.
	ErrBroken = errors.New("the file cannot be read")

	pageSize = regexp.MustCompile(`(?m)^Page\s+(\d+) size:\s+([\d.]+) x ([\d.]+) pts`)
)

// Reader runs Tesseract. The zero value works.
type Reader struct {
	TempDir     string        // empty: the system's
	Lang        string        // wanted languages, e.g. deu+eng; empty: those of deu and eng that are installed
	PageTimeout time.Duration // 0: two minutes
	// Observe learns about each run of a program; may be nil.
	Observe func(program string, start time.Time, err error)

	mu        sync.Mutex
	installed []string
}

// Page is the text of one page.
type Page struct {
	N          int // from 1
	Text       string
	Confidence *float64 // 0 to 1, nil on a page without words
	Failed     bool     // no text because Tesseract failed or took too long
}

// Languages returns the installed languages, without the pseudo language osd.
func (r *Reader) Languages(ctx context.Context) ([]string, error) {
	all, err := r.list(ctx)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(slices.Clone(all), func(l string) bool { return l == "osd" }), nil
}

func (r *Reader) list(ctx context.Context) ([]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.installed != nil {
		return r.installed, nil
	}
	out, err := r.run(ctx, infoTimeout, "", "tesseract", "--list-langs")
	if err != nil {
		return nil, err
	}
	var langs []string
	for i, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line = strings.TrimSpace(line); i > 0 && line != "" { // the first line is a heading
			langs = append(langs, line)
		}
	}
	r.installed = langs
	return langs, nil
}

// options returns the languages in the order Tesseract should try them, and
// the page segmentation mode.
func (r *Reader) options(ctx context.Context, lang string) (langs, psm string, err error) {
	installed, err := r.list(ctx)
	if err != nil {
		return "", "", err
	}
	standard := []string{"deu", "eng"}
	if lang == "en" {
		standard = []string{"eng", "deu"}
	}
	wanted := standard
	if r.Lang != "" {
		wanted = strings.Split(r.Lang, "+")
	}
	usable := func(l string) bool { return l != "osd" && slices.Contains(installed, l) }
	var use []string
	for _, l := range slices.Concat(wanted, standard) {
		if usable(l) && !slices.Contains(use, l) && (len(use) == 0 || slices.Contains(wanted, l)) {
			use = append(use, l)
		}
	}
	if len(use) == 0 {
		if i := slices.IndexFunc(installed, usable); i >= 0 {
			use = installed[i : i+1]
		}
	}
	if len(use) == 0 {
		return "", "", fmt.Errorf("%w: no language data", ErrMissing)
	}
	psm = "3" // automatic layout
	if slices.Contains(installed, "osd") {
		psm = "1" // also finds out which way is up
	}
	return strings.Join(use, "+"), psm, nil
}

// Read returns the pages of a PDF or an image. lang is de, en or empty. A page
// that fails is returned empty and marked; if all fail, Read fails.
func (r *Reader) Read(ctx context.Context, data []byte, mime, lang string) ([]Page, error) {
	langs, psm, err := r.options(ctx, lang)
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(r.TempDir, "ocr-")
	if err != nil {
		return nil, fmt.Errorf("temporary directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	in := filepath.Join(dir, "in")
	if err := os.WriteFile(in, data, 0o600); err != nil {
		return nil, fmt.Errorf("temporary file: %w", err)
	}
	if mime != "application/pdf" && !bytes.HasPrefix(data, []byte("%PDF-")) {
		pages, err := r.recognize(ctx, dir, in, langs, psm)
		if err != nil && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, ErrMissing) && ctx.Err() == nil {
			err = ErrBroken
		}
		return pages, err
	}

	resolutions, err := r.measure(ctx, dir)
	if err != nil {
		return nil, err
	}
	pages := make([]Page, 0, len(resolutions))
	var last error
	failed := 0
	for i, res := range resolutions {
		p, err := r.page(ctx, dir, i+1, res, langs, psm)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if errors.Is(err, ErrMissing) {
			return nil, err
		}
		if err != nil {
			last = err
			failed++
		}
		pages = append(pages, p)
	}
	if failed == len(pages) {
		return nil, last
	}
	return pages, nil
}

// measure returns the resolution to render each page with.
func (r *Reader) measure(ctx context.Context, dir string) ([]int, error) {
	out, err := r.run(ctx, infoTimeout, dir, "pdfinfo", "-f", "1", "-l", strconv.Itoa(maxPages), "in")
	if err != nil {
		if errors.Is(err, ErrMissing) || errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
			return nil, err
		}
		return nil, ErrBroken
	}
	var all []int
	for _, m := range pageSize.FindAllSubmatch(out, -1) {
		w, _ := strconv.ParseFloat(string(m[2]), 64)
		h, _ := strconv.ParseFloat(string(m[3]), 64)
		res := float64(dpi)
		if long := math.Max(w, h) / 72; long > 0 {
			res = math.Min(res, maxPixels/long)
		}
		all = append(all, max(1, int(res)))
	}
	if len(all) == 0 {
		return nil, ErrBroken
	}
	return all, nil
}

func (r *Reader) page(ctx context.Context, dir string, n, res int, langs, psm string) (Page, error) {
	bad := Page{N: n, Failed: true}
	num := strconv.Itoa(n)
	_, err := r.run(ctx, r.timeout(), dir, "pdftoppm", "-f", num, "-l", num, "-r", strconv.Itoa(res), "-gray", "-singlefile", "in", "page")
	if err != nil {
		return bad, err
	}
	img := filepath.Join(dir, "page.pgm")
	defer func() { _ = os.Remove(img) }()
	if blank(img) {
		return Page{N: n}, nil
	}
	pages, err := r.recognize(ctx, dir, img, langs, psm)
	if err != nil {
		return bad, err
	}
	pages[0].N = n
	return pages[0], nil
}

// blank reports whether a rendered page has no ink. Tesseract would spend a long
// time on the paper's noise and find letters in it, as on the empty backs that
// a duplex scan brings.
func blank(file string) bool {
	pgm, err := os.ReadFile(file) //nolint:gosec // our own temporary file
	if err != nil {
		return false
	}
	var w, h, white int
	if _, err := fmt.Sscanf(string(pgm[:min(len(pgm), 64)]), "P5\n%d %d\n%d\n", &w, &h, &white); err != nil || white != 255 || w*h <= 0 || w*h > len(pgm) {
		return false
	}
	pixels := pgm[len(pgm)-w*h:]
	var histogram [256]int
	for _, p := range pixels {
		histogram[p]++
	}
	paper, seen := 0, 0
	for seen <= len(pixels)/2 && paper < 255 {
		seen += histogram[paper]
		paper++
	}
	ink := 0
	for level, n := range histogram {
		if level < paper-minContrast || level > paper+minContrast {
			ink += n
		}
	}
	return ink < minInk
}

func (r *Reader) timeout() time.Duration {
	if r.PageTimeout > 0 {
		return r.PageTimeout
	}
	return defaultPageTimeout
}

// recognize reads an image, which may have several pages (TIFF).
func (r *Reader) recognize(ctx context.Context, dir, img, langs, psm string) ([]Page, error) {
	out, err := r.run(ctx, r.timeout(), dir, "tesseract", img, "stdout", "-l", langs, "--psm", psm, "-c", "tessedit_create_tsv=1")
	if err != nil {
		return nil, err
	}
	return parseTSV(string(out)), nil
}

// parseTSV puts the words back into lines and paragraphs. The columns are
// level, page, block, paragraph, line, word, left, top, width, height,
// confidence and text.
func parseTSV(tsv string) []Page {
	var (
		pages    []Page
		text     strings.Builder
		sum      float64
		weight   int
		par, row string
	)
	finish := func() {
		if len(pages) == 0 {
			return
		}
		p := &pages[len(pages)-1]
		p.Text = text.String()
		if weight > 0 {
			c := math.Round(sum/float64(weight)*10) / 1000
			p.Confidence = &c
		}
		text.Reset()
		sum, weight, par, row = 0, 0, "", ""
	}
	for line := range strings.Lines(tsv) {
		c := strings.SplitN(strings.TrimRight(line, "\r\n"), "\t", 12)
		if len(c) < 11 {
			continue
		}
		if c[0] == "1" {
			finish()
			pages = append(pages, Page{N: len(pages) + 1})
			continue
		}
		if c[0] != "5" || len(c) < 12 || strings.TrimSpace(c[11]) == "" || len(pages) == 0 {
			continue
		}
		newPar := c[2] + "/" + c[3]
		newRow := newPar + "/" + c[4]
		switch {
		case text.Len() == 0:
		case newPar != par:
			text.WriteString("\n\n")
		case newRow != row:
			text.WriteByte('\n')
		default:
			text.WriteByte(' ')
		}
		par, row = newPar, newRow
		text.WriteString(c[11])
		if conf, err := strconv.ParseFloat(c[10], 64); err == nil && conf >= 0 {
			sum += conf * float64(len(c[11]))
			weight += len(c[11])
		}
	}
	finish()
	if len(pages) == 0 {
		return []Page{{N: 1}}
	}
	return pages
}

// run starts a tool without a shell. Errors name the tool only: its messages
// may quote the file.
func (r *Reader) run(ctx context.Context, limit time.Duration, dir, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	cmd := tool.Command(ctx, dir, name, args...)
	cmd.WaitDelay = 2 * time.Second
	start := time.Now()
	out, err := cmd.Output()
	if r.Observe != nil {
		seen := err
		if ctx.Err() != nil {
			seen = ctx.Err()
		}
		r.Observe(name, start, seen)
	}
	switch {
	case err == nil:
		return out, nil
	case ctx.Err() != nil:
		return nil, fmt.Errorf("%s: %w", name, ctx.Err())
	case errors.Is(err, exec.ErrNotFound):
		return nil, fmt.Errorf("%w: %s", ErrMissing, name)
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return nil, fmt.Errorf("%s failed: %s", name, exit.ProcessState)
	}
	return nil, fmt.Errorf("start %s: %w", name, err)
}
