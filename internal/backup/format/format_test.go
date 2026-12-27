package format

import (
	"bytes"
	"crypto/ed25519"
	"encoding/hex"
	"errors"
	"io"
	"math/rand/v2"
	"os"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"aktenfuchs/internal/backup/keys"
)

func newPair(t *testing.T) (keys.Pair, ed25519.PrivateKey) {
	t.Helper()
	p, sign, err := keys.NewPair()
	if err != nil {
		t.Fatal(err)
	}
	return p, sign
}

func encrypt(t *testing.T, p keys.Pair, plain io.Reader) ([]byte, Blob) {
	t.Helper()
	e, err := Encrypt(p.Public, plain)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(e)
	if err != nil {
		t.Fatal(err)
	}
	return b, e.Blob("x")
}

func open(p keys.Pair, b Blob, object []byte) ([]byte, error) {
	r, err := Open(p, b, bytes.NewReader(object))
	if err != nil {
		return nil, err
	}
	return io.ReadAll(r)
}

func decrypt(p keys.Pair, object []byte) ([]byte, error) {
	r, err := Decrypt(p, bytes.NewReader(object))
	if err != nil {
		return nil, err
	}
	return io.ReadAll(r)
}

func random(n int) []byte {
	b := make([]byte, n)
	r := rand.NewChaCha8([32]byte{byte(n), byte(n >> 8)})
	_, _ = r.Read(b)
	return b
}

func TestSizes(t *testing.T) {
	t.Parallel()
	p, _ := newPair(t)
	for _, n := range []int{0, 1, 64 << 10, PieceSize - 1, PieceSize, PieceSize + 1, 2 * PieceSize, 3*PieceSize + 17} {
		plain := random(n)
		for _, in := range []io.Reader{bytes.NewReader(plain), iotest.HalfReader(bytes.NewReader(plain)), iotest.DataErrReader(bytes.NewReader(plain))} {
			object, blob := encrypt(t, p, in)
			if blob.Size != int64(len(object)) || blob.SHA256 != Checksum(object) || blob.PlainSize != int64(n) || blob.PlainSHA256 != Checksum(plain) {
				t.Fatalf("%d bytes: described wrongly: %+v", n, blob)
			}
			if got, err := open(p, blob, object); err != nil || !bytes.Equal(got, plain) {
				t.Fatalf("%d bytes do not come back: %v", n, err)
			}
		}
	}
}

// The encryption alone notices every change, also without the checksums of a
// manifest.
func TestEveryChangeIsNoticed(t *testing.T) {
	t.Parallel()
	p, _ := newPair(t)
	object, _ := encrypt(t, p, bytes.NewReader(random(2*PieceSize+100)))
	piece := func(i int) (from, to int) {
		start := len(object) - 100 - tagSize - 2*(PieceSize+tagSize)
		return start + i*(PieceSize+tagSize), min(start+(i+1)*(PieceSize+tagSize), len(object))
	}
	a0, a1 := piece(0)
	b0, b1 := piece(1)
	bad := map[string][]byte{
		"empty":            {},
		"only a header":    object[:headerSize],
		"without the end":  object[:b1],
		"a byte less":      object[:len(object)-1],
		"a byte more":      append(bytes.Clone(object), 0),
		"without a middle": append(bytes.Clone(object[:a1]), object[b1:]...),
		"pieces swapped":   bytes.Join([][]byte{object[:a0], object[b0:b1], object[a0:a1], object[b1:]}, nil),
	}
	for _, at := range []int{0, 4, 5, 7, 9, 11, 20, headerSize, headerSize + 1, headerSize + 2, 500, a0 - 1, a0, a1 - 1, b0 + 5, len(object) - 1} {
		c := bytes.Clone(object)
		c[at] ^= 1
		bad["byte "+hex.EncodeToString([]byte{byte(at >> 16), byte(at >> 8), byte(at)})] = c
	}
	for name, b := range bad {
		if _, err := decrypt(p, b); !errors.Is(err, ErrDamaged) && !errors.Is(err, ErrFormat) {
			t.Errorf("%s: %v", name, err)
		}
	}
	other, _ := newPair(t)
	if _, err := decrypt(other, object); !errors.Is(err, ErrDamaged) {
		t.Errorf("another key pair: %v", err)
	}
}

func TestSwappedObjectsAreNoticed(t *testing.T) {
	t.Parallel()
	p, _ := newPair(t)
	a, blobA := encrypt(t, p, strings.NewReader("Rechnung A"))
	b, blobB := encrypt(t, p, strings.NewReader("Rechnung B"))
	if _, err := open(p, blobA, a); err != nil {
		t.Fatal(err)
	}
	if _, err := open(p, blobA, b); !errors.Is(err, ErrDamaged) {
		t.Errorf("B instead of A: %v", err)
	}
	// The server itself can encrypt anything, but not under a known checksum.
	blobB.SHA256, blobB.Size = blobA.SHA256, blobA.Size
	if _, err := open(p, blobB, a); !errors.Is(err, ErrDamaged) {
		t.Errorf("wrong plain checksum: %v", err)
	}
}

func TestManifest(t *testing.T) {
	t.Parallel()
	p, sign := newPair(t)
	m := Manifest{ID: NewSnapshotID(time.Now()), Pair: p.ID(), CreatedAt: time.Now().UTC(), Kept: []Ref{{ID: "x"}}}
	b, err := Sign(m, sign)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := Verify(b, m.ID, p.Public); err != nil || got.Kept[0].ID != "x" {
		t.Fatalf("%v", err)
	}
	for i := range b {
		c := bytes.Clone(b)
		c[i] ^= 1
		if _, err := Verify(c, m.ID, p.Public); err == nil {
			t.Fatalf("byte %d of a manifest was changed and nobody noticed", i)
		}
	}
	if _, err := Verify(b, NewSnapshotID(time.Now()), p.Public); !errors.Is(err, ErrDamaged) {
		t.Errorf("a manifest under another name: %v", err)
	}
	other, _ := newPair(t)
	if _, err := Verify(b, m.ID, other.Public); !errors.Is(err, ErrDamaged) {
		t.Errorf("signed by somebody else: %v", err)
	}
}

// A backup of today must open with every later version of Go and of this
// package. The hybrid KEM was a draft when it was chosen; if this fails after an
// update, do not make a new sample: keep the old algorithm.
func TestOldBackupsStayReadable(t *testing.T) {
	t.Parallel()
	key, err := os.ReadFile("testdata/recovery.txt")
	if err != nil {
		t.Fatal(err)
	}
	r, err := keys.ParseRecovery(string(key))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("testdata/slot.json")
	if err != nil {
		t.Fatal(err)
	}
	slot, pub, err := keys.ParseSlot(raw)
	if err != nil {
		t.Fatal(err)
	}
	pair, err := pub.Open(r, slot.Sealed)
	if err != nil {
		t.Fatal(err)
	}
	object, err := os.ReadFile("testdata/object")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := decrypt(pair, object); err != nil || string(got) != "Dieser Text wurde 2026 gesichert.\n" {
		t.Errorf("%q, %v", got, err)
	}
}
