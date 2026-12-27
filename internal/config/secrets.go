package config

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
)

// ErrSealed means that data was changed, belongs elsewhere, or that the secret
// key is a different one.
var ErrSealed = errors.New("cannot decrypt: wrong AKTENFUCHS_SECRET_KEY or damaged data")

// Seal encrypts a secret with AES-256-GCM for storage. context says what it is,
// e.g. "channel:<id>"; Open needs the same one, so that a stored secret cannot
// be moved to another row.
func (c *Config) Seal(context string, plain []byte) ([]byte, error) {
	aead, err := c.aead()
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, aead.NonceSize(), aead.NonceSize()+len(plain)+aead.Overhead())
	_, _ = rand.Read(nonce)
	return aead.Seal(nonce, nonce, plain, []byte(context)), nil
}

// Open decrypts what Seal returned.
func (c *Config) Open(context string, sealed []byte) ([]byte, error) {
	aead, err := c.aead()
	if err != nil {
		return nil, err
	}
	if len(sealed) < aead.NonceSize() {
		return nil, ErrSealed
	}
	plain, err := aead.Open(nil, sealed[:aead.NonceSize()], sealed[aead.NonceSize():], []byte(context))
	if err != nil {
		return nil, ErrSealed
	}
	return plain, nil
}

// MAC returns a text that only this instance can compute from message. purpose
// keeps different uses apart.
func (c *Config) MAC(purpose, message string) (string, error) {
	key, err := c.derive("mac "+purpose, sha256.Size)
	if err != nil {
		return "", err
	}
	h := hmac.New(sha256.New, key)
	_, _ = h.Write([]byte(message))
	return base64.RawURLEncoding.EncodeToString(h.Sum(nil)), nil
}

// VAPIDKey is the key pair for Web Push. It is derived from the secret key, so
// there is nothing more to configure.
func (c *Config) VAPIDKey() (*ecdh.PrivateKey, error) {
	for i := range 8 { // a random string is a valid scalar almost always
		b, err := c.derive("vapid-"+strconv.Itoa(i), 32)
		if err != nil {
			return nil, err
		}
		if k, err := ecdh.P256().NewPrivateKey(b); err == nil {
			return k, nil
		}
	}
	return nil, errors.New("cannot derive a VAPID key")
}

func (c *Config) aead() (cipher.AEAD, error) {
	key, err := c.derive("seal", 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func (c *Config) derive(purpose string, n int) ([]byte, error) {
	if len(c.SecretKey) != 32 {
		return nil, errors.New("AKTENFUCHS_SECRET_KEY is not set")
	}
	b, err := hkdf.Key(sha256.New, c.SecretKey, nil, "aktenfuchs "+purpose, n)
	if err != nil {
		return nil, fmt.Errorf("derive key: %w", err)
	}
	return b, nil
}
