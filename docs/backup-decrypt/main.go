// This program decrypts a snapshot of a backup of aktenfuchs. It uses only the
// standard library of Go (1.26 or newer) and nothing of aktenfuchs, so it works
// when aktenfuchs is gone, and it shows how the format works. Keep a copy.
//
//	go run main.go FOLDER KEYFILE OUTPUT [SNAPSHOT]
//
// FOLDER is a copy of the backup with the folders keys, objects and snapshots.
// KEYFILE holds the recovery key. OUTPUT is a new folder. Without SNAPSHOT the
// newest one is taken.
package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ed25519"
	"crypto/hpke"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type blob struct {
	Name        string `json:"name"`
	PlainSHA256 string `json:"plainSha256"`
	GZip        bool   `json:"gzip"`
}

var (
	kem, kdf, aead = hpke.MLKEM768X25519(), hpke.HKDFSHA256(), hpke.AES256GCM()
	folder, output string
	pair           hpke.PrivateKey // opens all objects of the snapshot
)

func main() {
	log.SetFlags(0)
	if len(os.Args) < 4 {
		log.Fatal("usage: go run main.go FOLDER KEYFILE OUTPUT [SNAPSHOT]")
	}
	folder, output = os.Args[1], os.Args[3]
	must(0, os.Mkdir(output, 0o700))
	id := ""
	if len(os.Args) > 4 {
		id = os.Args[4]
	} else {
		for _, e := range must(os.ReadDir(filepath.Join(folder, "snapshots"))) {
			id = max(id, e.Name()) // names start with the time
		}
	}

	// A manifest is a line "aktenfuchs-backup-manifest-1 PAIR SIGNATURE" and JSON.
	head, body, _ := bytes.Cut(must(os.ReadFile(filepath.Join(folder, "snapshots", id))), []byte("\n"))
	line := strings.Fields(string(head))
	if len(line) != 3 {
		log.Fatal("the manifest is damaged")
	}
	signing := openPair(line[1], recoveryKey(string(must(os.ReadFile(os.Args[2])))))
	if !ed25519.Verify(signing, append([]byte(line[0]+"\n"), body...), must(base64.StdEncoding.DecodeString(line[2]))) {
		log.Fatal("the signature of the manifest is wrong")
	}
	var manifest struct {
		Contents blob `json:"contents"`
	}
	must(0, json.Unmarshal(body, &manifest))

	var contents struct {
		SecretKey string `json:"secretKey"`
		Tables    []struct {
			Name  string `json:"name"`
			Parts []blob `json:"parts"`
		} `json:"tables"`
		Documents []blob `json:"documents"`
		Archives  []struct {
			Tenant   string `json:"tenant"`
			Filename string `json:"filename"`
			Blob     blob   `json:"blob"`
		} `json:"archives"`
	}
	must(0, json.Unmarshal(read(manifest.Contents), &contents))
	save([]byte(contents.SecretKey), "AKTENFUCHS_SECRET_KEY.txt")
	for _, t := range contents.Tables { // CSV files, each with a header
		for i, p := range t.Parts {
			save(read(p), "tables", fmt.Sprintf("%s-%04d.csv", t.Name, i+1))
		}
	}
	for i, a := range contents.Archives { // ZIP files of a yearly archive
		save(read(a.Blob), "archives", fmt.Sprintf("%d %s %s", i+1, a.Tenant, a.Filename))
	}
	for _, list := range contents.Documents { // a JSON object on each line
		in := bufio.NewReader(bytes.NewReader(read(list)))
		for {
			line, err := in.ReadBytes('\n')
			if errors.Is(err, io.EOF) {
				break
			}
			var d struct {
				ID     string `json:"id"`
				Tenant string `json:"tenant"`
				Title  string `json:"title"`
				Date   string `json:"date"`
				Added  string `json:"added"`
				Files  []struct {
					Role     string `json:"role"`
					Filename string `json:"filename"`
					Blob     blob   `json:"blob"`
				} `json:"files"`
			}
			must(0, json.Unmarshal(line, &d))
			for i, f := range d.Files {
				if f.Role == "original" || f.Role == "archive" { // "archive" is a PDF with text
					date := d.Date
					if date == "" {
						date = d.Added
					}
					save(read(f.Blob), "documents", d.Tenant, fmt.Sprintf("%s %s %s %d-%s %s", date, short(d.Title), d.ID, i+1, f.Role, f.Filename))
				}
			}
		}
	}
	log.Printf("snapshot %s is in %s", id, output)
}

// recoveryKey reads AFR1-xxxxx-...: 13 groups, each with 4 characters of 5 bits
// and one that only checks the group. The last 4 of the 260 bits are zero.
func recoveryKey(text string) hpke.PrivateKey {
	text = strings.NewReplacer("-", "", " ", "", "O", "0", "I", "1", "L", "1").Replace(strings.ToUpper(strings.TrimSpace(strings.TrimPrefix(text, "\ufeff"))))
	n := new(big.Int)
	for i, c := range strings.TrimPrefix(text, "AFR1") {
		if d := strings.IndexRune("0123456789ABCDEFGHJKMNPQRSTVWXYZ", c); i%5 < 4 && d >= 0 {
			n.Or(n.Lsh(n, 5), big.NewInt(int64(d)))
		}
	}
	return must(kem.NewPrivateKey(n.Rsh(n, 4).FillBytes(make([]byte, 32))))
}

// openPair finds the key file for the recovery key. It holds the private key of
// the snapshot, sealed with HPKE. It returns the key that checks signatures.
func openPair(id string, recovery hpke.PrivateKey) ed25519.PublicKey {
	sum := sha256.Sum256(append([]byte("aktenfuchs-backup recovery key 1\n"), recovery.PublicKey().Bytes()...))
	name := hex.EncodeToString(sum[:8])
	var slot struct {
		Public  []byte `json:"public"`
		Signing []byte `json:"signing"`
		Sealed  []byte `json:"sealed"`
	}
	must(0, json.Unmarshal(must(os.ReadFile(filepath.Join(folder, "keys", id, name+".json"))), &slot))
	// The id is a hash of both public keys, so nobody can exchange them.
	sum = sha256.Sum256(slices.Concat([]byte("aktenfuchs-backup key pair 1\n"), slot.Public, slot.Signing))
	if hex.EncodeToString(sum[:16]) != id {
		log.Fatal("the key file is forged")
	}
	info := []byte("aktenfuchs-backup key slot 1\n" + id + "\n" + name)
	pair = must(kem.NewPrivateKey(must(hpke.Open(recovery, kdf, aead, info, slot.Sealed))))
	return slot.Signing
}

// read decrypts an object: a header of 27 bytes, the length of the encapsulated
// key in 2 bytes, that key, and pieces of 1 MiB with AES-256-GCM. The nonce is
// the number of the piece and a last byte that is 1 for the last piece.
func read(b blob) []byte {
	raw := must(os.ReadFile(filepath.Join(folder, filepath.FromSlash(b.Name))))
	if len(raw) < 29 || string(raw[:5]) != "AFBK\x01" {
		log.Fatalf("%s is damaged", b.Name)
	}
	n := 29 + int(raw[27])<<8 + int(raw[28])
	recipient := must(hpke.NewRecipient(raw[29:n], pair, kdf, aead, raw[:27]))
	gcm := must(cipher.NewGCM(must(aes.NewCipher(must(recipient.Export("aktenfuchs-backup object key 1", 32))))))
	var plain []byte
	left := raw[n:]
	for i := uint64(0); ; i++ {
		piece := left[:min(len(left), 1<<20+16)]
		left = left[len(piece):]
		nonce := make([]byte, 12)
		for j, v := 10, i; v > 0; j, v = j-1, v>>8 {
			nonce[j] = byte(v)
		}
		if len(left) == 0 {
			nonce[11] = 1
		}
		plain = must(gcm.Open(plain, nonce, piece, nil))
		if len(left) == 0 {
			break
		}
	}
	if b.GZip {
		plain = must(io.ReadAll(must(gzip.NewReader(bytes.NewReader(plain)))))
	}
	if sum := sha256.Sum256(plain); hex.EncodeToString(sum[:]) != b.PlainSHA256 {
		log.Fatalf("%s has a wrong checksum", b.Name)
	}
	return plain
}

func save(b []byte, path ...string) {
	for i, p := range path {
		path[i] = strings.Trim(strings.Map(func(r rune) rune {
			if r < 32 || strings.ContainsRune(`/\:*?"<>|`, r) {
				return '_'
			}
			return r
		}, p), ". ")
	}
	name := filepath.Join(append([]string{output}, path...)...)
	must(0, os.MkdirAll(filepath.Dir(name), 0o700))
	must(0, os.WriteFile(name, b, 0o600))
}

func short(s string) string { return string([]rune(s)[:min(60, len([]rune(s)))]) }

func must[T any](v T, err error) T {
	if err != nil {
		log.Fatal(err)
	}
	return v
}
