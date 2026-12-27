package app

import (
	"crypto/sha256"
	"sync"
	"time"

	"aktenfuchs/internal/httpx"
)

const (
	wrongTokensPerSecond, wrongTokensBurst = 1, 60

	// How long a token that was right gets in from an address that sends many
	// wrong ones. Longer than access tokens of connected apps live.
	rememberTokens = time.Hour
	maxRemembered  = 10_000
)

// tokenDoor ends the guessing of tokens before it reaches the database. All
// people who use Claude come from the same few addresses, so one who sends
// wrong tokens must not keep out the others: tokens that have been right just
// now still get in. They are looked up as always, this only lets them ask.
type tokenDoor struct {
	wrong *httpx.Limiter
	mu    sync.Mutex
	right map[[sha256.Size]byte]time.Time
}

func newTokenDoor() *tokenDoor {
	return &tokenDoor{wrong: httpx.NewLimiter(wrongTokensPerSecond, wrongTokensBurst), right: map[[sha256.Size]byte]time.Time{}}
}

func (d *tokenDoor) open(network, token string) bool {
	if !d.wrong.Empty(network) {
		return true
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return time.Since(d.right[sha256.Sum256([]byte(token))]) < rememberTokens
}

func (d *tokenDoor) wasRight(token string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.right) >= maxRemembered {
		clear(d.right)
	}
	d.right[sha256.Sum256([]byte(token))] = time.Now()
}
