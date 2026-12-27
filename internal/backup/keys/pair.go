package keys

import (
	"bytes"
	"crypto/ed25519"
	"crypto/hpke"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
)

const (
	// PairIDSize is the length of the hash that names a key pair, in bytes.
	PairIDSize = 16

	slotInfo = "aktenfuchs-backup key slot 1\n"
	// SlotFormat is in every key file.
	SlotFormat = "aktenfuchs-backup-key-1"
)

// Errors of opening a slot.
var (
	ErrWrongKey = errors.New("the recovery key does not open this backup")
	ErrSlot     = errors.New("the key file is damaged or forged")
)

// The suite of HPKE. Its numbers are in every object, see package format.
func KEM() hpke.KEM   { return hpke.MLKEM768X25519() }
func KDF() hpke.KDF   { return hpke.HKDFSHA256() }
func AEAD() hpke.AEAD { return hpke.AES256GCM() }

// Pair is a key pair with its private half. It exists only while it is made or
// while a recovery key is at hand, and is never stored.
type Pair struct {
	Public
	private hpke.PrivateKey
}

// Public is what everybody may know of a key pair: the server encrypts with it,
// and signatures are checked with it.
type Public struct {
	Key     hpke.PublicKey
	Signing ed25519.PublicKey
}

// NewPair makes a key pair for encryption and a key for signatures, which the
// server keeps.
func NewPair() (Pair, ed25519.PrivateKey, error) {
	k, err := KEM().GenerateKey()
	if err != nil {
		return Pair{}, nil, err
	}
	pub, sign, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return Pair{}, nil, err
	}
	return Pair{Public: Public{Key: k.PublicKey(), Signing: pub}, private: k}, sign, nil
}

// ParsePublic reads the stored halves.
func ParsePublic(key, signing []byte) (Public, error) {
	k, err := KEM().NewPublicKey(key)
	if err != nil {
		return Public{}, fmt.Errorf("public backup key: %w", err)
	}
	if len(signing) != ed25519.PublicKeySize {
		return Public{}, errors.New("public signing key: wrong length")
	}
	return Public{Key: k, Signing: signing}, nil
}

// ID is a hash of both public halves. So whoever has the private half that
// belongs to an id also knows whose signatures count.
func (p Public) ID() string {
	h := sha256.New()
	h.Write([]byte("aktenfuchs-backup key pair 1\n"))
	h.Write(p.Key.Bytes())
	h.Write(p.Signing)
	return hex.EncodeToString(h.Sum(nil)[:PairIDSize])
}

// Private returns the private half, to decrypt with.
func (p Pair) Private() hpke.PrivateKey { return p.private }

// String hides the key from logs.
func (p Pair) String() string { return "key pair " + p.ID() }

// GoString hides the key from logs, too.
func (p Pair) GoString() string { return p.String() }

// Seal encrypts the private half for a recovery key.
func (p Pair) Seal(to RecoveryPublic) ([]byte, error) {
	b, err := p.private.Bytes()
	if err != nil {
		return nil, err
	}
	return hpke.Seal(to.key, KDF(), AEAD(), slotContext(p.ID(), to.ID()), b)
}

// Open returns the key pair from what Seal made of it.
func (p Public) Open(r Recovery, sealed []byte) (Pair, error) {
	pub, err := r.Public()
	if err != nil {
		return Pair{}, err
	}
	own, err := r.private()
	if err != nil {
		return Pair{}, err
	}
	b, err := hpke.Open(own, KDF(), AEAD(), slotContext(p.ID(), pub.ID()), sealed)
	if err != nil {
		return Pair{}, ErrWrongKey
	}
	k, err := KEM().NewPrivateKey(b)
	if err != nil || !bytes.Equal(k.PublicKey().Bytes(), p.Key.Bytes()) {
		return Pair{}, ErrSlot
	}
	return Pair{Public: p, private: k}, nil
}

func slotContext(pair, recovery string) []byte { return []byte(slotInfo + pair + "\n" + recovery) }

// Slot is a key file in the backup: a key pair, sealed for one recovery key.
type Slot struct {
	Format   string `json:"format"`
	Pair     string `json:"pair"`
	Recovery string `json:"recovery"`
	Public   []byte `json:"public"`
	Signing  []byte `json:"signing"`
	Sealed   []byte `json:"sealed"`
}

// NewSlot describes a sealed key pair.
func NewSlot(p Public, recovery string, sealed []byte) Slot {
	return Slot{Format: SlotFormat, Pair: p.ID(), Recovery: recovery, Public: p.Key.Bytes(), Signing: p.Signing, Sealed: sealed}
}

// ParseSlot reads a key file and checks that its name belongs to its keys.
func ParseSlot(b []byte) (Slot, Public, error) {
	var s Slot
	if err := json.Unmarshal(b, &s); err != nil || s.Format != SlotFormat {
		return s, Public{}, ErrSlot
	}
	p, err := ParsePublic(s.Public, s.Signing)
	if err != nil || p.ID() != s.Pair {
		return s, Public{}, ErrSlot
	}
	return s, p, nil
}
