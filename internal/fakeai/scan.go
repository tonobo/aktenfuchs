package fakeai

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"strings"

	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

const (
	scanWidth  = 1654 // A4 at 200 dpi
	scanHeight = 2339
)

// ScanImage draws text on a sheet of A4, a little grey and with specks, as a
// scanner would. turns rotates it clockwise by quarter turns.
func ScanImage(text string, turns int) (*image.Gray, error) {
	f, err := opentype.Parse(goregular.TTF)
	if err != nil {
		return nil, fmt.Errorf("font: %w", err)
	}
	face, err := opentype.NewFace(f, &opentype.FaceOptions{Size: 11.5, DPI: 200, Hinting: font.HintingFull})
	if err != nil {
		return nil, fmt.Errorf("font: %w", err)
	}
	defer func() { _ = face.Close() }()
	img := image.NewGray(image.Rect(0, 0, scanWidth, scanHeight))
	draw.Draw(img, img.Bounds(), image.NewUniform(color.Gray{Y: 247}), image.Point{}, draw.Src)
	d := font.Drawer{Dst: img, Src: image.NewUniform(color.Gray{Y: 35}), Face: face}
	y := 190
	for line := range strings.Lines(text) {
		d.Dot = fixed.P(160, y)
		d.DrawString(strings.TrimRight(line, "\r\n"))
		y += 46
	}
	noise := uint32(1)
	for i := range img.Pix {
		noise = noise*1664525 + 1013904223
		if noise>>26 == 0 { // sparse specks, below the threshold for ink
			img.Pix[i] -= uint8(noise >> 22 & 15)
		}
	}
	for range ((turns % 4) + 4) % 4 {
		img = quarterTurn(img)
	}
	return img, nil
}

func quarterTurn(src *image.Gray) *image.Gray {
	w, h := src.Rect.Dx(), src.Rect.Dy()
	dst := image.NewGray(image.Rect(0, 0, h, w))
	for y := range h {
		for x := range w {
			dst.Pix[x*dst.Stride+h-1-y] = src.Pix[y*src.Stride+x]
		}
	}
	return dst
}

// ScanPDF makes a PDF of scanned pages without a text layer.
func ScanPDF(pages ...string) ([]byte, error) {
	images := make([]image.Image, len(pages))
	for i, text := range pages {
		img, err := ScanImage(text, 0)
		if err != nil {
			return nil, err
		}
		images[i] = img
	}
	return ImagePDF(images...)
}

// ImagePDF makes a PDF with one image per page.
func ImagePDF(images ...image.Image) ([]byte, error) {
	var b bytes.Buffer
	var offsets []int
	object := func(format string, args ...any) {
		offsets = append(offsets, b.Len())
		fmt.Fprintf(&b, "%d 0 obj\n", len(offsets))
		fmt.Fprintf(&b, format, args...)
		b.WriteString("\nendobj\n")
	}
	b.WriteString("%PDF-1.4\n")
	object("<< /Type /Catalog /Pages 2 0 R >>")
	kids := make([]string, len(images))
	for i := range images {
		kids[i] = fmt.Sprintf("%d 0 R", 3+3*i)
	}
	object("<< /Type /Pages /Count %d /Kids [%s] >>", len(images), strings.Join(kids, " "))
	for i, img := range images {
		var pic bytes.Buffer
		if err := jpeg.Encode(&pic, img, &jpeg.Options{Quality: 80}); err != nil {
			return nil, fmt.Errorf("encode page: %w", err)
		}
		space := "/DeviceRGB"
		if _, ok := img.(*image.Gray); ok {
			space = "/DeviceGray"
		}
		w, h := img.Bounds().Dx(), img.Bounds().Dy()
		pw, ph := float64(w)*72/200, float64(h)*72/200
		object("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 %.1f %.1f] /Resources << /XObject << /I %d 0 R >> >> /Contents %d 0 R >>", pw, ph, 4+3*i, 5+3*i)
		object("<< /Type /XObject /Subtype /Image /Width %d /Height %d /ColorSpace %s /BitsPerComponent 8 /Filter /DCTDecode /Length %d >>\nstream\n%s\nendstream",
			w, h, space, pic.Len(), pic.String())
		content := fmt.Sprintf("q %.1f 0 0 %.1f 0 0 cm /I Do Q", pw, ph)
		object("<< /Length %d >>\nstream\n%s\nendstream", len(content), content)
	}
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(offsets)+1)
	for _, o := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offsets)+1, xref)
	return b.Bytes(), nil
}
