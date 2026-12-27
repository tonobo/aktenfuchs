package pdf

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"math"
	"strings"
	"time"

	"golang.org/x/image/bmp"
	"golang.org/x/image/tiff"
	"golang.org/x/image/webp"
)

const (
	pageLong    = 842.0 // points, the long side of A4
	screenScale = 0.6   // points per pixel of small pictures: 120 dpi
	maxFrames   = 500   // pages of a TIFF
	jpegQuality = 90

	// A photo is not decoded here, so the limit is only for the programs that
	// show it. Decoding needs up to 12 bytes per pixel.
	maxPhoto   = 250_000_000 // pixels
	maxDecoded = 50_000_000
	maxGray    = 150_000_000 // one byte per pixel
	// All pages of a TIFF together, where color counts four times: 300 pages of A4
	// in 600 dpi are fine, and nothing takes longer than some minutes.
	maxPixels = 12_000_000_000

	maxImagePDF = 500 << 20 // bytes of the PDF
)

var (
	// ErrBusy means that another image is being decoded, for longer than one waits.
	ErrBusy = errors.New("pdf: another image is being decoded")
	// ErrUnsupported means an image we cannot read, or one that is too large.
	ErrUnsupported = errors.New("pdf: this kind of image is not supported")

	// decoding lets one image at a time use that much memory.
	decoding = make(chan struct{}, 1)

	// matrices place an image on a page of width 1 and height 1, for each EXIF
	// orientation. PDF counts from the bottom left.
	matrices = [9][6]float64{
		{}, {1, 0, 0, 1, 0, 0}, {-1, 0, 0, 1, 1, 0}, {-1, 0, 0, -1, 1, 1}, {1, 0, 0, -1, 0, 1},
		{0, -1, -1, 0, 1, 1}, {0, -1, 1, 0, 0, 1}, {0, 1, 1, 0, 0, 0}, {0, 1, -1, 0, 1, 0},
	}
)

// picture is an image as it goes into a PDF.
type picture struct {
	data          []byte
	filter        string // DCTDecode or FlateDecode
	space         string
	decode        string // for inverted colors
	width, height int
	orientation   int // 1 to 8, as in EXIF
}

// Decodes tells whether FromImage has to decode images of this type.
func Decodes(mime string) bool { return strings.HasPrefix(mime, "image/") && mime != "image/jpeg" }

// Turn waits until no other image is being decoded. Whoever holds something that
// others need, waits before that: an image can take minutes.
func Turn(ctx context.Context, wait time.Duration) (end func(), err error) {
	select {
	case decoding <- struct{}{}:
		return func() { <-decoding }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(wait):
		return nil, ErrBusy
	}
}

// FromImage writes a PDF with one page per picture in the file; only TIFF can
// have several. The pages are upright. Photos keep their data unchanged. No
// more than one decoded picture is in memory at a time. A few KB can claim many
// large pages, so ctx ends the work between two of them. If Decodes says so, the
// caller has the Turn.
func FromImage(ctx context.Context, w io.Writer, data []byte, mime string) error {
	out := newWriter(w)
	if mime == "image/jpeg" {
		p, err := readJPEG(data)
		if err != nil {
			return err
		}
		if err := out.add(p); err != nil {
			return err
		}
		return out.close()
	}
	if mime == "image/tiff" {
		if err := readTIFF(ctx, data, out.add); err != nil {
			return err
		}
		return out.close()
	}
	p, err := readOther(data, mime)
	if err != nil {
		return err
	}
	if err := out.add(p); err != nil {
		return err
	}
	return out.close()
}

func readOther(data []byte, mime string) (picture, error) {
	type format struct {
		config func([]byte) (image.Config, error)
		decode func([]byte) (image.Image, error)
	}
	f, ok := map[string]format{
		"image/png": {func(b []byte) (image.Config, error) { return png.DecodeConfig(bytes.NewReader(b)) },
			func(b []byte) (image.Image, error) { return png.Decode(bytes.NewReader(b)) }},
		"image/gif": {func(b []byte) (image.Config, error) { return gif.DecodeConfig(bytes.NewReader(b)) },
			func(b []byte) (image.Image, error) { return gif.Decode(bytes.NewReader(b)) }},
		"image/webp": {func(b []byte) (image.Config, error) { return webp.DecodeConfig(bytes.NewReader(b)) },
			func(b []byte) (image.Image, error) { return webp.Decode(bytes.NewReader(b)) }},
		"image/bmp": {func(b []byte) (image.Config, error) { return bmp.DecodeConfig(bytes.NewReader(b)) },
			func(b []byte) (image.Image, error) { return bmp.Decode(bytes.NewReader(b)) }},
	}[mime]
	if !ok {
		return picture{}, ErrUnsupported
	}
	c, err := f.config(data)
	if err != nil {
		return picture{}, ErrBroken
	}
	if tooLarge(c) {
		return picture{}, ErrUnsupported
	}
	img, err := f.decode(data)
	if err != nil {
		return picture{}, ErrBroken
	}
	p, err := encode(img)
	if mime == "image/webp" {
		p.orientation = webpOrientation(data)
	}
	return p, err
}

func tooLarge(c image.Config) bool {
	limit := maxDecoded
	switch c.ColorModel {
	case color.GrayModel:
		limit = maxGray
	case color.Gray16Model, color.RGBA64Model, color.NRGBA64Model: // twice the memory
		limit = maxDecoded / 2
	}
	return c.Width <= 0 || c.Height <= 0 || c.Width > limit/c.Height
}

// readTIFF hands on all pages of the file, one after the other. The decoder
// knows only the first one, so the pointer to it is changed in a copy.
func readTIFF(ctx context.Context, data []byte, add func(picture) error) error {
	data = bytes.Clone(data)
	order := byteOrder(data)
	if order == nil || len(data) < 8 {
		return ErrBroken
	}
	// All directories first: a file with too many pages shall not cost much time.
	type frame struct {
		at          uint32
		orientation int
	}
	var frames []frame
	seen := map[uint32]bool{}
	for at := order.Uint32(data[4:]); at != 0 && !seen[at]; {
		if len(seen) >= maxFrames {
			return ErrUnsupported // rather than a part of it
		}
		seen[at] = true
		tags, next, ok := readIFD(data, order, at)
		if !ok {
			break
		}
		if tags[254]&1 == 0 { // not a thumbnail
			f := frame{at, 1}
			if o := tags[274]; o >= 1 && o <= 8 {
				f.orientation = int(o)
			}
			frames = append(frames, f)
		}
		at = next
	}
	if len(frames) == 0 {
		return ErrBroken
	}
	total := 0
	for i, f := range frames {
		order.PutUint32(data[4:], f.at)
		c, err := tiff.DecodeConfig(bytes.NewReader(data))
		if err != nil {
			return fmt.Errorf("page %d: %w", i+1, tiffError(err))
		}
		if tooLarge(c) {
			return ErrUnsupported
		}
		n := c.Width * c.Height
		if c.ColorModel != color.GrayModel {
			n *= 4
		}
		if total += n; total > maxPixels {
			return ErrUnsupported
		}
	}
	for i, f := range frames {
		if err := ctx.Err(); err != nil {
			return err
		}
		order.PutUint32(data[4:], f.at)
		p, err := decodeTIFF(data)
		if err != nil {
			return fmt.Errorf("page %d: %w", i+1, err)
		}
		p.orientation = f.orientation
		if err := add(p); err != nil {
			return err
		}
	}
	return nil
}

// decodeTIFF decodes a page whose size is known to be fine.
func decodeTIFF(data []byte) (picture, error) {
	img, err := tiff.Decode(bytes.NewReader(data))
	if err != nil {
		return picture{}, tiffError(err)
	}
	return encode(img)
}

func tiffError(err error) error {
	var unsupported tiff.UnsupportedError
	if errors.As(err, &unsupported) {
		return ErrUnsupported
	}
	return ErrBroken
}

func byteOrder(b []byte) binary.ByteOrder {
	switch {
	case bytes.HasPrefix(b, []byte("II*\x00")):
		return binary.LittleEndian
	case bytes.HasPrefix(b, []byte("MM\x00*")):
		return binary.BigEndian
	}
	return nil
}

// readIFD reads the small numbers of a TIFF directory.
func readIFD(b []byte, order binary.ByteOrder, at uint32) (tags map[uint16]uint32, next uint32, ok bool) {
	start := int64(at)
	if start+2 > int64(len(b)) {
		return nil, 0, false
	}
	n := int64(order.Uint16(b[start:]))
	if start+2+12*n > int64(len(b)) {
		return nil, 0, false
	}
	tags = map[uint16]uint32{}
	for i := range n {
		e := b[start+2+12*i:]
		switch order.Uint16(e[2:]) {
		case 3:
			tags[order.Uint16(e)] = uint32(order.Uint16(e[8:]))
		case 4:
			tags[order.Uint16(e)] = order.Uint32(e[8:])
		}
	}
	if end := start + 2 + 12*n; end+4 <= int64(len(b)) {
		next = order.Uint32(b[end:])
	}
	return tags, next, true
}

func exifOrientation(exif []byte) int {
	order := byteOrder(exif)
	if order == nil || len(exif) < 8 {
		return 1
	}
	if tags, _, ok := readIFD(exif, order, order.Uint32(exif[4:])); ok && tags[274] >= 1 && tags[274] <= 8 {
		return int(tags[274])
	}
	return 1
}

func webpOrientation(b []byte) int {
	for i := 12; i+8 <= len(b); {
		n := int(binary.LittleEndian.Uint32(b[i+4:]))
		if n < 0 || n > len(b)-i-8 {
			break
		}
		if string(b[i:i+4]) == "EXIF" {
			return exifOrientation(bytes.TrimPrefix(b[i+8:i+8+n], []byte("Exif\x00\x00")))
		}
		i += 8 + n + n&1
	}
	return 1
}

// encode compresses a decoded image: without loss if it is grey, as scans and
// letters are, else as JPEG.
func encode(img image.Image) (picture, error) {
	b := img.Bounds()
	p := picture{width: b.Dx(), height: b.Dy(), orientation: 1}
	gray, ok := img.(*image.Gray)
	if !ok {
		rgba := opaque(img)
		if rgba == nil {
			rgba = image.NewRGBA(image.Rect(0, 0, p.width, p.height))
			draw.Draw(rgba, rgba.Bounds(), image.White, image.Point{}, draw.Src)
			draw.Draw(rgba, rgba.Bounds(), img, b.Min, draw.Over)
		}
		if gray = grayOnly(rgba); gray == nil {
			var out bytes.Buffer
			if err := jpeg.Encode(&out, rgba, &jpeg.Options{Quality: jpegQuality}); err != nil {
				return p, ErrUnsupported // larger than 65535 pixels
			}
			p.data, p.filter, p.space = out.Bytes(), "DCTDecode", "DeviceRGB"
			return p, nil
		}
	}
	var out bytes.Buffer
	z := zlib.NewWriter(&out)
	for y := range p.height {
		row := gray.Pix[y*gray.Stride:]
		if _, err := z.Write(row[:p.width]); err != nil {
			return p, err
		}
	}
	if err := z.Close(); err != nil {
		return p, err
	}
	p.data, p.filter, p.space = out.Bytes(), "FlateDecode", "DeviceGray"
	return p, nil
}

// opaque returns the picture without a copy if nothing shines through and its
// pixels are as they have to be.
func opaque(img image.Image) *image.RGBA {
	var out *image.RGBA
	switch i := img.(type) {
	case *image.RGBA:
		out = i
	case *image.NRGBA:
		out = &image.RGBA{Pix: i.Pix, Stride: i.Stride, Rect: i.Rect}
	default:
		return nil
	}
	if out.Rect.Min != (image.Point{}) || out.Stride != 4*out.Rect.Dx() || !out.Opaque() {
		return nil
	}
	return out
}

func grayOnly(img *image.RGBA) *image.Gray {
	for i := 0; i < len(img.Pix); i += 4 {
		if img.Pix[i] != img.Pix[i+1] || img.Pix[i] != img.Pix[i+2] {
			return nil
		}
	}
	g := image.NewGray(img.Rect)
	for i := range g.Pix {
		g.Pix[i] = img.Pix[4*i]
	}
	return g
}

// readJPEG reads the headers and leaves the picture alone: that costs neither
// memory nor quality.
func readJPEG(b []byte) (picture, error) {
	p := picture{filter: "DCTDecode", orientation: 1}
	adobe, scan := false, false
	i := 2
	for i+2 <= len(b) {
		if b[i] != 0xFF {
			if !scan {
				return p, ErrBroken
			}
			i++ // damaged data
			continue
		}
		marker := b[i+1]
		if marker == 0xFF { // filler
			i++
			continue
		}
		if marker == 0xD9 {
			i += 2
			break
		}
		if marker == 0 || marker == 1 || marker >= 0xD0 && marker <= 0xD8 {
			i += 2
			continue
		}
		if i+4 > len(b) {
			break
		}
		n := int(binary.BigEndian.Uint16(b[i+2:]))
		if n < 2 || i+2+n > len(b) {
			break
		}
		seg := b[i+4 : i+2+n]
		switch {
		case marker >= 0xC0 && marker <= 0xCF && marker != 0xC4 && marker != 0xC8 && marker != 0xCC:
			if marker > 0xC2 || len(seg) < 6 || seg[0] != 8 { // lossless or arithmetic
				return p, ErrUnsupported
			}
			p.height, p.width = int(binary.BigEndian.Uint16(seg[1:])), int(binary.BigEndian.Uint16(seg[3:]))
			switch seg[5] {
			case 1:
				p.space = "DeviceGray"
			case 3:
				p.space = "DeviceRGB"
			case 4:
				p.space = "DeviceCMYK"
			default:
				return p, ErrUnsupported
			}
		case marker == 0xE1 && bytes.HasPrefix(seg, []byte("Exif\x00\x00")):
			p.orientation = exifOrientation(seg[6:])
		case marker == 0xEE && bytes.HasPrefix(seg, []byte("Adobe")):
			adobe = true
		}
		i += 2 + n
		if marker == 0xDA {
			scan = true
			for i+1 < len(b) && (b[i] != 0xFF || b[i+1] == 0 || b[i+1] >= 0xD0 && b[i+1] <= 0xD7) {
				i++
			}
		}
	}
	if !scan || p.width == 0 || p.height == 0 {
		return p, ErrBroken
	}
	if p.width > maxPhoto/p.height {
		return p, ErrUnsupported
	}
	if adobe && p.space == "DeviceCMYK" { // Photoshop writes these inverted
		p.decode = " /Decode [1 0 1 0 1 0 1 0]"
	}
	// Phones append videos and previews.
	p.data = b[:min(i, len(b))]
	return p, nil
}

// size returns the page for a picture: A4 at most, less for small ones.
func (p picture) size() (w, h float64) {
	w, h = float64(p.width), float64(p.height)
	if p.orientation >= 5 {
		w, h = h, w
	}
	scale := math.Min(pageLong/math.Max(w, h), screenScale)
	return math.Max(w*scale, 1), math.Max(h*scale, 1)
}

// writer writes a PDF of pictures, each one at once.
type writer struct {
	w       io.Writer
	n       int64
	err     error
	offsets map[int]int64 // of the objects
	pages   int
}

func newWriter(w io.Writer) *writer {
	out := &writer{w: w, offsets: map[int]int64{}}
	out.write([]byte("%PDF-1.4\n%\xE2\xE3\xCF\xD3\n"))
	out.object(1, "<< /Type /Catalog /Pages 2 0 R >>", nil)
	return out
}

func (o *writer) write(b []byte) {
	if o.err != nil {
		return
	}
	if o.n+int64(len(b)) > maxImagePDF {
		o.err = ErrUnsupported
		return
	}
	n, err := o.w.Write(b)
	o.n += int64(n)
	if err != nil {
		o.err = fmt.Errorf("pdf: %w", err)
	}
}

func (o *writer) object(number int, head string, stream []byte) {
	o.offsets[number] = o.n
	o.write(fmt.Appendf(nil, "%d 0 obj\n%s\n", number, head))
	if stream != nil {
		o.write([]byte("stream\n"))
		o.write(stream)
		o.write([]byte("\nendstream\n"))
	}
	o.write([]byte("endobj\n"))
}

// add writes a page.
func (o *writer) add(p picture) error {
	first := 3 + 3*o.pages
	o.pages++
	w, h := p.size()
	m := matrices[p.orientation]
	o.object(first, fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 %.2f %.2f] /Resources << /XObject << /I %d 0 R >> >> /Contents %d 0 R >>",
		w, h, first+1, first+2), nil)
	o.object(first+1, fmt.Sprintf("<< /Type /XObject /Subtype /Image /Width %d /Height %d /ColorSpace /%s%s /BitsPerComponent 8 /Filter /%s /Length %d >>",
		p.width, p.height, p.space, p.decode, p.filter, len(p.data)), p.data)
	content := fmt.Sprintf("q %.2f %.2f %.2f %.2f %.2f %.2f cm /I Do Q", m[0]*w, m[1]*h, m[2]*w, m[3]*h, m[4]*w, m[5]*h)
	o.object(first+2, fmt.Sprintf("<< /Length %d >>", len(content)), []byte(content))
	return o.err
}

func (o *writer) close() error {
	var kids strings.Builder
	for i := range o.pages {
		fmt.Fprintf(&kids, " %d 0 R", 3+3*i)
	}
	o.object(2, fmt.Sprintf("<< /Type /Pages /Count %d /Kids [%s ] >>", o.pages, kids.String()), nil)
	start := o.n
	table := fmt.Appendf(nil, "xref\n0 %d\n0000000000 65535 f \n", len(o.offsets)+1)
	for i := range len(o.offsets) {
		table = fmt.Appendf(table, "%010d 00000 n \n", o.offsets[i+1])
	}
	o.write(fmt.Appendf(table, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(o.offsets)+1, start))
	return o.err
}
