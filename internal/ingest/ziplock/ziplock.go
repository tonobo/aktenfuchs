// Package ziplock reads the encrypted files of a ZIP archive: the old encryption
// that every program knows, and the AES of WinZip and 7-Zip.
package ziplock

import (
	"archive/zip"
	"compress/flate"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/sha1" //nolint:gosec // the format wants it
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"hash"
	"hash/crc32"
	"io"
	"slices"

	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/unicode/norm"
)

const (
	methodAES   = 99
	extraAES    = 0x9901
	flagStrong  = 0x40 // PKWARE's own encryption, which nobody else reads
	headerSize  = 12
	macSize     = 10
	verifySize  = 2
	iterations  = 1000
	aesExtraLen = 7
)

var (
	// ErrPassword means that none of the passwords fits.
	ErrPassword = errors.New("ziplock: another password is needed")

	errDamaged = errors.New("ziplock: the file is damaged")
)

// Open returns the content of an encrypted file. It has read and checked all of
// it before, because the old encryption accepts one of 256 wrong passwords at
// first. More than limit bytes are not read for that, the caller has to refuse
// them.
func Open(e *zip.File, passwords []string, limit int64) (io.ReadCloser, error) {
	if e.Flags&flagStrong != 0 {
		return nil, zip.ErrAlgorithm
	}
	open, method, checked := zipCrypto, e.Method, true
	if e.Method == methodAES {
		var version uint16
		var ok bool
		if version, method, ok = aesExtra(e.Extra); !ok {
			return nil, errDamaged
		}
		open, checked = winzipAES, version == 1 // version 2 has no checksum: that of the encryption counts
	}
	if method != zip.Store && method != zip.Deflate {
		return nil, zip.ErrAlgorithm
	}
	damaged := false
	for _, p := range spellings(passwords) {
		plain, err := open(e, p)
		if errors.Is(err, ErrPassword) {
			continue
		}
		if err != nil {
			return nil, err
		}
		n, sum, err := measure(unpacked(plain, method), limit)
		if err == nil && n <= limit { // to the end, where the checksum of the encryption is
			_, err = io.Copy(io.Discard, plain)
		}
		if err == nil && n <= limit && (n != int64(e.UncompressedSize64) || checked && sum != e.CRC32) { //nolint:gosec // a wrong size is just not equal
			err = errDamaged
		}
		if err != nil {
			damaged = damaged || e.Method == methodAES
			continue
		}
		if plain, err = open(e, p); err != nil {
			return nil, err
		}
		return unpacked(plain, method), nil
	}
	if damaged { // the password was right
		return nil, errDamaged
	}
	return nil, ErrPassword
}

func measure(r io.ReadCloser, limit int64) (n int64, sum uint32, err error) {
	h := crc32.NewIEEE()
	n, err = io.Copy(h, io.LimitReader(r, limit+1))
	return n, h.Sum32(), errors.Join(err, r.Close())
}

func unpacked(r io.Reader, method uint16) io.ReadCloser {
	if method == zip.Deflate {
		return flate.NewReader(r)
	}
	return io.NopCloser(r)
}

// spellings returns the bytes that programs make of a password.
func spellings(passwords []string) (out [][]byte) {
	for _, p := range passwords {
		composed := norm.NFC.String(p)
		tries := [][]byte{[]byte(p), []byte(composed)}
		for _, c := range []*charmap.Charmap{charmap.CodePage850, charmap.Windows1252} {
			if b, err := c.NewEncoder().Bytes([]byte(composed)); err == nil {
				tries = append(tries, b)
			}
		}
		for _, b := range tries {
			if len(b) > 0 && !slices.ContainsFunc(out, func(o []byte) bool { return string(o) == string(b) }) {
				out = append(out, b)
			}
		}
	}
	return out
}

// keys is the state of the old encryption.
type keys [3]uint32

func (k *keys) add(b byte) {
	crc := func(old uint32, b byte) uint32 { return old>>8 ^ crc32.IEEETable[byte(old)^b] }
	k[0] = crc(k[0], b)
	k[1] = (k[1]+k[0]&0xff)*134775813 + 1
	k[2] = crc(k[2], byte(k[1]>>24))
}

func (k *keys) decrypt(p []byte) {
	for i, c := range p {
		t := k[2] | 2
		p[i] = c ^ byte(t*(t^1)>>8)
		k.add(p[i])
	}
}

type oldReader struct {
	r io.Reader
	keys
}

func (o *oldReader) Read(p []byte) (int, error) {
	n, err := o.r.Read(p)
	o.decrypt(p[:n])
	return n, err
}

func zipCrypto(e *zip.File, password []byte) (io.Reader, error) {
	raw, err := e.OpenRaw()
	if err != nil {
		return nil, err
	}
	r := &oldReader{raw, keys{0x12345678, 0x23456789, 0x34567890}}
	for _, b := range password {
		r.add(b)
	}
	var head [headerSize]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		return nil, errDamaged
	}
	// The last byte is one of the checksum, or of the time if the checksum was
	// not known yet.
	if last := head[headerSize-1]; last != byte(e.CRC32>>24) && last != byte(e.ModifiedTime>>8) { //nolint:staticcheck // the time as it is in the file
		return nil, ErrPassword
	}
	return r, nil
}

func aesExtra(extra []byte) (version, method uint16, ok bool) {
	for len(extra) >= 4 {
		id, size := binary.LittleEndian.Uint16(extra), int(binary.LittleEndian.Uint16(extra[2:]))
		extra = extra[4:]
		if size > len(extra) {
			return 0, 0, false
		}
		if id == extraAES && size >= aesExtraLen {
			return binary.LittleEndian.Uint16(extra), binary.LittleEndian.Uint16(extra[5:]), true
		}
		extra = extra[size:]
	}
	return 0, 0, false
}

func aesStrength(extra []byte) int {
	for len(extra) >= 4 {
		id, size := binary.LittleEndian.Uint16(extra), int(binary.LittleEndian.Uint16(extra[2:]))
		if id == extraAES {
			return int(extra[8])
		}
		extra = extra[4+size:]
	}
	return 0
}

func winzipAES(e *zip.File, password []byte) (io.Reader, error) {
	strength := aesStrength(e.Extra) // 1 to 3: 128, 192 and 256 bits
	if strength < 1 || strength > 3 {
		return nil, zip.ErrAlgorithm
	}
	keySize, saltSize := 8+8*strength, 4+4*strength
	raw, err := e.OpenRaw()
	if err != nil {
		return nil, err
	}
	head := make([]byte, saltSize+verifySize)
	body := int64(e.CompressedSize64) - int64(len(head)) - macSize //nolint:gosec // negative is refused
	if _, err := io.ReadFull(raw, head); err != nil || body < 0 {
		return nil, errDamaged
	}
	derived, err := pbkdf2.Key(sha1.New, string(password), head[:saltSize], iterations, 2*keySize+verifySize)
	if err != nil {
		return nil, err
	}
	if subtle.ConstantTimeCompare(derived[2*keySize:], head[saltSize:]) != 1 {
		return nil, ErrPassword
	}
	block, err := aes.NewCipher(derived[:keySize])
	if err != nil {
		return nil, err
	}
	return &aesReader{raw: raw, body: io.LimitReader(raw, body), block: block, mac: hmac.New(sha1.New, derived[keySize:2*keySize]), used: aes.BlockSize}, nil
}

// aesReader is AES in counter mode, with a counter that starts at 1 and has its
// lowest byte first. At the end it checks that nothing was changed.
type aesReader struct {
	raw, body io.Reader
	block     cipher.Block
	mac       hash.Hash
	counter   uint64
	stream    [aes.BlockSize]byte
	used      int
	err       error
}

func (a *aesReader) Read(p []byte) (int, error) {
	if a.err != nil {
		return 0, a.err
	}
	n, err := a.body.Read(p)
	a.mac.Write(p[:n])
	for i := range p[:n] {
		if a.used == aes.BlockSize {
			a.counter++
			var c [aes.BlockSize]byte
			binary.LittleEndian.PutUint64(c[:], a.counter)
			a.block.Encrypt(a.stream[:], c[:])
			a.used = 0
		}
		p[i] ^= a.stream[a.used]
		a.used++
	}
	if errors.Is(err, io.EOF) {
		var sum [macSize]byte
		if _, e := io.ReadFull(a.raw, sum[:]); e != nil || !hmac.Equal(sum[:], a.mac.Sum(nil)[:macSize]) {
			err = errDamaged
		}
	}
	a.err = err
	return n, err
}
