package export

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"time"

	"aktenfuchs/internal/blob"
	"aktenfuchs/internal/model"
)

// entry is a file of a volume. Size and checksum are known before it is read,
// because an ISO image starts with the list of all sizes.
type entry struct {
	path   string
	size   int64
	sha256 string
	at     time.Time
	open   func(ctx context.Context) (io.ReadCloser, error)
}

// spool keeps everything that is generated in one temporary file, so that it
// neither changes between planning and writing nor fills the memory.
type spool struct {
	f *os.File
	w *bufio.Writer
	n int64
}

type span struct {
	off, size int64
	sha256    string
}

func newSpool(dir string) (*spool, error) {
	f, err := os.CreateTemp(dir, "aktenfuchs-export-*")
	if err != nil {
		return nil, err
	}
	// Without a name nothing is left behind, however the process ends: this is
	// readable. Where open files cannot be removed, close does it.
	_ = os.Remove(f.Name())
	return &spool{f: f, w: bufio.NewWriterSize(f, 256<<10)}, nil
}

func (s *spool) close() {
	_ = s.f.Close()
	_ = os.Remove(s.f.Name())
}

func (s *spool) add(write func(w io.Writer) error) (span, error) {
	h := sha256.New()
	c := &counter{}
	if err := write(io.MultiWriter(s.w, h, c)); err != nil {
		return span{}, err
	}
	at := span{off: s.n, size: c.n, sha256: hex.EncodeToString(h.Sum(nil))}
	s.n += c.n
	return at, nil
}

func (s *spool) bytes(b []byte) (span, error) {
	return s.add(func(w io.Writer) error { _, err := w.Write(b); return err })
}

func (s *spool) reader(at span) (io.Reader, error) {
	if err := s.w.Flush(); err != nil {
		return nil, err
	}
	return io.NewSectionReader(s.f, at.off, at.size), nil
}

func (s *spool) entry(path string, at span, modified time.Time) entry {
	return entry{path: path, size: at.size, sha256: at.sha256, at: modified, open: func(context.Context) (io.ReadCloser, error) {
		r, err := s.reader(at)
		return io.NopCloser(r), err
	}}
}

type counter struct{ n int64 }

func (c *counter) Write(b []byte) (int, error) { c.n += int64(len(b)); return len(b), nil }

// blobEntry is a stored file. If it is damaged, the export goes on: a single
// broken file must not cost all others their backup. What is missing is filled
// with zeros, damaged is called, and the checksum in the export shows it too.
func blobEntry(store blob.Store, tenant model.ID, f File, path string, at time.Time, damaged func(path string)) entry {
	return entry{path: path, size: f.Size, sha256: f.SHA256, at: at, open: func(ctx context.Context) (io.ReadCloser, error) {
		r, err := store.Open(ctx, tenant, f.SHA256)
		if errors.Is(err, blob.ErrNotFound) {
			r, err = nopSeeker{bytes.NewReader(nil)}, nil
		}
		if err != nil {
			return nil, err
		}
		return &steady{r: r, left: f.Size, hash: sha256.New(), want: f.SHA256, damaged: func() { damaged(path) }}, nil
	}}
}

type nopSeeker struct{ io.ReadSeeker }

func (nopSeeker) Close() error { return nil }

// steady gives exactly the announced number of bytes.
type steady struct {
	r       io.ReadCloser
	left    int64
	hash    hash.Hash
	want    string
	broken  bool
	done    bool
	damaged func()
}

func (s *steady) Read(p []byte) (int, error) {
	if s.left == 0 {
		if !s.done && (s.broken || hex.EncodeToString(s.hash.Sum(nil)) != s.want) {
			s.damaged()
		}
		s.done = true
		return 0, io.EOF
	}
	p = p[:min(int64(len(p)), s.left)]
	if s.broken {
		clear(p)
		s.left -= int64(len(p))
		return len(p), nil
	}
	n, err := s.r.Read(p)
	s.hash.Write(p[:n])
	s.left -= int64(n)
	switch {
	case err == nil:
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, blob.ErrNotFound):
		s.broken = s.left > 0
	default:
		return n, fmt.Errorf("read stored file: %w", err)
	}
	return n, nil
}

func (s *steady) Close() error { return s.r.Close() }
