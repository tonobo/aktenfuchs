package backup

import (
	"bytes"
	"compress/gzip"
	"io"
	"os"

	"aktenfuchs/internal/backup/format"
	"aktenfuchs/internal/backup/keys"
)

// spool holds encrypted objects in a temporary file until they are sent. Nothing
// in it can be read without a recovery key.
type spool struct {
	f     *os.File
	to    keys.Public
	size  int64
	items []spooled
}

type spooled struct {
	at   int64
	blob format.Blob
	file string
}

func newSpool(dir string, to keys.Public) (*spool, error) {
	f, err := os.CreateTemp(dir, "aktenfuchs-backup-*")
	if err != nil {
		return nil, err
	}
	// Without a name nothing is left behind, however the process ends. Where
	// open files cannot be removed, close does it.
	_ = os.Remove(f.Name())
	return &spool{f: f, to: to}, nil
}

func (s *spool) close() {
	_ = s.f.Close()
	_ = os.Remove(s.f.Name())
}

// add encrypts what r has. file is the checksum a stored file should have.
func (s *spool) add(r io.Reader, file string) (format.Blob, error) {
	e, err := format.Encrypt(s.to, r)
	if err != nil {
		return format.Blob{}, err
	}
	at := s.size
	n, err := io.Copy(s.f, e)
	s.size += n
	if err != nil {
		return format.Blob{}, err
	}
	b := e.Blob(format.NewObjectName())
	s.items = append(s.items, spooled{at, b, file})
	return b, nil
}

// addText compresses and encrypts.
func (s *spool) addText(plain []byte) (format.Blob, error) {
	var z bytes.Buffer
	w := gzip.NewWriter(&z)
	if _, err := w.Write(plain); err != nil {
		return format.Blob{}, err
	}
	if err := w.Close(); err != nil {
		return format.Blob{}, err
	}
	b, err := s.add(&z, "")
	if err != nil {
		return b, err
	}
	b.GZip, b.PlainSize, b.PlainSHA256 = true, int64(len(plain)), format.Checksum(plain)
	s.items[len(s.items)-1].blob = b
	return b, nil
}

func (s *spool) open(i spooled) io.Reader { return io.NewSectionReader(s.f, i.at, i.blob.Size) }
