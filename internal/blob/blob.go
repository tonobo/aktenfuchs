// Package blob stores files in Postgres: content-addressed per tenant, in
// chunks of 1 MiB, readable from any offset.
package blob

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/db"
	"aktenfuchs/internal/model"
)

const (
	// ChunkSize is the size of every chunk but the last.
	ChunkSize = 1 << 20

	inMemory = 4 << 20 // larger input is spooled to a temporary file
)

// ErrNotFound means that the file does not exist or that the actor may not
// read it.
var ErrNotFound = errors.New("blob: not found")

// Ref identifies a stored file.
type Ref struct {
	SHA256  string // lower-case hex
	Size    int64
	Existed bool // this tenant already had the same content
	// Repaired is set if Existed is, but the stored content was damaged.
	Repaired bool
}

// Store keeps files.
type Store interface {
	// Put stores the content for the tenant in tx. The same content is stored
	// once per tenant. If what is stored under its hash is damaged, Put replaces
	// it, so storing an intact copy repairs a file.
	Put(ctx context.Context, tx pgx.Tx, tenant model.ID, r io.Reader) (Ref, error)
	// Open returns the file for reading with the rights of the actor in ctx.
	// Every Read runs its own short transaction. The result also has Size() int64.
	Open(ctx context.Context, tenant model.ID, sha string) (io.ReadSeekCloser, error)
}

// Postgres is the Store in the database.
type Postgres struct {
	db      *db.DB
	tempDir string
}

// New returns the store. tempDir holds large uploads while they are hashed.
func New(d *db.DB, tempDir string) *Postgres { return &Postgres{db: d, tempDir: tempDir} }

// Put implements Store.
func (p *Postgres) Put(ctx context.Context, tx pgx.Tx, tenant model.ID, r io.Reader) (ref Ref, err error) {
	h := sha256.New()
	body, size, cleanup, err := p.spool(io.TeeReader(r, h))
	if err != nil {
		return ref, fmt.Errorf("blob: read input: %w", err)
	}
	defer cleanup()
	ref = Ref{SHA256: hex.EncodeToString(h.Sum(nil)), Size: size}

	// touched_at keeps the orphan sweep away until the caller has linked the file.
	var inserted bool
	var stored int64
	err = tx.QueryRow(ctx, `insert into blobs (tenant_id, sha256, size) values ($1, $2, $3)
		on conflict (tenant_id, sha256) do update set touched_at = now() returning (xmax = 0), size`, tenant, ref.SHA256, size).Scan(&inserted, &stored)
	if err != nil {
		return ref, fmt.Errorf("blob: %w", err)
	}
	if !inserted {
		ref.Existed = true
		ok, err := p.same(ctx, tx, tenant, ref.SHA256, body)
		if err != nil {
			return ref, fmt.Errorf("blob: compare: %w", err)
		}
		if ok && stored == size {
			return ref, nil
		}
		if _, err := tx.Exec(ctx, `select app_clear_blob($1, $2, $3)`, tenant, ref.SHA256, size); err != nil {
			return ref, fmt.Errorf("blob: repair: %w", err)
		}
		ref.Repaired = true
	}
	if _, err := body.Seek(0, io.SeekStart); err != nil {
		return ref, fmt.Errorf("blob: read input: %w", err)
	}
	return ref, eachChunk(body, func(idx int, data []byte) error {
		// DescribeExec sends the bytes in binary form; the default mode
		// would double them as hex text. It is safe within a transaction.
		if _, err := tx.Exec(ctx, `insert into blob_chunks (tenant_id, sha256, idx, data) values ($1, $2, $3, $4)`,
			pgx.QueryExecModeDescribeExec, tenant, ref.SHA256, idx, data); err != nil {
			return fmt.Errorf("blob: chunk %d: %w", idx, err)
		}
		return nil
	})
}

// same reports whether the stored chunks have the content of body. The
// database hashes them itself, so nothing is transferred.
func (p *Postgres) same(ctx context.Context, tx pgx.Tx, tenant model.ID, sha string, body io.Reader) (bool, error) {
	rows, err := tx.Query(ctx, `select idx, encode(sha256(data), 'hex') from blob_chunks where tenant_id = $1 and sha256 = $2 order by idx`, tenant, sha)
	if err != nil {
		return false, err
	}
	var stored []string
	var idx int
	var sum string
	whole := true
	if _, err := pgx.ForEachRow(rows, []any{&idx, &sum}, func() error {
		whole = whole && idx == len(stored)
		stored = append(stored, sum)
		return nil
	}); err != nil {
		return false, err
	}
	n := 0
	err = eachChunk(body, func(idx int, data []byte) error {
		want := sha256.Sum256(data)
		whole = whole && idx < len(stored) && stored[idx] == hex.EncodeToString(want[:])
		n++
		return nil
	})
	return whole && n == len(stored), err
}

func eachChunk(body io.Reader, fn func(idx int, data []byte) error) error {
	buf := make([]byte, ChunkSize)
	for idx := 0; ; idx++ {
		n, err := io.ReadFull(body, buf)
		if n > 0 {
			if err := fn(idx, buf[:n]); err != nil {
				return err
			}
		}
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("blob: read input: %w", err)
		}
	}
}

// spool reads r to the end, so that the hash is known before the first insert.
func (p *Postgres) spool(r io.Reader) (body io.ReadSeeker, size int64, cleanup func(), err error) {
	head := make([]byte, inMemory)
	n, err := io.ReadFull(r, head)
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return newBytesReader(head[:n]), int64(n), func() {}, nil
	}
	if err != nil {
		return nil, 0, nil, err
	}
	f, err := os.CreateTemp(p.tempDir, "aktenfuchs-upload-*")
	if err != nil {
		return nil, 0, nil, err
	}
	cleanup = func() { _ = f.Close(); _ = os.Remove(f.Name()) }
	if _, err = f.Write(head); err == nil {
		size, err = io.Copy(f, r)
	}
	if err == nil {
		_, err = f.Seek(0, io.SeekStart)
	}
	if err != nil {
		cleanup()
		return nil, 0, nil, err
	}
	return f, size + int64(n), cleanup, nil
}

// Open implements Store.
func (p *Postgres) Open(ctx context.Context, tenant model.ID, sha string) (io.ReadSeekCloser, error) {
	f := &File{ctx: ctx, db: p.db, tenant: tenant, sha: sha, cached: -1}
	err := p.db.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select size from blobs where tenant_id = $1 and sha256 = $2`, tenant, sha).Scan(&f.size)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("blob: open: %w", err)
	}
	return f, nil
}

// ReadAll opens a file and returns its content if it is at most limit bytes.
func ReadAll(ctx context.Context, s Store, tenant model.ID, sha string, limit int64) ([]byte, error) {
	f, err := s.Open(ctx, tenant, sha)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("blob: larger than %d bytes", limit)
	}
	return b, nil
}
