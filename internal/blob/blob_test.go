package blob_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/blob"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
)

func content(n int) []byte {
	b := make([]byte, n)
	r := rand.NewChaCha8([32]byte{byte(n)})
	_, _ = r.Read(b)
	return b
}

func put(t *testing.T, e *dbtest.Env, s *blob.Postgres, tenant model.ID, b []byte) blob.Ref {
	t.Helper()
	var ref blob.Ref
	err := e.DB.Tx(e.AsTenant(tenant), func(ctx context.Context, tx pgx.Tx) (err error) {
		ref, err = s.Put(ctx, tx, tenant, bytes.NewReader(b))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return ref
}

func TestRoundTrip(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	s := blob.New(e.DB, t.TempDir())
	tenant := e.User("Anna").Tenant
	// Empty, small, exactly one chunk, and more than what is kept in memory.
	for _, n := range []int{0, 10, blob.ChunkSize, 5*blob.ChunkSize + 7} {
		want := content(n)
		ref := put(t, e, s, tenant, want)
		if ref.Size != int64(n) || ref.Existed {
			t.Errorf("%d bytes: ref %+v", n, ref)
		}
		got, err := blob.ReadAll(e.AsTenant(tenant), s, tenant, ref.SHA256, int64(n))
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("%d bytes: read %d, err %v", n, len(got), err)
		}
		if again := put(t, e, s, tenant, want); !again.Existed || again.SHA256 != ref.SHA256 {
			t.Errorf("%d bytes: second put %+v", n, again)
		}
	}
}

func TestRangesAcrossChunks(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	s := blob.New(e.DB, t.TempDir())
	tenant := e.User("Anna").Tenant
	want := content(2*blob.ChunkSize + 100)
	ref := put(t, e, s, tenant, want)

	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f, err := s.Open(e.AsTenant(tenant), tenant, ref.SHA256)
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = f.Close() }()
		http.ServeContent(w, r, "x.bin", time.Time{}, f)
	})
	for rng, span := range map[string][2]int{
		"bytes=1048570-1048585": {blob.ChunkSize - 6, blob.ChunkSize + 10},
		"bytes=1048576-2097152": {blob.ChunkSize, 2*blob.ChunkSize + 1},
		"bytes=-50":             {len(want) - 50, len(want)},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set("Range", rng)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusPartialContent || !bytes.Equal(w.Body.Bytes(), want[span[0]:span[1]]) {
			t.Errorf("%s: status %d, %d bytes", rng, w.Code, w.Body.Len())
		}
	}
}

func TestOnlyReadersOfTheDocumentReadTheFile(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	s := blob.New(e.DB, t.TempDir())
	anna, ben := e.User("Anna"), e.User("Ben")
	ref := put(t, e, s, anna.Tenant, content(2*blob.ChunkSize))
	doc := e.Document(anna.Tenant, "Brief")
	e.Exec(`insert into document_files (tenant_id, document_id, role, sha256, mime, size) values ($1, $2, 'original', $3, 'x', $4)`,
		anna.Tenant, doc, ref.SHA256, ref.Size)

	if _, err := s.Open(e.As(ben.ID), anna.Tenant, ref.SHA256); !errors.Is(err, blob.ErrNotFound) {
		t.Fatalf("before sharing: %v", err)
	}
	share := e.ShareDocument(anna.Tenant, doc, ben.Tenant, "read")
	f, err := s.Open(e.As(ben.ID), anna.Tenant, ref.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(f, make([]byte, blob.ChunkSize)); err != nil {
		t.Fatal(err)
	}
	// Revoking works in the middle of a download.
	e.Exec(`update shares set revoked_at = now() where id = $1`, share)
	if _, err := io.ReadAll(f); !errors.Is(err, blob.ErrNotFound) {
		t.Errorf("after revoking: %v", err)
	}
}

// Uploading an intact copy repairs a damaged file.
func TestPutRepairs(t *testing.T) {
	t.Parallel()
	e := dbtest.NewEnv(t)
	s := blob.New(e.DB, t.TempDir())
	anna := e.User("Anna").Tenant
	want := content(2*blob.ChunkSize + 9)
	for name, damage := range map[string]string{
		"changed":    `update blob_chunks set data = set_byte(data, 5, get_byte(data, 5) # 1) where sha256 = $1 and idx = 1`,
		"missing":    `delete from blob_chunks where sha256 = $1 and idx = 2`,
		"all gone":   `delete from blob_chunks where sha256 = $1`,
		"surplus":    `insert into blob_chunks (tenant_id, sha256, idx, data) select tenant_id, sha256, 3, data from blob_chunks where sha256 = $1 and idx = 2`,
		"wrong size": `update blobs set size = 3 where sha256 = $1`,
	} {
		ref := put(t, e, s, anna, want)
		if ref.Repaired {
			t.Errorf("%s: an intact file was repaired", name)
		}
		e.Exec(damage, ref.SHA256)
		e.Exec(`insert into blob_checks (tenant_id, sha256, ok) values ($1, $2, false)`, anna, ref.SHA256)
		if again := put(t, e, s, anna, want); !again.Existed || !again.Repaired {
			t.Errorf("%s: %+v", name, again)
		}
		got, err := blob.ReadAll(e.AsTenant(anna), s, anna, ref.SHA256, int64(len(want)))
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("%s: read %d bytes, err %v", name, len(got), err)
		}
		if n := dbtest.Get[int](e, `select count(*) from blob_checks where sha256 = $1`, ref.SHA256); n != 0 {
			t.Errorf("%s: still marked as damaged", name)
		}
	}
	// Nobody else may clear it.
	sha := put(t, e, s, anna, want).SHA256
	if err := e.DB.Tx(e.AsTenant(e.User("Berta").Tenant), func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `select app_clear_blob($1, $2, 1)`, anna, sha)
		return err
	}); err == nil {
		t.Error("another tenant cleared the file")
	}
}
