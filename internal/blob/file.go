package blob

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/db"
	"aktenfuchs/internal/model"
)

// File reads a stored file and keeps one chunk in memory. It is not safe for
// concurrent use.
type File struct {
	ctx    context.Context // of Open: reads belong to the same request
	db     *db.DB
	tenant model.ID
	sha    string
	size   int64
	pos    int64
	cached int64 // index of chunk, -1 for none
	chunk  []byte
	closed bool
}

func newBytesReader(b []byte) io.ReadSeeker { return bytes.NewReader(b) }

// Size returns the length in bytes.
func (f *File) Size() int64 { return f.size }

// Read implements io.Reader.
func (f *File) Read(p []byte) (int, error) {
	if f.closed {
		return 0, fs.ErrClosed
	}
	if f.pos >= f.size {
		return 0, io.EOF
	}
	if len(p) == 0 {
		return 0, nil
	}
	if idx := f.pos / ChunkSize; idx != f.cached {
		if err := f.load(idx); err != nil {
			return 0, err
		}
	}
	off := f.pos % ChunkSize
	if off >= int64(len(f.chunk)) {
		return 0, fmt.Errorf("blob: %s is damaged: %w", f.sha, io.ErrUnexpectedEOF)
	}
	n := copy(p, f.chunk[off:])
	f.pos += int64(n)
	return n, nil
}

func (f *File) load(idx int64) error {
	err := f.db.Tx(f.ctx, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select data from blob_chunks where tenant_id = $1 and sha256 = $2 and idx = $3`,
			pgx.QueryExecModeDescribeExec, f.tenant, f.sha, idx).Scan(&f.chunk)
	})
	if errors.Is(err, pgx.ErrNoRows) { // damaged, or access was revoked meanwhile
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("blob: read: %w", err)
	}
	f.cached = idx
	return nil
}

// Seek implements io.Seeker.
func (f *File) Seek(offset int64, whence int) (int64, error) {
	switch whence {
	case io.SeekCurrent:
		offset += f.pos
	case io.SeekEnd:
		offset += f.size
	}
	if offset < 0 {
		return 0, errors.New("blob: seek before start")
	}
	f.pos = offset
	return offset, nil
}

// Close implements io.Closer.
func (f *File) Close() error {
	f.closed, f.chunk = true, nil
	return nil
}
