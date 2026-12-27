package push

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/url"
	"time"
)

const (
	recordSize = 4096
	saltLen    = 16
	authLen    = 16
	maxPlain   = recordSize - 16 - 1 - 86 // tag, delimiter, header: push services take 4096 bytes in all

	tokenLife = 12 * time.Hour // at most 24 h, RFC 8292 section 2
)

var (
	b64 = base64.RawURLEncoding

	errTooLong = errors.New("push: message too long")
)

// encrypt writes one aes128gcm record for a device, RFC 8291. sender and salt
// must be new for every message.
func encrypt(receiver *ecdh.PublicKey, auth []byte, sender *ecdh.PrivateKey, salt, plain []byte) ([]byte, error) {
	if len(plain) > maxPlain {
		return nil, errTooLong
	}
	shared, err := sender.ECDH(receiver)
	if err != nil {
		return nil, err
	}
	public := sender.PublicKey().Bytes()
	ikm, err := hkdf.Key(sha256.New, shared, auth, "WebPush: info\x00"+string(receiver.Bytes())+string(public), 32)
	if err != nil {
		return nil, err
	}
	key, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, err
	}
	nonce, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	out := append([]byte{}, salt...)
	out = binary.BigEndian.AppendUint32(out, recordSize)
	out = append(append(out, byte(len(public))), public...)
	return aead.Seal(out, nonce, append(plain[:len(plain):len(plain)], 2), nil), nil // 2 marks the last record
}

// authorization proves to the push service who sends, RFC 8292.
func authorization(key *ecdh.PrivateKey, endpoint, subject string, now time.Time) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", err
	}
	claims, err := json.Marshal(struct {
		Aud string `json:"aud"`
		Exp int64  `json:"exp"`
		Sub string `json:"sub"`
	}{u.Scheme + "://" + u.Host, now.Add(tokenLife).Unix(), subject})
	if err != nil {
		return "", err
	}
	token := b64.EncodeToString([]byte(`{"typ":"JWT","alg":"ES256"}`)) + "." + b64.EncodeToString(claims)
	signer, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), key.Bytes())
	if err != nil {
		return "", err
	}
	hash := sha256.Sum256([]byte(token))
	r, s, err := ecdsa.Sign(rand.Reader, signer, hash[:])
	if err != nil {
		return "", err
	}
	var sig [64]byte
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return "vapid t=" + token + "." + b64.EncodeToString(sig[:]) + ", k=" + b64.EncodeToString(key.PublicKey().Bytes()), nil
}
