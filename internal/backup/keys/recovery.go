// Package keys has the keys of a backup: recovery keys that people keep, and the
// key pair that the server encrypts with. It needs neither files nor a
// database, so it also runs in a browser.
//
// A recovery key is 32 random bytes and at the same time the private key of
// the KEM MLKEM768-X25519 ("X-Wing"). The server keeps only its public half, so
// it can seal a new key pair for all recovery keys without knowing any.
package keys

import (
	"bytes"
	"crypto/hpke"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
)

const (
	recoverySize = 32
	recoveryIDs  = 8 // bytes of the hash that name a recovery key

	prefix       = "AFR1"
	groups       = 13 // of four characters and a check character
	groupData    = 4
	publicPrefix = "AFP1-"
	alphabet     = "0123456789ABCDEFGHJKMNPQRSTVWXYZ" // Crockford: no I, L, O, U
)

// ErrRecoveryKey means that a text is no recovery key. The message names the
// group with the mistake, never its content.
var ErrRecoveryKey = errors.New("this is not a recovery key")

// ErrPublicKey means that a text is no public half of a recovery key.
var ErrPublicKey = errors.New("this is not the public half of a recovery key, or a part of it is missing; it starts with " + publicPrefix)

// Recovery is a recovery key. Whoever has one can read the backups.
type Recovery struct{ seed [recoverySize]byte }

// RecoveryPublic is what the server keeps of a recovery key.
type RecoveryPublic struct {
	key hpke.PublicKey
	raw []byte
}

// NewRecovery makes a recovery key.
func NewRecovery() Recovery {
	var r Recovery
	_, _ = rand.Read(r.seed[:]) // never fails
	return r
}

// String hides the key from logs. Text returns it.
func (r Recovery) String() string { return "recovery key (hidden)" }

// GoString hides the key from logs, too.
func (r Recovery) GoString() string { return r.String() }

// Text is the key as people keep it: AFR1 and 13 groups of five characters. The
// last character of a group checks the four before it and the place of the
// group. It fits into the alphanumeric mode of a QR code.
func (r Recovery) Text() string {
	var b strings.Builder
	b.WriteString(prefix)
	digits := toDigits(r.seed[:])
	for g := range groups {
		b.WriteByte('-')
		part := digits[g*groupData : (g+1)*groupData]
		for _, d := range part {
			b.WriteByte(alphabet[d])
		}
		b.WriteByte(alphabet[check(g, part)])
	}
	return b.String()
}

// ParseRecovery reads what Text wrote, also in lower case, without dashes or
// with O for 0 and I or L for 1.
func ParseRecovery(s string) (Recovery, error) {
	var r Recovery
	clean := strings.Map(func(c rune) rune {
		switch {
		case strings.ContainsRune(" -\t\r\n\u00a0\u2010\u2011\u2013", c):
			return -1
		case c >= 'a' && c <= 'z':
			return c - 'a' + 'A'
		}
		return c
	}, s)
	if len(clean) != len(prefix)+groups*(groupData+1) || !strings.HasPrefix(clean, prefix) {
		return r, fmt.Errorf("%w: it starts with %s and has %d groups of %d characters after that", ErrRecoveryKey, prefix, groups, groupData+1)
	}
	clean = strings.NewReplacer("O", "0", "I", "1", "L", "1").Replace(clean[len(prefix):])
	digits := make([]byte, 0, groups*groupData)
	for g := range groups {
		var part [groupData + 1]byte
		ok := true
		for i := range part {
			d := strings.IndexByte(alphabet, clean[g*len(part)+i])
			ok = ok && d >= 0
			part[i] = byte(max(d, 0))
		}
		if !ok || check(g, part[:groupData]) != part[groupData] {
			return r, fmt.Errorf("%w: there is a mistake in group %d of %d (after %s)", ErrRecoveryKey, g+1, groups, prefix)
		}
		digits = append(digits, part[:groupData]...)
	}
	b, ok := fromDigits(digits)
	if !ok {
		return r, fmt.Errorf("%w: there is a mistake in group %d of %d (after %s)", ErrRecoveryKey, groups, groups, prefix)
	}
	copy(r.seed[:], b)
	return r, nil
}

// Public returns the half the server may know.
func (r Recovery) Public() (RecoveryPublic, error) {
	k, err := r.private()
	if err != nil {
		return RecoveryPublic{}, err
	}
	return RecoveryPublic{key: k.PublicKey(), raw: k.PublicKey().Bytes()}, nil
}

func (r Recovery) private() (hpke.PrivateKey, error) {
	if r.seed == [recoverySize]byte{} {
		return nil, ErrRecoveryKey
	}
	return KEM().NewPrivateKey(r.seed[:])
}

// ParseRecoveryPublic reads what Bytes returned.
func ParseRecoveryPublic(b []byte) (RecoveryPublic, error) {
	k, err := KEM().NewPublicKey(b)
	if err != nil {
		return RecoveryPublic{}, fmt.Errorf("public recovery key: %w", err)
	}
	return RecoveryPublic{key: k, raw: b}, nil
}

// Text is the public half as a line that people copy from one computer to
// another. It is no secret. The end checks the rest.
func (p RecoveryPublic) Text() string {
	return publicPrefix + base64.RawURLEncoding.EncodeToString(append(slices.Clone(p.raw), publicCheck(p.raw)...))
}

func publicCheck(raw []byte) []byte {
	sum := sha256.Sum256(append([]byte(publicPrefix), raw...))
	return sum[:4]
}

// ParsePublicText reads what Text of a public half wrote.
func ParsePublicText(s string) (RecoveryPublic, error) {
	s = strings.Join(strings.Fields(s), "") // a terminal may have broken the line
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(s, publicPrefix))
	if n := len(b) - 4; err != nil || !strings.HasPrefix(s, publicPrefix) || n <= 0 || !bytes.Equal(b[n:], publicCheck(b[:n])) {
		return RecoveryPublic{}, ErrPublicKey
	}
	p, err := ParseRecoveryPublic(b[:len(b)-4])
	if err != nil {
		return p, ErrPublicKey
	}
	return p, nil
}

// Bytes is for storage.
func (p RecoveryPublic) Bytes() []byte { return p.raw }

// ID names the recovery key without telling anything about it.
func (p RecoveryPublic) ID() string {
	sum := sha256.Sum256(append([]byte("aktenfuchs-backup recovery key 1\n"), p.raw...))
	return hex.EncodeToString(sum[:recoveryIDs])
}

// toDigits cuts 256 bits into 52 digits of 5 bits. The last 4 bits are zero.
func toDigits(b []byte) []byte {
	digits := make([]byte, 0, groups*groupData)
	acc, bits := 0, 0
	for _, v := range b {
		acc, bits = acc<<8|int(v), bits+8
		for bits >= 5 {
			bits -= 5
			digits = append(digits, byte(acc>>bits&31))
		}
		acc &= 1<<bits - 1
	}
	return append(digits, byte(acc<<(5-bits)&31))
}

func fromDigits(digits []byte) ([]byte, bool) {
	b := make([]byte, 0, recoverySize)
	acc, bits := 0, 0
	for _, d := range digits {
		acc, bits = acc<<5|int(d), bits+5
		if bits >= 8 {
			bits -= 8
			b = append(b, byte(acc>>bits))
			acc &= 1<<bits - 1
		}
	}
	return b, len(b) == recoverySize && acc == 0
}

// check is a weighted sum over GF(32). The weights are different powers of 2,
// so it finds every single wrong character and every swap of two, and the
// start value finds groups that changed places.
func check(group int, digits []byte) byte {
	sum := power(group + groupData + 1)
	for i, d := range digits {
		sum ^= times(d, power(i+1))
	}
	return sum
}

func power(n int) byte {
	v := byte(1)
	for range n {
		v = times(v, 2)
	}
	return v
}

// times multiplies in GF(32) with x^5 + x^2 + 1.
func times(a, b byte) byte {
	var p byte
	for ; b > 0; b >>= 1 {
		if b&1 > 0 {
			p ^= a
		}
		if a <<= 1; a&32 > 0 {
			a ^= 0b100101
		}
	}
	return p
}
