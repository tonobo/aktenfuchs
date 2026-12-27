package ingest

import (
	"bytes"
	"errors"
	"io"
	"os"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding/charmap"

	"aktenfuchs/internal/ingest/clean"
)

const (
	spoolMemory = 4 << 20 // larger files wait on disk
	maxName     = 200     // characters of a file name
)

var errTooLarge = errors.New("ingest: the file is too large")

// spooled is a file that was read completely, in memory or on disk.
type spooled struct {
	io.ReaderAt
	size int64
	file *os.File
}

// spool reads r to its end. More than limit bytes give errTooLarge.
func spool(tempDir string, r io.Reader, limit int64) (*spooled, error) {
	return spoolWith(tempDir, r, limit, spoolMemory)
}

// spoolWith is spool with another size from which on the file waits on disk.
func spoolWith(tempDir string, r io.Reader, limit, memory int64) (*spooled, error) {
	r = io.LimitReader(r, limit+1)
	var head bytes.Buffer
	n, err := io.CopyN(&head, r, memory)
	if errors.Is(err, io.EOF) {
		if n > limit {
			return nil, errTooLarge
		}
		return inMemory(head.Bytes()), nil
	}
	if err != nil {
		return nil, err
	}
	f, err := tempFile(tempDir)
	if err != nil {
		return nil, err
	}
	s := &spooled{ReaderAt: f, file: f}
	s.size, err = io.Copy(f, io.MultiReader(&head, r))
	if err == nil && s.size > limit {
		err = errTooLarge
	}
	if err != nil {
		s.close()
		return nil, err
	}
	return s, nil
}

// tempFile makes a file without a name: it is gone as soon as it is closed, also
// when the process is killed.
func tempFile(dir string) (*os.File, error) {
	f, err := os.CreateTemp(dir, "aktenfuchs-ingest-*")
	if err != nil {
		return nil, err
	}
	if err := os.Remove(f.Name()); err != nil {
		return nil, errors.Join(err, f.Close())
	}
	return f, nil
}

// produce makes a file on disk of what fn writes.
func produce(tempDir string, fn func(w io.Writer) error) (*spooled, error) {
	f, err := tempFile(tempDir)
	if err != nil {
		return nil, err
	}
	s := &spooled{ReaderAt: f, file: f}
	if err = fn(f); err == nil {
		s.size, err = f.Seek(0, io.SeekEnd)
	}
	if err != nil {
		s.close()
		return nil, err
	}
	return s, nil
}

func inMemory(b []byte) *spooled { return &spooled{ReaderAt: bytes.NewReader(b), size: int64(len(b))} }

func (s *spooled) close() {
	if s != nil && s.file != nil {
		_ = s.file.Close()
	}
}

func (s *spooled) reader() io.Reader { return io.NewSectionReader(s, 0, s.size) }

func (s *spooled) bytes() ([]byte, error) {
	b := make([]byte, s.size)
	_, err := io.ReadFull(s.reader(), b)
	return b, err
}

func (s *spooled) head(n int64) []byte {
	b := make([]byte, min(n, s.size))
	k, _ := s.ReadAt(b, 0)
	return b[:k]
}

func cleanText(s string) string { return clean.Text(s) }

func oneLine(s string, n int) string { return clean.Line(s, n) }

// legacy reads text of unknown encoding: UTF-8, else Windows-1252.
func legacy(s string) string {
	if utf8.ValidString(s) {
		return s
	}
	out, err := charmap.Windows1252.NewDecoder().String(s)
	if err != nil {
		return strings.ToValidUTF8(s, "\uFFFD")
	}
	return out
}

// fileName makes a harmless file name out of whatever a sender chose.
func fileName(s string) string {
	s = strings.ReplaceAll(legacy(s), `\`, "/")
	s = oneLine(s[strings.LastIndex(s, "/")+1:], 10*maxName)
	s = strings.Trim(s, " .")
	r := []rune(s)
	if len(r) > maxName { // the end has the extension
		s = strings.TrimSpace(string(r[:maxName-20])) + "…" + string(r[len(r)-19:])
	}
	return s
}
