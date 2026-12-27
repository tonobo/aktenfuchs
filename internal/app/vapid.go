package app

import (
	"crypto/ecdh"
	"encoding/base64"
)

// vapidPublic encodes the key as PushManager.subscribe wants it.
func vapidPublic(k *ecdh.PrivateKey) string {
	return base64.RawURLEncoding.EncodeToString(k.PublicKey().Bytes())
}
