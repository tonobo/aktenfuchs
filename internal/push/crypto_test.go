package push

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math/big"
	"strings"
	"testing"
	"time"
)

func decode(t *testing.T, s string) []byte {
	t.Helper()
	b, err := b64.DecodeString(strings.Join(strings.Fields(s), ""))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func private(t *testing.T, s string) *ecdh.PrivateKey {
	t.Helper()
	k, err := ecdh.P256().NewPrivateKey(decode(t, s))
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// The example of RFC 8291, section 5 and appendix A.
func TestEncryptRFC8291(t *testing.T) {
	t.Parallel()
	receiver, err := ecdh.P256().NewPublicKey(decode(t, `BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcx
		aOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4`))
	if err != nil {
		t.Fatal(err)
	}
	const plain = "When I grow up, I want to be a watermelon"
	got, err := encrypt(receiver, decode(t, "BTBZMqHH6r4Tts7J_aSIgg"), private(t, "yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw"),
		decode(t, "DGv6ra1nlYgDCS1FRnbzlw"), []byte(plain))
	if err != nil {
		t.Fatal(err)
	}
	want := `DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27ml
		mlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_yl95bQpu6cVPT
		pK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN`
	if b64.EncodeToString(got) != b64.EncodeToString(decode(t, want)) {
		t.Errorf("got %s", b64.EncodeToString(got))
	}
	back, err := decrypt(private(t, "q1dXpw3UpT5VOmu_cf_v6ih07Aems3njxI-JWgLcM94"), decode(t, "BTBZMqHH6r4Tts7J_aSIgg"), got)
	if err != nil || string(back) != plain {
		t.Errorf("%q %v", back, err)
	}
	if _, err := encrypt(receiver, make([]byte, 16), private(t, "yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw"), make([]byte, 16), make([]byte, 4000)); err == nil {
		t.Error("a message that no push service takes")
	}
}

// decrypt is the side of the browser.
func decrypt(key *ecdh.PrivateKey, auth, body []byte) ([]byte, error) {
	salt, sender, sealed := body[:16], body[21:86], body[86:]
	pub, err := ecdh.P256().NewPublicKey(sender)
	if err != nil {
		return nil, err
	}
	shared, err := key.ECDH(pub)
	if err != nil {
		return nil, err
	}
	derive := func(secret, salt []byte, info string, n int) []byte {
		b, err := hkdf.Key(sha256.New, secret, salt, info, n)
		if err != nil {
			panic(err)
		}
		return b
	}
	ikm := derive(shared, auth, "WebPush: info\x00"+string(key.PublicKey().Bytes())+string(sender), 32)
	block, err := aes.NewCipher(derive(ikm, salt, "Content-Encoding: aes128gcm\x00", 16))
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	plain, err := aead.Open(nil, derive(ikm, salt, "Content-Encoding: nonce\x00", 12), sealed, nil)
	if err != nil {
		return nil, err
	}
	if plain[len(plain)-1] != 2 {
		return nil, fmt.Errorf("no delimiter: %x", plain)
	}
	return plain[:len(plain)-1], nil
}

type claims struct {
	Aud string
	Exp int64
	Sub string
}

// verify checks an Authorization header as a push service does.
func verify(header string) (c claims, key string, err error) {
	t, k, ok := strings.Cut(strings.TrimPrefix(header, "vapid t="), ", k=")
	parts := strings.Split(t, ".")
	if !ok || len(parts) != 3 {
		return c, "", fmt.Errorf("bad header %q", header)
	}
	raw := make([][]byte, 0, 4)
	for _, p := range append(parts, k) {
		b, err := b64.DecodeString(p)
		if err != nil {
			return c, "", err
		}
		raw = append(raw, b)
	}
	pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), raw[3])
	if err != nil {
		return c, "", err
	}
	hash := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if len(raw[2]) != 64 || !ecdsa.Verify(pub, hash[:], new(big.Int).SetBytes(raw[2][:32]), new(big.Int).SetBytes(raw[2][32:])) {
		return c, "", fmt.Errorf("wrong signature")
	}
	return c, k, json.Unmarshal(raw[1], &c)
}

func TestAuthorizationRFC8292(t *testing.T) {
	t.Parallel()
	// The example of RFC 8292, section 2.4, proves that verify is right.
	example := "vapid t=eyJ0eXAiOiJKV1QiLCJhbGciOiJFUzI1NiJ9.eyJhdWQiOiJodHRwczovL3" +
		"B1c2guZXhhbXBsZS5uZXQiLCJleHAiOjE0NTM1MjM3NjgsInN1YiI6Im1ha" +
		"Wx0bzpwdXNoQGV4YW1wbGUuY29tIn0.i3CYb7t4xfxCDquptFOepC9GAu_H" +
		"LGkMlMuCGSK2rpiUfnK9ojFwDXb1JrErtmysazNjjvW2L9OkSSHzvoD1oA, " +
		"k=BA1Hxzyi1RUM1b5wjxsn7nGxAszw2u61m164i3MrAIxHF6YK5h4SDYic-dRuU_RCPCfA5aq9ojSwk5Y2EmClBPs"
	want := claims{"https://push.example.net", 1453523768, "mailto:push@example.com"}
	if c, _, err := verify(example); err != nil || c != want {
		t.Fatalf("%+v %v", c, err)
	}

	key := private(t, "yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw")
	now := time.Unix(1453523768, 0).Add(-tokenLife)
	for range 50 { // r and s are sometimes short
		h, err := authorization(key, "https://push.example.net/push/JzLQ3raZJfFBR0aqvOMsLrt54w4rJUsV", want.Sub, now)
		if err != nil {
			t.Fatal(err)
		}
		if c, k, err := verify(h); err != nil || c != want || k != b64.EncodeToString(key.PublicKey().Bytes()) {
			t.Fatalf("%+v %v", c, err)
		}
		if h[:strings.Index(h, ".")] != example[:strings.Index(example, ".")] {
			t.Fatalf("header of the token differs: %s", h)
		}
	}
}
