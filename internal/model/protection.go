package model

// Protection is what keeps people from using an original as they like.
type Protection string

const (
	ProtectionNone       Protection = "none"
	ProtectionRestricted Protection = "restricted" // opens, but must not be printed or copied
	ProtectionPassword   Protection = "password"
)

// Protects reports whether the readable copy is the better file to open.
func (p Protection) Protects() bool { return p == ProtectionRestricted || p == ProtectionPassword }

// Unlocked is the answer to a password that fits.
type Unlocked struct {
	Document DocumentDetail `json:"document"`
	Others   int            `json:"others"` // other documents that it opened as well
}
