package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"hash"
	"io"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/model"
)

// errCut means that a file was deleted while it was read.
var errCut = errors.New("the file was deleted while it was read")

const chunkSQL = `select data from blob_chunks where tenant_id = $1 and sha256 = $2 and idx = $3`

// stored reads a file chunk by chunk. Without tx every chunk has a transaction
// of its own, so a slow upload holds nothing back in the database.
type stored struct {
	ctx    context.Context
	s      *service
	tx     pgx.Tx
	tenant model.ID
	sha    string
	whole  hash.Hash // if set, the end is an error unless all of the file came
	idx    int
	data   []byte
}

func (f *stored) Read(p []byte) (int, error) {
	if len(f.data) == 0 {
		read := func(ctx context.Context, tx pgx.Tx) error {
			// DescribeExec returns the bytes in binary form instead of as hex text.
			return tx.QueryRow(ctx, chunkSQL, pgx.QueryExecModeDescribeExec, f.tenant, f.sha, f.idx).Scan(&f.data)
		}
		var err error
		if f.tx != nil {
			err = read(f.ctx, f.tx)
		} else {
			err = f.s.system(f.ctx, read)
		}
		if errors.Is(err, pgx.ErrNoRows) {
			if f.whole != nil && hex.EncodeToString(f.whole.Sum(nil)) != f.sha {
				return 0, errCut
			}
			return 0, io.EOF
		}
		if err != nil {
			return 0, err
		}
		if f.whole != nil {
			f.whole.Write(f.data)
			if err := f.s.step("chunk"); err != nil {
				return 0, err
			}
		}
		f.idx++
	}
	n := copy(p, f.data)
	f.data = f.data[n:]
	return n, nil
}

// soundCopy returns a tenant whose copy of a file has the right content. The
// same file is stored once for each tenant, so one may be damaged and another
// not. Without a sound copy it returns the first one and false.
func (s *service) soundCopy(ctx context.Context, tx pgx.Tx, sha string, tenants []model.ID) (model.ID, bool, error) {
	for _, t := range tenants {
		h := sha256.New()
		if _, err := io.Copy(h, &stored{ctx: ctx, s: s, tx: tx, tenant: t, sha: sha}); err != nil {
			return "", false, err
		}
		if hex.EncodeToString(h.Sum(nil)) == sha {
			return t, true, nil
		}
	}
	return tenants[0], false, nil
}
