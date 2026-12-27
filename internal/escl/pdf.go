package escl

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image/color"
	"image/jpeg"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"aktenfuchs/internal/channels/feed"
	"aktenfuchs/internal/tool"
)

const (
	joinTimeout = 2 * time.Minute
	headSize    = 512 // enough for the kind of file and its resolution
)

// join makes one PDF of all pages, which are files in dir, and returns its
// file.
func join(ctx context.Context, dir string, pages []string, format string) (string, error) {
	first, err := head(pages[0])
	if err != nil {
		return "", err
	}
	// Some devices send another format than they were asked for.
	if bytes.HasPrefix(first, []byte{0xff, 0xd8}) {
		format = mimeJPEG
	} else if bytes.HasPrefix(first, []byte("%PDF")) {
		format = mimePDF
	}
	out := filepath.Join(dir, "out.pdf")
	if format == mimeJPEG {
		f, err := os.OpenFile(out, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			return "", err
		}
		return out, errors.Join(fromJPEGs(f, pages), f.Close())
	}
	if len(pages) == 1 {
		return pages[0], nil
	}
	return out, joinPDFs(ctx, out, pages)
}

// head returns the beginning of a file.
func head(name string) ([]byte, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return io.ReadAll(io.LimitReader(f, headSize))
}

func joinPDFs(ctx context.Context, out string, pages []string) error {
	ctx, cancel := context.WithTimeout(ctx, joinTimeout)
	defer cancel()
	args := append([]string{"--empty", "--pages"}, pages...)
	msg, err := tool.Command(ctx, "", "qpdf", append(args, "--", out)...).CombinedOutput()
	var exit *exec.ExitError
	if err != nil && (!errors.As(err, &exit) || exit.ExitCode() != 3) { // 3: only warnings
		return fmt.Errorf("qpdf: %w: %.300s", err, msg)
	}
	return nil
}

// pdfWriter remembers where the objects begin. Its error is that of the first
// failed write.
type pdfWriter struct {
	w       *bufio.Writer
	size    int
	offsets []int
}

func (p *pdfWriter) printf(format string, args ...any) {
	n, _ := fmt.Fprintf(p.w, format, args...) // bufio keeps the error
	p.size += n
}

func (p *pdfWriter) begin() {
	p.offsets = append(p.offsets, p.size)
	p.printf("%d 0 obj\n", len(p.offsets))
}

func (p *pdfWriter) object(format string, args ...any) {
	p.begin()
	p.printf(format, args...)
	p.printf("\nendobj\n")
}

// fromJPEGs puts each picture on a page of its size, without encoding it
// again.
func fromJPEGs(w io.Writer, pages []string) error {
	p := &pdfWriter{w: bufio.NewWriter(w)}
	p.printf("%%PDF-1.4\n%%\xe2\xe3\xcf\xd3\n")
	p.object("<< /Type /Catalog /Pages 2 0 R >>")
	kids := ""
	for i := range pages {
		kids += fmt.Sprintf("%d 0 R ", 3+3*i)
	}
	p.object("<< /Type /Pages /Count %d /Kids [%s] >>", len(pages), kids)
	for i, name := range pages {
		if err := p.jpeg(i, name); err != nil {
			return err
		}
	}
	start := p.size
	p.printf("xref\n0 %d\n0000000000 65535 f \n", len(p.offsets)+1)
	for _, o := range p.offsets {
		p.printf("%010d 00000 n \n", o)
	}
	p.printf("trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(p.offsets)+1, start)
	return p.w.Flush()
}

func (p *pdfWriter) jpeg(i int, name string) error {
	first, err := head(name)
	if err != nil {
		return err
	}
	f, err := os.Open(name)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	c, err := jpeg.DecodeConfig(f)
	if err != nil {
		return errors.Join(feed.Problemf("Page %d from the scanner is damaged.%s", i+1, nothingStored), err)
	}
	size, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	space := "/DeviceRGB"
	switch c.ColorModel {
	case color.GrayModel:
		space = "/DeviceGray"
	case color.CMYKModel:
		space = "/DeviceCMYK /Decode [1 0 1 0 1 0 1 0]"
	}
	dpi := float64(density(first))
	w, h := float64(c.Width)*72/dpi, float64(c.Height)*72/dpi
	content := fmt.Sprintf("q %.2f 0 0 %.2f 0 0 cm /I Do Q", w, h)
	p.object("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 %.2f %.2f] /Resources << /XObject << /I %d 0 R >> >> /Contents %d 0 R >>", w, h, 5+3*i, 4+3*i)
	p.object("<< /Length %d >>\nstream\n%s\nendstream", len(content), content)
	p.begin()
	p.printf("<< /Type /XObject /Subtype /Image /Width %d /Height %d /BitsPerComponent 8 /ColorSpace %s /Filter /DCTDecode /Length %d >>\nstream\n",
		c.Width, c.Height, space, size)
	n, err := io.Copy(p.w, f)
	p.size += int(n)
	p.printf("\nendstream\nendobj\n")
	return err
}

// density reads the dots per inch from the JFIF header; without one it is what
// we asked for.
func density(p []byte) int {
	if len(p) > 18 && p[2] == 0xff && p[3] == 0xe0 && string(p[6:10]) == "JFIF" {
		x := int(binary.BigEndian.Uint16(p[14:]))
		switch p[13] {
		case 1:
		case 2:
			x = int(float64(x)*2.54 + 0.5)
		default:
			x = 0
		}
		if x >= 72 && x <= 2400 {
			return x
		}
	}
	return resolution
}
