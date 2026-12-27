package keys

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestRecoveryText(t *testing.T) {
	t.Parallel()
	for range 200 {
		r := NewRecovery()
		text := r.Text()
		for _, typed := range []string{text, strings.ToLower(text), strings.ReplaceAll(text, "-", " "), " " + strings.ReplaceAll(text, "-", "") + "\n",
			"AFR1" + strings.ReplaceAll(strings.ReplaceAll(text[4:], "0", "O"), "1", "l")} {
			if got, err := ParseRecovery(typed); err != nil || got != r {
				t.Fatalf("a key does not come back from its text: %v", err)
			}
		}
	}
}

// Every single wrong character, every swap within a group and every swap of two
// groups is found, and the message names the group.
func TestTypingErrorsAreFound(t *testing.T) {
	t.Parallel()
	for range 20 {
		text := NewRecovery().Text()
		for i := len(prefix) + 1; i < len(text); i++ {
			if text[i] == '-' {
				continue
			}
			group := (i-len(prefix))/6 + 1
			for _, c := range []byte(alphabet) {
				if c == text[i] {
					continue
				}
				wrong := []byte(text)
				wrong[i] = c
				_, err := ParseRecovery(string(wrong))
				if !errors.Is(err, ErrRecoveryKey) || !strings.Contains(err.Error(), fmt.Sprintf("group %d of", group)) {
					t.Fatalf("a wrong character in group %d: %v", group, err)
				}
			}
			for j := i + 1; j < len(text) && text[j] != '-'; j++ {
				wrong := []byte(text)
				wrong[i], wrong[j] = wrong[j], wrong[i]
				// The check character may change places without notice only
				// where the result is a valid group by chance; within the four
				// characters of data it never may.
				if _, err := ParseRecovery(string(wrong)); err == nil && text[i] != text[j] && (j+1 < len(text) && text[j+1] != '-') {
					t.Fatal("two characters changed places and nobody noticed")
				}
			}
		}
		parts := strings.Split(text, "-")
		for i := 1; i < len(parts); i++ {
			for j := i + 1; j < len(parts); j++ {
				p := strings.Split(text, "-")
				p[i], p[j] = p[j], p[i]
				if _, err := ParseRecovery(strings.Join(p, "-")); err == nil {
					t.Fatal("two groups changed places and nobody noticed")
				}
			}
		}
	}
	for _, s := range []string{"", "AFR1", "AFR2" + NewRecovery().Text()[4:], NewRecovery().Text() + "0"} {
		if _, err := ParseRecovery(s); !errors.Is(err, ErrRecoveryKey) {
			t.Errorf("%d characters: %v", len(s), err)
		}
	}
}

func TestSlots(t *testing.T) {
	t.Parallel()
	pair, _, err := NewPair()
	if err != nil {
		t.Fatal(err)
	}
	a, b := NewRecovery(), NewRecovery()
	pub, err := a.Public()
	if err != nil {
		t.Fatal(err)
	}
	if pub, err = ParseRecoveryPublic(pub.Bytes()); err != nil { // as the server has it
		t.Fatal(err)
	}
	sealed, err := pair.Seal(pub)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(NewSlot(pair.Public, pub.ID(), sealed))
	slot, known, err := ParseSlot(raw)
	if err != nil {
		t.Fatal(err)
	}
	opened, err := known.Open(a, slot.Sealed)
	if err != nil {
		t.Fatal(err)
	}
	x, _ := opened.Private().Bytes()
	y, _ := pair.Private().Bytes()
	if string(x) != string(y) {
		t.Error("another private key came back")
	}
	if _, err := known.Open(b, slot.Sealed); !errors.Is(err, ErrWrongKey) {
		t.Errorf("a wrong key: %v", err)
	}
	// Whoever knows the public half of a recovery key can seal something for it,
	// but cannot put another signing key under the same id.
	other, _, _ := NewPair()
	slot.Signing = other.Signing
	raw, _ = json.Marshal(slot)
	if _, _, err := ParseSlot(raw); !errors.Is(err, ErrSlot) {
		t.Errorf("a foreign signing key was taken: %v", err)
	}
}

func TestNothingPrintsAKey(t *testing.T) {
	t.Parallel()
	r := NewRecovery()
	pair, _, _ := NewPair()
	place := Place{Endpoint: "https://s3.example.org", Bucket: "b", Prefix: "p/", AccessKeyID: "id", SecretAccessKey: "geheim"}
	out := fmt.Sprintf("%v %+v %#v %s | %v %+v %#v | %v %+v %#v", r, r, r, r, pair, pair, pair, place, place, place)
	seed, _ := pair.private.Bytes()
	// The numbers are how %v prints a slice of bytes.
	for _, secret := range []string{r.Text(), string(r.seed[:]), strings.Trim(fmt.Sprint(r.seed[:4]), "[]"), fmt.Sprintf("%x", r.seed[:4]), string(seed), fmt.Sprintf("%x", seed[:4]), "geheim"} { //nolint:staticcheck // see above
		if strings.Contains(out, secret) {
			t.Error("a key can end up in a log")
		}
	}
	if back, err := ParsePlace(place.Text()); err != nil || back != place {
		t.Errorf("the place does not come back: %v", err)
	}
}
