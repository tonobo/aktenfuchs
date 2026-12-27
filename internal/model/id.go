// Package model holds the types shared by all modules. The JSON shapes mirror
// docs/api.md.
package model

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
)

// ErrInvalidID is returned for text that is not a UUID.
var ErrInvalidID = errors.New("invalid id")

// ID is a lower-case UUID as text. The empty ID is SQL NULL. In JSON use *ID
// where the contract allows null.
type ID string

// NewID returns a new version 7 UUID, which sorts by creation time.
func NewID() ID {
	var b [16]byte
	_, _ = rand.Read(b[:]) // never fails, see crypto/rand
	ms := uint64(time.Now().UnixMilli())
	binary.BigEndian.PutUint16(b[0:], uint16(ms>>32))
	binary.BigEndian.PutUint32(b[2:], uint32(ms))
	b[6] = b[6]&0x0f | 0x70
	b[8] = b[8]&0x3f | 0x80
	return formatID(b)
}

// ParseID checks s and returns it in canonical form.
func ParseID(s string) (ID, error) {
	b, err := parseUUID(s)
	if err != nil {
		return "", err
	}
	return formatID(b), nil
}

func (id ID) String() string { return string(id) }

// Ptr returns nil for the empty ID.
func (id ID) Ptr() *ID {
	if id == "" {
		return nil
	}
	return &id
}

// UnmarshalText validates ids from JSON and query strings. Empty is allowed.
func (id *ID) UnmarshalText(text []byte) error {
	if len(text) == 0 {
		*id = ""
		return nil
	}
	v, err := ParseID(string(text))
	if err != nil {
		return err
	}
	*id = v
	return nil
}

// ScanUUID implements pgtype.UUIDScanner.
func (id *ID) ScanUUID(v pgtype.UUID) error {
	if !v.Valid {
		*id = ""
		return nil
	}
	*id = formatID(v.Bytes)
	return nil
}

// UUIDValue implements pgtype.UUIDValuer.
func (id ID) UUIDValue() (pgtype.UUID, error) {
	if id == "" {
		return pgtype.UUID{}, nil
	}
	b, err := parseUUID(string(id))
	return pgtype.UUID{Bytes: b, Valid: err == nil}, err
}

func parseUUID(s string) (b [16]byte, err error) {
	if len(s) != 36 || s[8] != '-' || s[13] != '-' || s[18] != '-' || s[23] != '-' {
		return b, ErrInvalidID
	}
	raw, err := hex.DecodeString(strings.ReplaceAll(s, "-", ""))
	if err != nil || len(raw) != 16 {
		return b, ErrInvalidID
	}
	return [16]byte(raw), nil
}

func formatID(b [16]byte) ID {
	h := hex.EncodeToString(b[:])
	return ID(h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:])
}
