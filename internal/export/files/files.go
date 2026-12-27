// Package files reads the files of an export: what restores documents and what
// repairs single files of the database both need.
package files

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"

	"aktenfuchs/internal/export/names"
)

const (
	// Format is what the manifest says about itself.
	Format = "aktenfuchs-export"

	// Manifest lists the files of an export, Metadata is in the directory of
	// each document.
	Manifest = "manifest.json"
	Metadata = names.Metadata

	// MaxHTML is the largest rendered page that is sealed.
	MaxHTML = 64 << 20

	maxJSON = 256 << 20

	// Within aktenfuchs a rendered mail is served with this policy. Opened from
	// a disc it has to bring its own.
	seal = `<meta http-equiv="Content-Security-Policy" content="default-src 'none'; style-src 'unsafe-inline'; img-src data:">`
)

// ErrChecksum means that a file in the export is not what was written.
var ErrChecksum = errors.New("the file is damaged: its checksum does not match")

// File is a stored file within an export.
type File struct {
	Path   string
	SHA256 string // as stored in the database
	Size   int64  // as stored; nothing more is read
	Sealed bool   // see Seal
}

// PathOf returns the path of a file. In version 1 of the format metadata.json
// only had its name, and the file was in the directory of its document.
func PathOf(dir, name, path string) string {
	if path != "" {
		return path
	}
	return dir + "/" + name
}

// Open opens a directory, a ZIP file or a tar file for reading. The files stay
// where they are. Paths that lead out of the export cannot be opened.
func Open(name string) (fs.FS, func(), error) {
	st, err := os.Stat(name)
	if err != nil {
		return nil, nil, err
	}
	if st.IsDir() {
		root, err := os.OpenRoot(name) // no path in the export leads out of it
		if err != nil {
			return nil, nil, err
		}
		return root.FS(), func() { _ = root.Close() }, nil
	}
	f, err := os.Open(name)
	if err != nil {
		return nil, nil, err
	}
	magic := make([]byte, 2)
	if _, err := f.ReadAt(magic, 0); err == nil && string(magic) == "PK" {
		z, err := openZIP(f, st.Size())
		if err != nil {
			_ = f.Close()
			return nil, nil, fmt.Errorf("%s: %w", name, err)
		}
		return z, func() { _ = f.Close() }, nil
	}
	t := tarFS{}
	for r, in := tar.NewReader(f), f; ; {
		h, err := r.Next()
		if errors.Is(err, io.EOF) {
			return t, func() { _ = f.Close() }, nil
		}
		if err != nil {
			_ = f.Close()
			return nil, nil, fmt.Errorf("%s is no directory, ZIP or tar file (extract an ISO image first, e.g. with bsdtar -xf): %w", name, err)
		}
		at, err := in.Seek(0, io.SeekCurrent)
		if err != nil {
			_ = f.Close()
			return nil, nil, err
		}
		if h.Typeflag == tar.TypeReg {
			t[path.Clean(h.Name)] = io.NewSectionReader(f, at, h.Size)
		}
	}
}

// tarFS finds files in an uncompressed tar file without extracting it. It only
// opens files.
type tarFS map[string]*io.SectionReader

type tarFile struct {
	*io.SectionReader
}

func (t tarFS) Open(name string) (fs.File, error) {
	r, ok := t[name]
	if !ok || !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	return tarFile{io.NewSectionReader(r, 0, r.Size())}, nil
}

func (tarFile) Stat() (fs.FileInfo, error) { return nil, errors.ErrUnsupported }
func (tarFile) Close() error               { return nil }

// ReadJSON decodes a file of the export, and checks it if sum is known.
func ReadJSON(source fs.FS, name, sum string, v any) error {
	f, err := source.Open(name)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, maxJSON))
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	if sum != "" && Checksum(b) != sum {
		return fmt.Errorf("%s: %w", name, ErrChecksum)
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

// Checksum is the SHA-256 of b in hex.
func Checksum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// Read hands over the content of a file as it was in the database and checks it.
// Whatever use does with it counts only if there is no error.
func Read(source fs.FS, f File, use func(io.Reader) error) error {
	name := path.Base(f.Path)
	if !fs.ValidPath(f.Path) || strings.HasSuffix(f.Path, "/") || strings.Contains(f.Path, `\`) {
		return fmt.Errorf("bad file name %q", f.Path)
	}
	in, err := source.Open(f.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%s: %w", name, fs.ErrNotExist)
	}
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	content := io.LimitReader(in, f.Size+1) // one more, so that the checksum shows it
	if f.Sealed {
		b, err := io.ReadAll(io.LimitReader(in, MaxHTML+int64(len(seal))))
		if err != nil {
			return err
		}
		content = bytes.NewReader(bytes.Replace(b, []byte(seal), nil, 1))
	}
	h := sha256.New()
	if err := use(io.TeeReader(content, h)); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	if hex.EncodeToString(h.Sum(nil)) != f.SHA256 {
		return fmt.Errorf("%s: %w", name, ErrChecksum)
	}
	return nil
}

// Seal puts the policy into a rendered page. Read takes it out.
func Seal(b []byte) []byte {
	at := 0
	if i := bytes.Index(bytes.ToLower(b[:min(len(b), 4096)]), []byte("<head>")); i >= 0 {
		at = i + len("<head>")
	}
	return bytes.Join([][]byte{b[:at], []byte(seal), b[at:]}, nil)
}
