package files

import (
	"fmt"
	"io"
	"io/fs"
)

// Archive finds single files of an export by their checksum.
type Archive struct {
	source    fs.FS
	close     func()
	files     map[string]File
	documents []string // directories whose metadata.json was not read yet
}

// OpenArchive opens the directory, ZIP or tar file of an export.
func OpenArchive(name string) (*Archive, error) {
	source, done, err := Open(name)
	if err != nil {
		return nil, err
	}
	var m struct {
		Format string `json:"format"`
		Files  []struct {
			Path   string `json:"path"`
			Size   int64  `json:"size"`
			SHA256 string `json:"sha256"`
		} `json:"files"`
		Documents []struct {
			Path string `json:"path"`
		} `json:"documents"`
	}
	if err = ReadJSON(source, Manifest, "", &m); err == nil && m.Format != Format {
		err = fmt.Errorf("%s: this is not an export of aktenfuchs", Manifest)
	}
	if err != nil {
		done()
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	a := &Archive{source: source, close: done, files: make(map[string]File, len(m.Files))}
	for _, f := range m.Files {
		a.files[f.SHA256] = File{Path: f.Path, SHA256: f.SHA256, Size: f.Size}
	}
	for _, d := range m.Documents {
		a.documents = append(a.documents, d.Path)
	}
	return a, nil
}

// Close closes the export.
func (a *Archive) Close() { a.close() }

// Find returns the file that has this checksum in the database.
func (a *Archive) Find(sum string) (File, bool) {
	if f, ok := a.files[sum]; ok {
		return f, true
	}
	// A rendered page has another checksum in the export. Only metadata.json
	// knows the one of the database.
	for _, dir := range a.documents {
		var m struct {
			Files []struct {
				Role   string `json:"role"`
				Path   string `json:"path"`
				Name   string `json:"name"`
				SHA256 string `json:"sha256"`
			} `json:"files"`
		}
		if ReadJSON(a.source, dir+"/"+Metadata, "", &m) != nil {
			continue // damaged, too
		}
		for _, f := range m.Files {
			if _, known := a.files[f.SHA256]; !known && f.Role == "rendered" {
				a.files[f.SHA256] = File{Path: PathOf(dir, f.Name, f.Path), SHA256: f.SHA256, Sealed: true}
			}
		}
	}
	a.documents = nil
	f, ok := a.files[sum]
	return f, ok
}

// Read is like the function Read.
func (a *Archive) Read(f File, use func(io.Reader) error) error { return Read(a.source, f, use) }
