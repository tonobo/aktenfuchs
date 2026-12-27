package files

import (
	"archive/zip"
	"compress/flate"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
)

// zipFS finds the files of a ZIP file by their names. Names that lead out of it
// are never found: Open checks them, and nothing is extracted.
type zipFS map[string]*zip.File

func openZIP(f *os.File, size int64) (zipFS, error) {
	r, err := zip.NewReader(f, size)
	if err != nil && !errors.Is(err, zip.ErrInsecurePath) {
		return nil, fmt.Errorf("the ZIP file is damaged or incomplete, its table of contents cannot be read: %w", err)
	}
	z := make(zipFS, len(r.File))
	for _, f := range r.File {
		if strings.HasSuffix(f.Name, "/") || !f.Mode().IsRegular() {
			continue
		}
		if z[f.Name] != nil {
			return nil, fmt.Errorf("the ZIP file has %q twice", f.Name)
		}
		z[f.Name] = f
	}
	return z, nil
}

func (z zipFS) Open(name string) (fs.File, error) {
	f, ok := z[name]
	if !ok || !fs.ValidPath(name) || strings.Contains(name, `\`) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	r, err := f.Open()
	if err != nil {
		return nil, damaged(err)
	}
	return zipFile{r}, nil
}

type zipFile struct{ io.ReadCloser }

func (f zipFile) Read(p []byte) (int, error) {
	n, err := f.ReadCloser.Read(p)
	return n, damaged(err)
}

func (zipFile) Stat() (fs.FileInfo, error) { return nil, errors.ErrUnsupported }

// damaged finds out whether a single file is damaged. The others can still be
// read.
func damaged(err error) error {
	var corrupt flate.CorruptInputError
	if errors.Is(err, zip.ErrChecksum) || errors.Is(err, zip.ErrFormat) || errors.Is(err, io.ErrUnexpectedEOF) || errors.As(err, &corrupt) {
		return ErrChecksum
	}
	return err
}
