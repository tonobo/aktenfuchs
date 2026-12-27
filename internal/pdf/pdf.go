// Package pdf wraps the command line tools for PDF files (poppler, qpdf) and
// turns images into PDFs. It is a library, not a module.
//
// Every file gets its own temporary directory, tools run without a shell and
// with a time limit, and errors never quote what a tool has written, because
// that may contain parts of the document.
package pdf

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/text/unicode/norm"

	"aktenfuchs/internal/model"
	"aktenfuchs/internal/tool"
)

const (
	quick     = 30 * time.Second
	slow      = 3 * time.Minute
	maxText   = 64 << 20
	maxOutput = 1 << 20
	inkLevel  = 60 // grey levels away from the paper
	fullDisk  = 32 << 20
)

var (
	// ErrEncrypted means that no known password opens the file.
	ErrEncrypted = errors.New("pdf: the file is encrypted")
	// ErrBroken means that the file cannot be read, not even after a repair.
	ErrBroken = errors.New("pdf: the file is damaged")
	// ErrEmpty means that the file has no pages.
	ErrEmpty = errors.New("pdf: the file has no pages")

	// ErrTimeout means that a tool took too long. It may be the file, or a busy
	// machine.
	ErrTimeout = errors.New("pdf: the program takes too long")
	// ErrNoSpace means that a tool failed while the disk was full.
	ErrNoSpace = errors.New("pdf: no space left for temporary files")
	// ErrKilled means that a tool was killed, for example for want of memory.
	ErrKilled = errors.New("pdf: the program was killed")

	pagesLine = regexp.MustCompile(`(?m)^Pages:\s+(\d+)`)
)

// Tools runs the programs. The zero value works.
type Tools struct {
	TempDir string        // empty: the system's
	InkTime time.Duration // for one call of Ink; 0: 30 seconds
	// Observe learns about each run of a program; may be nil. err is that of
	// the program, or context.DeadlineExceeded if it took too long.
	Observe func(program string, start time.Time, err error)
}

// File is a PDF on disk, in a directory of its own. Close deletes it.
type File struct {
	dir     string
	name    string
	killed  bool // a tool was, for example because memory ran out
	inkTime time.Duration
	observe func(program string, start time.Time, err error)
	// Pages is known after Prepare.
	Pages int
	// Changed is set if Prepare had to decrypt or repair the file.
	Changed bool
	// Protection is what Prepare found, and removed if it could.
	Protection model.Protection
}

// PageRef is a page of a new file.
type PageRef struct {
	N      int // page of the source, from 1
	Rotate int // 0, 90, 180 or 270 degrees clockwise, in addition to what it has
}

// Open copies r into a new directory.
func (t *Tools) Open(r io.Reader) (*File, error) {
	dir, err := os.MkdirTemp(t.TempDir, "pdf-")
	if err != nil {
		return nil, fmt.Errorf("pdf: %w", err)
	}
	f := &File{dir: dir, name: "in.pdf", inkTime: cmp.Or(t.InkTime, quick), observe: t.Observe}
	out, err := os.OpenFile(f.Path(), os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err == nil {
		_, err = io.Copy(out, r)
		err = errors.Join(err, out.Close())
	}
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("pdf: %w", err)
	}
	return f, nil
}

// Path is where the file is now.
func (f *File) Path() string { return filepath.Join(f.dir, f.name) }

// Close deletes the file.
func (f *File) Close() {
	if f != nil {
		_ = os.RemoveAll(f.dir)
	}
}

// Prepare makes sure that the file can be read: it removes the encryption,
// trying the empty password and then the given ones, and repairs damage.
func (f *File) Prepare(ctx context.Context, passwords []string) error {
	var err error
	if f.Protection, err = f.Protected(ctx); err != nil {
		return err
	}
	switch f.Protection {
	case model.ProtectionRestricted:
		if err := f.rewrite(ctx, "", "--decrypt"); err != nil {
			return err
		}
	case model.ProtectionPassword:
		found := false
		for _, p := range spellings(passwords) {
			code, _, err := f.run(ctx, quick, p+"\n", "qpdf", "--password-file=-", "--requires-password", f.name)
			if err != nil {
				return err
			}
			if code != 3 {
				continue
			}
			if err := f.rewrite(ctx, p+"\n", "--password-file=-", "--decrypt"); err != nil {
				return err
			}
			found = true
			break
		}
		if !found {
			return ErrEncrypted
		}
	}

	n, err := f.count(ctx)
	if err != nil {
		return err
	}
	if n < 0 {
		// pdfinfo also gives up on a sound file without pages.
		code, out, err := f.run(ctx, quick, "", "qpdf", "--show-npages", f.name)
		if err != nil {
			return err
		}
		if (code == 0 || code == 3) && strings.TrimSpace(string(out)) == "0" {
			return ErrEmpty
		}
		if err := f.rewrite(ctx, ""); err != nil {
			return err
		}
		if n, err = f.count(ctx); err != nil {
			return err
		}
		if n <= 0 {
			return f.broken()
		}
	}
	if n == 0 {
		return ErrEmpty
	}
	f.Pages = n
	return nil
}

// Protected looks at a file without changing it.
func (f *File) Protected(ctx context.Context) (model.Protection, error) {
	// 0: another password is needed, 3: the empty one is right, 2: not encrypted
	// or not readable.
	code, _, err := f.run(ctx, quick, "", "qpdf", "--requires-password", f.name)
	if err != nil {
		return "", err
	}
	switch code {
	case 0:
		return model.ProtectionPassword, nil
	case 3:
		return model.ProtectionRestricted, nil
	}
	return model.ProtectionNone, nil
}

// spellings returns the passwords that can be tried. Some systems type an umlaut
// as two characters, and others wrote the password as one. qpdf tries the older
// encodings itself.
func spellings(passwords []string) (out []string) {
	for _, p := range passwords {
		for _, s := range []string{p, norm.NFC.String(p), norm.NFD.String(p)} {
			if s != "" && !strings.ContainsAny(s, "\r\n") && !slices.Contains(out, s) {
				out = append(out, s)
			}
		}
	}
	return out
}

// rewrite lets qpdf write the file anew and takes the result.
func (f *File) rewrite(ctx context.Context, stdin string, args ...string) error {
	next := "clean.pdf"
	if f.name == next {
		next = "clean2.pdf"
	}
	code, _, err := f.run(ctx, slow, stdin, "qpdf", slices.Concat([]string{"--deterministic-id"}, args, []string{f.name, next})...)
	if err != nil {
		return err
	}
	if code != 0 && code != 3 { // 3: with warnings
		return f.broken()
	}
	f.name, f.Changed = next, true
	return nil
}

// count returns the number of pages, or -1 if the file cannot be read.
func (f *File) count(ctx context.Context) (int, error) {
	code, out, err := f.run(ctx, quick, "", "pdfinfo", f.name)
	if err != nil {
		return 0, err
	}
	m := pagesLine.FindSubmatch(out)
	if code != 0 || m == nil {
		return -1, nil
	}
	return strconv.Atoi(string(m[1]))
}

// Text returns the text layer of every page, as close to the layout as plain
// text can be, so that an amount stays next to its label.
func (f *File) Text(ctx context.Context) ([]string, error) {
	code, out, err := f.runLimit(ctx, slow, maxText, "", "pdftotext", "-layout", "-enc", "UTF-8", "-eol", "unix", f.name, "-")
	if err != nil {
		return nil, err
	}
	pages := make([]string, f.Pages)
	if code != 0 {
		return pages, nil // there may still be something to see
	}
	copy(pages, strings.Split(string(out), "\f"))
	for i, p := range pages {
		pages[i] = strings.Trim(wide.ReplaceAllString(p, "   "), "\n ")
	}
	return pages, nil
}

var wide = regexp.MustCompile(`[ \t]{3,}`)

// Ink returns how much of a page is not paper, from 0 to 1.
func (f *File) Ink(ctx context.Context, page int) (float64, error) {
	n := strconv.Itoa(page)
	defer func() { _ = os.Remove(filepath.Join(f.dir, "ink.pgm")) }()
	code, _, err := f.run(ctx, f.inkTime, "", "pdftoppm", "-f", n, "-l", n, "-scale-to", "800", "-gray", "-singlefile", f.name, "ink")
	if err != nil {
		return 0, err
	}
	pgm, err := os.ReadFile(filepath.Join(f.dir, "ink.pgm"))
	var w, h, white int
	if code != 0 || err != nil {
		return 0, f.broken()
	}
	if _, err := fmt.Sscanf(string(pgm[:min(len(pgm), 64)]), "P5\n%d %d\n%d\n", &w, &h, &white); err != nil || w*h <= 0 || w*h > len(pgm) {
		return 0, f.broken()
	}
	pixels := pgm[len(pgm)-w*h:]
	var histogram [256]int
	for _, p := range pixels {
		histogram[p]++
	}
	paper, seen := 0, 0
	for ; paper < 255; paper++ {
		if seen += histogram[paper]; seen > len(pixels)/2 {
			break
		}
	}
	ink := 0
	for level, count := range histogram {
		if level < paper-inkLevel || level > paper+inkLevel {
			ink += count
		}
	}
	return float64(ink) / float64(len(pixels)), nil
}

// Image renders a page as JPEG with the given length of the long side.
func (f *File) Image(ctx context.Context, page, size, quality int) ([]byte, error) {
	n := strconv.Itoa(page)
	name := filepath.Join(f.dir, "page.jpg")
	defer func() { _ = os.Remove(name) }()
	code, _, err := f.run(ctx, slow, "", "pdftoppm", "-f", n, "-l", n, "-scale-to", strconv.Itoa(size),
		"-jpeg", "-jpegopt", "quality="+strconv.Itoa(quality), "-singlefile", f.name, "page")
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(name) //nolint:gosec // our own temporary file
	if code != 0 || err != nil {
		return nil, f.broken()
	}
	return b, nil
}

// Select makes a new PDF of some pages. Equal input gives equal bytes.
func (f *File) Select(ctx context.Context, pages []PageRef) ([]byte, error) {
	if len(pages) == 0 {
		return nil, ErrEmpty
	}
	list := make([]int, len(pages))
	turned := map[int][]int{} // by angle, counted in the new file
	for i, p := range pages {
		if p.N < 1 || p.N > f.Pages {
			return nil, fmt.Errorf("pdf: no page %d", p.N)
		}
		list[i] = p.N
		if p.Rotate != 0 {
			turned[p.Rotate] = append(turned[p.Rotate], i+1)
		}
	}
	args := []string{"--deterministic-id", f.name, "--pages", ".", ranges(list), "--"}
	for _, angle := range []int{90, 180, 270} {
		if len(turned[angle]) > 0 {
			args = append(args, "--rotate=+"+strconv.Itoa(angle)+":"+ranges(turned[angle]))
		}
	}
	return f.build(ctx, append(args, "out.pdf"))
}

// Merge appends the pages of others. The files must have been prepared.
func (f *File) Merge(ctx context.Context, others ...*File) ([]byte, error) {
	args := []string{"--deterministic-id", f.name, "--pages", "."}
	for _, o := range others {
		path, err := filepath.Abs(o.Path())
		if err != nil {
			return nil, err
		}
		args = append(args, path)
	}
	return f.build(ctx, append(args, "--", "out.pdf"))
}

func (f *File) build(ctx context.Context, args []string) ([]byte, error) {
	name := filepath.Join(f.dir, "out.pdf")
	defer func() { _ = os.Remove(name) }()
	code, _, err := f.run(ctx, slow, "", "qpdf", args...)
	if err != nil {
		return nil, err
	}
	if code != 0 && code != 3 {
		return nil, f.broken()
	}
	return os.ReadFile(name) //nolint:gosec // our own temporary file
}

// ranges writes 1,2,3,7 as 1-3,7: a long list would not fit on a command line.
func ranges(n []int) string {
	var b strings.Builder
	for i := 0; i < len(n); {
		j := i
		for j+1 < len(n) && n[j+1] == n[j]+1 {
			j++
		}
		if b.Len() > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.Itoa(n[i]))
		if j > i {
			b.WriteString("-" + strconv.Itoa(n[j]))
		}
		i = j + 1
	}
	return b.String()
}

func (f *File) run(ctx context.Context, limit time.Duration, stdin, name string, args ...string) (code int, out []byte, err error) {
	return f.runLimit(ctx, limit, maxOutput, stdin, name, args...)
}

// runLimit starts a tool in the directory of the file. A tool that fails gives
// its exit code and no error; one that takes too long has a file it cannot
// handle, or a machine without time for it, which is ErrTimeout unless ctx has
// ended.
func (f *File) runLimit(ctx context.Context, limit time.Duration, maxOut int, stdin, name string, args ...string) (code int, out []byte, err error) {
	limited, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	cmd := tool.Command(limited, f.dir, name, args...)
	cmd.WaitDelay = 2 * time.Second
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	w := &limitedBuffer{limit: maxOut}
	cmd.Stdout = w
	start := time.Now()
	err = cmd.Run()
	if f.observe != nil {
		f.observe(name, start, outcome(limited, cmd, err))
	}
	var exit *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return 0, nil, ctx.Err()
	case limited.Err() != nil:
		return 0, nil, fmt.Errorf("%w: %s", ErrTimeout, name)
	case errors.As(err, &exit):
		if exit.ExitCode() < 0 {
			f.killed = true
		}
		return exit.ExitCode(), w.Bytes(), nil
	case err != nil:
		return 0, nil, fmt.Errorf("pdf: run %s: %w", name, err)
	}
	return 0, w.Bytes(), nil
}

// outcome is the error of a program for Observe.
func outcome(ctx context.Context, cmd *exec.Cmd, err error) error {
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case cmd.Args[0] == "qpdf" && cmd.ProcessState != nil:
		// 3: with warnings; 2 answers "is a password needed" with no.
		if c := cmd.ProcessState.ExitCode(); c == 3 || c == 2 && slices.Contains(cmd.Args, "--requires-password") {
			return nil
		}
	}
	return err
}

// broken is the error of a tool that failed. That says nothing about the file if
// the disk is full or the tool was killed.
func (f *File) broken() error {
	if f.killed {
		f.killed = false
		return ErrKilled
	}
	var fs syscall.Statfs_t
	if err := syscall.Statfs(f.dir, &fs); err == nil && noSpace(fs.Bavail, fs.Bsize) {
		return ErrNoSpace
	}
	return ErrBroken
}

func noSpace(blocks uint64, size int64) bool { return blocks < fullDisk/uint64(max(size, 1)) }

// limitedBuffer drops what is too much.
type limitedBuffer struct {
	bytes.Buffer
	limit int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if room := b.limit - b.Len(); room > 0 {
		b.Buffer.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

// Bytes returns the content of the file as it is now.
func (f *File) Bytes() ([]byte, error) { return os.ReadFile(f.Path()) }
