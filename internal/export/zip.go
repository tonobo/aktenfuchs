package export

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"context"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
	"path"
	"time"
)

const (
	// zipOverhead is the most that a ZIP file needs for one entry besides its
	// content and twice its name: both headers with ZIP64 and time.
	zipOverhead = 160

	// zipInMemory is the largest file that is compressed. Larger ones are stored
	// and read twice, because their checksum comes first.
	zipInMemory = 16 << 20
)

// packed formats do not get smaller. Phones and Windows open what is only stored
// faster, too.
var packed = map[string]bool{".pdf": true, ".jpg": true, ".jpeg": true, ".png": true, ".webp": true, ".gif": true, ".heic": true, ".avif": true,
	".zip": true, ".gz": true, ".7z": true, ".docx": true, ".xlsx": true, ".pptx": true, ".odt": true, ".ods": true, ".odp": true, ".epub": true, ".mp3": true, ".mp4": true}

// writeZIP writes the entries in one go. Each header has the size and the
// checksum: some programs cannot read stored files that announce them only
// afterwards, as zip.Writer does by itself.
func writeZIP(ctx context.Context, entries []entry, w io.Writer) error {
	z := zip.NewWriter(w)
	deflate, err := flate.NewWriter(nil, flate.DefaultCompression)
	if err != nil {
		return err
	}
	var plain, small bytes.Buffer
	for _, e := range entries {
		h := zipHeader(e)
		if e.size > zipInMemory {
			if err := zipLarge(ctx, z, h, e); err != nil {
				return err
			}
			continue
		}
		plain.Reset()
		if err := e.copy(ctx, &plain); err != nil {
			return err
		}
		content := plain.Bytes()
		if int64(len(content)) != e.size {
			return errChanged
		}
		h.CRC32 = crc32.ChecksumIEEE(content)
		if !packed[path.Ext(e.path)] {
			small.Reset()
			deflate.Reset(&small)
			if _, err := deflate.Write(content); err != nil {
				return err
			}
			if err := deflate.Close(); err != nil {
				return err
			}
			if small.Len() < len(content) {
				h.Method, content = zip.Deflate, small.Bytes()
			}
		}
		h.CompressedSize64 = uint64(len(content))
		out, err := z.CreateRaw(h)
		if err != nil {
			return err
		}
		if _, err := out.Write(content); err != nil {
			return err
		}
	}
	return z.Close()
}

var errChanged = errors.New("export: a file has changed while it was written")

func zipLarge(ctx context.Context, z *zip.Writer, h *zip.FileHeader, e entry) error {
	sum := crc32.NewIEEE()
	if err := e.copy(ctx, sum); err != nil {
		return err
	}
	h.CRC32, h.CompressedSize64 = sum.Sum32(), h.UncompressedSize64
	out, err := z.CreateRaw(h)
	if err != nil {
		return err
	}
	sum.Reset()
	c := &counter{}
	if err := e.copy(ctx, io.MultiWriter(out, sum, c)); err != nil {
		return err
	}
	if sum.Sum32() != h.CRC32 || c.n != e.size {
		return errChanged
	}
	return nil
}

// zipHeader has the time twice: in the old format without a zone, which can only
// count from 1980 on, and in seconds since 1970, which most programs prefer.
func zipHeader(e entry) *zip.FileHeader {
	h := &zip.FileHeader{Name: e.path, ReaderVersion: 20, UncompressedSize64: uint64(e.size)}
	h.Flags |= 0x800 // UTF-8
	h.SetMode(0o600)
	h.CreatorVersion |= 20
	at := e.at.UTC()
	if at.Year() < 1980 {
		at = time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC)
	}
	if at.Year() > 2037 {
		at = time.Date(2037, 12, 31, 0, 0, 0, 0, time.UTC)
	}
	h.ModifiedDate = uint16(at.Day() + int(at.Month())<<5 + (at.Year()-1980)<<9) //nolint:staticcheck // CreateRaw does not derive it from Modified
	h.ModifiedTime = uint16(at.Second()/2 + at.Minute()<<5 + at.Hour()<<11)      //nolint:staticcheck // the same
	h.Extra = binary.LittleEndian.AppendUint32([]byte{'U', 'T', 5, 0, 1}, uint32(at.Unix()))
	return h
}
