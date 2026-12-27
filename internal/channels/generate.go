package channels

import (
	"crypto/rand"
	"math/big"
	"strings"
)

const (
	// Small letters and digits that nobody mixes up. People type them on the
	// little keyboard of a printer, where capitals take an extra key.
	alphabet = "abcdefghjkmnpqrstuvwxyz23456789"

	generatedPassword = 16 // characters, 79 bits
	minPassword       = 12
	addressPart       = 6 // characters, 30 bits
	maxLocalPart      = 64
)

func random(n int) string {
	b := make([]byte, n)
	for i := range b {
		k, err := rand.Int(rand.Reader, big.NewInt(int64(len(alphabet))))
		if err != nil {
			panic(err) // never happens, see crypto/rand
		}
		b[i] = alphabet[k.Int64()]
	}
	return string(b)
}

// uniqueAddress adds a random part to the address somebody has chosen. So it
// never collides, says nothing about the addresses of others, and cannot be
// guessed. old is the address so far, whose random part is replaced.
func uniqueAddress(want, old string) string {
	local, domain, _ := strings.Cut(want, "@")
	oldLocal, _, _ := strings.Cut(old, "@")
	if i := len(oldLocal) - addressPart - 1; i > 0 && oldLocal[i] == '-' {
		local = strings.TrimSuffix(local, oldLocal[i:])
	}
	local = strings.TrimRight(local[:min(len(local), maxLocalPart-addressPart-1)], ".-")
	return local + "-" + random(addressPart) + "@" + domain
}
