// Package format is the file format of a backup: encrypted objects, signed
// manifests and the lists inside a snapshot. docs/backup.md describes it for
// people who have to read a backup without aktenfuchs. It needs neither files
// nor a database, so it also runs in a browser.
package format

import (
	"bufio"
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hpke"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"

	"aktenfuchs/internal/backup/keys"
)

// An object is
//
//	"AFBK" 1  the format
//	3 x 2     numbers of KEM, KDF and AEAD in HPKE, big endian
//	16        id of the key pair
//	2, n      length of the encapsulated key, and the key
//	...       pieces of 1 MiB, the last one shorter, each with a tag of 16
//
// The key of the object is the export of the HPKE context, whose info is the
// first 27 bytes. Pieces are sealed with AES-256-GCM. The nonce is the number of
// the piece in 11 bytes and a byte that is 1 for the last piece. So any piece
// can be read alone, and a missing end is noticed.
const (
	magic      = "AFBK\x01"
	headerSize = len(magic) + 6 + keys.PairIDSize
	// PieceSize is the length of every piece but the last, without its tag.
	PieceSize  = 1 << 20
	tagSize    = 16
	keyContext = "aktenfuchs-backup object key 1"
)

var (
	// ErrDamaged means that content is not what was stored: changed, cut off,
	// or encrypted for somebody else.
	ErrDamaged = errors.New("damaged or foreign data")
	// ErrFormat means that the data comes from a newer version.
	ErrFormat = errors.New("not a format this version of aktenfuchs can read")
)

// Encrypter is the encrypted form of a reader. After it has ended, Size, SHA256
// and the plain counterparts are known.
type Encrypter struct {
	plain     io.Reader
	aead      cipher.AEAD
	buf, next []byte // plain pieces: the last one is only known at the end
	out       bytes.Buffer
	n         uint64
	done      bool

	hash, plainHash hash.Hash
	size, plainSize int64
}

// Encrypt returns the object with the content of plain.
func Encrypt(to keys.Public, plain io.Reader) (*Encrypter, error) {
	head := header(to)
	enc, sender, err := hpke.NewSender(to.Key, keys.KDF(), keys.AEAD(), head)
	if err != nil {
		return nil, err
	}
	key, err := sender.Export(keyContext, 32)
	if err != nil {
		return nil, err
	}
	e := &Encrypter{plain: plain, hash: sha256.New(), plainHash: sha256.New()}
	if e.aead, err = gcm(key); err != nil {
		return nil, err
	}
	e.out.Write(head)
	e.out.Write(binary.BigEndian.AppendUint16(nil, uint16(len(enc))))
	e.out.Write(enc)
	return e, nil
}

func header(to keys.Public) []byte {
	b := []byte(magic)
	b = binary.BigEndian.AppendUint16(b, keys.KEM().ID())
	b = binary.BigEndian.AppendUint16(b, keys.KDF().ID())
	b = binary.BigEndian.AppendUint16(b, keys.AEAD().ID())
	id, _ := hex.DecodeString(to.ID())
	return append(b, id...)
}

func gcm(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func nonce(piece uint64, last bool) []byte {
	b := make([]byte, 12)
	binary.BigEndian.PutUint64(b[3:], piece)
	if last {
		b[11] = 1
	}
	return b
}

// Read implements io.Reader.
func (e *Encrypter) Read(p []byte) (int, error) {
	for e.out.Len() == 0 {
		if e.done {
			return 0, io.EOF
		}
		if err := e.piece(); err != nil {
			return 0, err
		}
	}
	n, _ := e.out.Read(p)
	e.hash.Write(p[:n])
	e.size += int64(n)
	return n, nil
}

func (e *Encrypter) piece() (err error) {
	if e.buf == nil {
		if e.buf, err = e.load(nil); err != nil {
			return err
		}
	}
	last := len(e.buf) < PieceSize
	if !last {
		if e.next, err = e.load(e.next); err != nil {
			return err
		}
		last = len(e.next) == 0
	}
	e.out.Reset()
	e.out.Write(e.aead.Seal(e.out.AvailableBuffer(), nonce(e.n, last), e.buf, nil))
	e.n++
	e.buf, e.next = e.next, e.buf
	e.done = last
	return nil
}

func (e *Encrypter) load(buf []byte) ([]byte, error) {
	if cap(buf) < PieceSize {
		buf = make([]byte, 0, 64<<10)
	}
	buf = buf[:0]
	for len(buf) < PieceSize { // grows, because most objects are small
		if len(buf) == cap(buf) {
			buf = append(make([]byte, 0, min(4*cap(buf), PieceSize)), buf...)
		}
		n, err := e.plain.Read(buf[len(buf):min(cap(buf), PieceSize)])
		buf = buf[:len(buf)+n]
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	e.plainHash.Write(buf)
	e.plainSize += int64(len(buf))
	return buf, nil
}

// Blob describes the object after everything was read.
func (e *Encrypter) Blob(name string) Blob {
	return Blob{Object: Object{Name: name, Size: e.size, SHA256: hex.EncodeToString(e.hash.Sum(nil))},
		PlainSize: e.plainSize, PlainSHA256: hex.EncodeToString(e.plainHash.Sum(nil))}
}

// Decrypt returns the content of an object. Whatever it returns was checked, but
// only io.EOF says that nothing is missing.
func Decrypt(pair keys.Pair, object io.Reader) (io.Reader, error) {
	r := bufio.NewReaderSize(object, 4096)
	head := make([]byte, headerSize+2)
	if _, err := io.ReadFull(r, head); err != nil {
		return nil, short(err)
	}
	if string(head[:4]) != magic[:4] {
		return nil, ErrDamaged
	}
	want := header(pair.Public)
	if !bytes.Equal(head[:headerSize-keys.PairIDSize], want[:headerSize-keys.PairIDSize]) {
		return nil, ErrFormat
	}
	if !bytes.Equal(head[:headerSize], want) {
		return nil, fmt.Errorf("%w: it belongs to another key pair", ErrDamaged)
	}
	enc := make([]byte, binary.BigEndian.Uint16(head[headerSize:]))
	if _, err := io.ReadFull(r, enc); err != nil {
		return nil, short(err)
	}
	recipient, err := hpke.NewRecipient(enc, pair.Private(), keys.KDF(), keys.AEAD(), head[:headerSize])
	if err != nil {
		return nil, ErrDamaged
	}
	key, err := recipient.Export(keyContext, 32)
	if err != nil {
		return nil, err
	}
	aead, err := gcm(key)
	if err != nil {
		return nil, err
	}
	return &decrypter{in: r, aead: aead}, nil
}

func short(err error) error {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return fmt.Errorf("%w: the end is missing", ErrDamaged)
	}
	return err
}

type decrypter struct {
	in   *bufio.Reader
	aead cipher.AEAD
	buf  bytes.Buffer
	left []byte
	n    uint64
	done bool
	err  error
}

func (d *decrypter) Read(p []byte) (int, error) {
	for len(d.left) == 0 {
		if d.err == nil && d.done {
			d.err = io.EOF
		}
		if d.err != nil {
			return 0, d.err
		}
		d.left, d.err = d.piece()
	}
	n := copy(p, d.left)
	d.left = d.left[n:]
	return n, nil
}

func (d *decrypter) piece() ([]byte, error) {
	d.buf.Reset()
	n, err := io.CopyN(&d.buf, d.in, PieceSize+tagSize)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if _, err := d.in.Peek(1); err != nil {
		if !errors.Is(err, io.EOF) {
			return nil, err
		}
		d.done = true
	}
	sealed := d.buf.Bytes()
	plain, err := d.aead.Open(sealed[:0], nonce(d.n, d.done), sealed, nil)
	if err != nil {
		if n < PieceSize+tagSize || d.done {
			return nil, fmt.Errorf("%w: it was changed or its end is missing", ErrDamaged)
		}
		return nil, ErrDamaged
	}
	d.n++
	return plain, nil
}

// Checked passes on what it reads and turns the end into ErrDamaged if size or
// checksum are not as expected.
func Checked(r io.Reader, size int64, sum string) io.Reader {
	return &checked{r: r, left: size, sum: sum, hash: sha256.New()}
}

type checked struct {
	r    io.Reader
	left int64
	sum  string
	hash hash.Hash
}

func (c *checked) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.hash.Write(p[:n])
	c.left -= int64(n)
	if c.left < 0 {
		return n, fmt.Errorf("%w: too long", ErrDamaged)
	}
	if errors.Is(err, io.EOF) && (c.left != 0 || hex.EncodeToString(c.hash.Sum(nil)) != c.sum) {
		return n, fmt.Errorf("%w: wrong checksum", ErrDamaged)
	}
	return n, err
}
