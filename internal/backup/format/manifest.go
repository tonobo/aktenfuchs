package format

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"aktenfuchs/internal/backup/keys"
)

// Where things are, below the prefix of a target.
const (
	ObjectDir   = "objects/"
	SnapshotDir = "snapshots/"
	KeyDir      = "keys/"
	TestDir     = "test/"

	manifestLine  = "aktenfuchs-backup-manifest-1"
	manifestLimit = 8 << 20
	idTime        = "20060102T150405Z"
)

// Object is a stored object in its encrypted form.
type Object struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// Blob is an object with what is in it. Checksum and size of the plain form
// belong to the content before compression.
type Blob struct {
	Object
	PlainSize   int64  `json:"plainSize"`
	PlainSHA256 string `json:"plainSha256"`
	GZip        bool   `json:"gzip,omitempty"`
}

// Ref names another manifest.
type Ref struct {
	ID     string `json:"id"`
	SHA256 string `json:"sha256"`
}

// Manifest is the part of a snapshot that can be read without a recovery key. It
// is written last, so a snapshot with a manifest is complete.
type Manifest struct {
	ID        string    `json:"id"`
	CreatedAt time.Time `json:"createdAt"`
	App       string    `json:"app"`
	Schema    string    `json:"schema"` // last migration
	Pair      string    `json:"pair"`
	Yearly    bool      `json:"yearly,omitempty"`
	Previous  *Ref      `json:"previous,omitempty"`
	// Kept are the older snapshots that must still be there.
	Kept []Ref `json:"kept"`
	// Objects are lists of all objects of the snapshot, one JSON object a line.
	Objects     []Object `json:"objects"`
	ObjectCount int      `json:"objectCount"`
	Bytes       int64    `json:"bytes"`
	Contents    Blob     `json:"contents"`
}

// Contents is the encrypted list of what a snapshot has.
type Contents struct {
	Address string `json:"address"` // of the installation
	// SecretKey is AKTENFUCHS_SECRET_KEY, in base64 as in the settings.
	SecretKey string `json:"secretKey"`
	// Proof shows the server that somebody has decrypted this snapshot.
	Proof      string      `json:"proof"`
	Migrations []Migration `json:"migrations"`
	Tables     []Table     `json:"tables"`
	Files      []Blob      `json:"files"`     // lists of File
	Documents  []Blob      `json:"documents"` // lists of Document, in the order of arrival
	Archives   []Archive   `json:"archives"`
	Totals     Totals      `json:"totals"`
}

type Totals struct {
	Documents int `json:"documents"`
	Files     int `json:"files"`
	Damaged   int `json:"damaged"`
}

type Migration struct {
	Name     string `json:"name"`
	Checksum string `json:"checksum"`
}

// Table is a table as CSV files with a header, as COPY of Postgres writes them.
type Table struct {
	Name    string   `json:"name"`
	Columns []string `json:"columns"`
	Rows    int64    `json:"rows"`
	Parts   []Blob   `json:"parts"`
}

// File is a stored file. A damaged one had another content than its checksum
// says when it was backed up; the content is kept as it was.
type File struct {
	SHA256  string `json:"sha256"`
	Damaged bool   `json:"damaged,omitempty"`
	Blob    Blob   `json:"blob"`
}

// Document is a line of the index. It is enough to find a document and to open
// its files without reading anything else.
type Document struct {
	ID       string         `json:"id"`
	TenantID string         `json:"tenantId"`
	Tenant   string         `json:"tenant"`
	Title    string         `json:"title"`
	Date     string         `json:"date,omitempty"` // on the document
	AddedAt  time.Time      `json:"addedAt"`
	Added    string         `json:"added"` // the day it arrived, for the people there
	Sender   string         `json:"sender,omitempty"`
	Category string         `json:"category,omitempty"`
	Status   string         `json:"status"`
	Files    []DocumentFile `json:"files"`
}

type DocumentFile struct {
	Role     string `json:"role"`
	Version  int    `json:"version"`
	Filename string `json:"filename,omitempty"`
	MIME     string `json:"mime"`
	Damaged  bool   `json:"damaged,omitempty"`
	// Protection of an original: "password" or "restricted".
	Protection string `json:"protection,omitempty"`
	Blob       Blob   `json:"blob"`
}

// Archive is a readable export of a yearly archive: a ZIP file.
type Archive struct {
	TenantID  string `json:"tenantId"`
	Tenant    string `json:"tenant"`
	Filename  string `json:"filename"`
	Documents int    `json:"documents"`
	Damaged   int    `json:"damaged,omitempty"`
	Blob      Blob   `json:"blob"`
}

// NewObjectName returns a random name: it must not tell what is in the object.
func NewObjectName() string { return ObjectDir + randomHex(16) }

// NewSnapshotID has the time in front, so that names sort.
func NewSnapshotID(at time.Time) string { return IDTime(at) + "-" + randomHex(4) }

// IDTime is how the id of a snapshot of this moment begins.
func IDTime(at time.Time) string { return at.UTC().Format(idTime) }

// SnapshotTime returns when the snapshot with this id was made.
func SnapshotTime(id string) (time.Time, error) {
	at, _, _ := strings.Cut(id, "-")
	return time.Parse(idTime, at)
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b) // never fails
	return hex.EncodeToString(b)
}

// ManifestName is where the manifest of a snapshot is.
func ManifestName(id string) string { return SnapshotDir + id }

// SlotName is where a key file is.
func SlotName(pair, recovery string) string { return KeyDir + pair + "/" + recovery + ".json" }

// Sign writes a manifest: a line with key pair and signature, then the JSON.
func Sign(m Manifest, key ed25519.PrivateKey) ([]byte, error) {
	body, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	sig := ed25519.Sign(key, signed(body))
	return append(fmt.Appendf(nil, "%s %s %s\n", manifestLine, m.Pair, base64.StdEncoding.EncodeToString(sig)), body...), nil
}

func signed(body []byte) []byte { return append([]byte(manifestLine+"\n"), body...) }

// ManifestPair returns the key pair that a manifest names, to find the key that
// Verify needs.
func ManifestPair(b []byte) (string, error) {
	line, _, ok := bytes.Cut(b, []byte("\n"))
	f := strings.Fields(string(line))
	if !ok || len(f) != 3 || !strings.HasPrefix(f[0], manifestLine[:len(manifestLine)-1]) {
		return "", ErrDamaged
	}
	if f[0] != manifestLine {
		return "", ErrFormat
	}
	return f[1], nil
}

// Verify checks the signature of the manifest with the given id and reads it.
func Verify(b []byte, id string, by keys.Public) (Manifest, error) {
	var m Manifest
	pair, err := ManifestPair(b)
	if err != nil {
		return m, err
	}
	line, body, _ := bytes.Cut(b, []byte("\n"))
	sig, err := base64.StdEncoding.DecodeString(strings.Fields(string(line))[2])
	if err != nil || !ed25519.Verify(by.Signing, signed(body), sig) {
		return m, fmt.Errorf("%w: the signature of the snapshot is wrong", ErrDamaged)
	}
	if err := json.Unmarshal(body, &m); err != nil || m.Pair != pair || m.Pair != by.ID() || m.ID != id {
		return m, fmt.Errorf("%w: the snapshot has another name than its manifest", ErrDamaged)
	}
	return m, nil
}

// ReadManifest reads the bytes of a manifest, within a limit.
func ReadManifest(r io.Reader) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, manifestLimit+1))
	if err == nil && len(b) > manifestLimit {
		err = ErrDamaged
	}
	return b, err
}

// Checksum is SHA-256 in hex.
func Checksum(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Open returns the plain content of an object and checks all of it: encrypted
// size and checksum, encryption, plain size and checksum. Read to io.EOF.
func Open(pair keys.Pair, b Blob, object io.Reader) (io.Reader, error) {
	r, err := Decrypt(pair, Checked(object, b.Size, b.SHA256))
	if err != nil {
		return nil, err
	}
	if b.GZip {
		z, err := gzip.NewReader(r)
		if err != nil {
			return nil, damaged(err)
		}
		r = unzipped{z}
	}
	return Checked(r, b.PlainSize, b.PlainSHA256), nil
}

type unzipped struct{ z *gzip.Reader }

func (u unzipped) Read(p []byte) (int, error) {
	n, err := u.z.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		err = damaged(err)
	}
	return n, err
}

func damaged(err error) error {
	if errors.Is(err, gzip.ErrHeader) || errors.Is(err, gzip.ErrChecksum) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
		return fmt.Errorf("%w: wrong compression", ErrDamaged)
	}
	return err
}

// Lines reads a list with one JSON value a line.
func Lines[T any](r io.Reader, fn func(T) error) error {
	in := bufio.NewReaderSize(r, 64<<10)
	for {
		line, err := in.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			var v T
			if jerr := json.Unmarshal(line, &v); jerr != nil {
				if err != nil && !errors.Is(err, io.EOF) {
					return err
				}
				return fmt.Errorf("%w: a list cannot be read", ErrDamaged)
			}
			if ferr := fn(v); ferr != nil {
				return ferr
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}
