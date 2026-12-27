package backup

import (
	"bytes"
	"hash/fnv"
)

const (
	minPart = 1 << 20
	avgPart = 4 << 20
	maxPart = 16 << 20
)

// splitter cuts rows of text into parts. Where it cuts depends only on the rows
// around it, so a change in a table changes one or two parts and the others
// are the same as in the last snapshot.
type splitter struct {
	header  []byte // in front of every part
	csv     bool   // line breaks within quotes do not end a row
	emit    func(plain []byte) error
	buf     bytes.Buffer
	row     int // where the current row starts in buf
	quoted  bool
	rows    int64
	written int64
}

func (s *splitter) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		if s.buf.Len() == 0 {
			s.buf.Write(s.header)
			s.row = s.buf.Len()
		}
		end := bytes.IndexByte(p, '\n') + 1
		piece := p
		if end > 0 {
			piece = p[:end]
		}
		if s.csv && bytes.Count(piece, []byte{'"'})%2 == 1 {
			s.quoted = !s.quoted
		}
		s.buf.Write(piece)
		p = p[len(piece):]
		if end == 0 || s.quoted {
			continue
		}
		s.rows++
		row := s.buf.Bytes()[s.row:]
		s.row = s.buf.Len()
		h := fnv.New64a()
		_, _ = h.Write(row)
		if size := s.buf.Len(); size >= maxPart || size >= minPart && h.Sum64()%avgPart < uint64(len(row)) {
			if err := s.flush(); err != nil {
				return 0, err
			}
		}
	}
	return n, nil
}

// flush ends a part. Call it at the end; it does nothing without rows.
func (s *splitter) flush() error {
	if s.buf.Len() == 0 {
		return nil
	}
	s.written += int64(s.buf.Len())
	err := s.emit(s.buf.Bytes())
	s.buf.Reset()
	return err
}
