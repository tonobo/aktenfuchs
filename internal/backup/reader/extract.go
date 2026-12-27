package reader

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"aktenfuchs/internal/backup/format"
	"aktenfuchs/internal/export/names"
	"aktenfuchs/internal/model"
)

const trashDir = "trash"

// Filter says which documents to extract. Empty fields mean all.
type Filter struct {
	Tenant   string // name or id
	Year     string
	Document string // id
	Text     string // in title, sender or category
	Trash    bool   // also what is in the trash
}

// Match reports whether a document is wanted.
func (f Filter) Match(d format.Document) bool {
	text := strings.ToLower(d.Title + "\n" + d.Sender + "\n" + d.Category)
	return (f.Tenant == "" || strings.EqualFold(f.Tenant, d.Tenant) || f.Tenant == d.TenantID) &&
		(f.Year == "" || strings.HasPrefix(day(d), f.Year+"-")) &&
		(f.Document == "" || f.Document == d.ID) &&
		(f.Text == "" || strings.Contains(text, strings.ToLower(f.Text))) &&
		(f.Trash || f.Document != "" || !trashed(d))
}

func trashed(d format.Document) bool { return d.Status == string(model.StatusTrashed) }

// day is the date that decides about the folder, as in an export.
func day(d format.Document) string {
	if len(d.Date) == len("2006-01-02") {
		return d.Date
	}
	return d.Added
}

// Extracted is the result of Extract.
type Extracted struct {
	Documents, Files int
	Bytes            int64
	Problems         []string
}

// folder is where the documents of a tenant go. What is in the trash has names
// of its own, so that the others have the same names as in an export.
type folder struct {
	dir          string
	names, trash *names.Namer
}

type folders struct {
	byTenant map[string]*folder
	taken    map[string]bool
}

func (f *folders) of(d format.Document) *folder {
	if t := f.byTenant[d.TenantID]; t != nil {
		return t
	}
	t := &folder{dir: names.Cut(d.Tenant, names.Normal.Title), names: names.New(names.Normal), trash: names.New(names.Normal)}
	if t.dir == "" || f.taken[strings.ToLower(t.dir)] {
		t.dir = strings.Trim(t.dir+"-"+d.TenantID[max(0, len(d.TenantID)-6):], "-")
	}
	f.taken[strings.ToLower(t.dir)] = true
	f.byTenant[d.TenantID] = t
	return t
}

// Extract writes documents under the names a readable export has, in a folder
// for every tenant. create gets paths with slashes. A damaged file is a
// problem, and the others are still written.
func (s Snapshot) Extract(ctx context.Context, c format.Contents, f Filter, create func(path string) (io.WriteCloser, error)) (r Extracted, err error) {
	all := folders{map[string]*folder{}, map[string]bool{}}
	err = s.Documents(ctx, c, func(d format.Document) error {
		t := all.of(d)
		dir, namer := t.dir+"/", t.names
		if trashed(d) {
			dir, namer = dir+trashDir+"/", t.trash
		}
		// Every document takes its name, so that a part has the names of the whole.
		place := namer.Place(model.ID(d.ID), model.Date(day(d)), d.Sender, d.Title)
		if !f.Match(d) {
			return nil
		}
		r.Documents++
		files := make([]names.File, len(d.Files))
		for i, file := range d.Files {
			files[i] = names.File{Role: model.FileRole(file.Role), Filename: file.Filename, MIME: file.MIME, SHA256: file.Blob.PlainSHA256, Protection: model.Protection(file.Protection)}
		}
		done := map[string]bool{}
		for i, path := range place.Paths(files) {
			if path = dir + path; done[path] {
				continue
			}
			done[path] = true
			n, err := s.write(ctx, d.Files[i].Blob, path, create)
			switch {
			case errors.Is(err, format.ErrDamaged) || errors.Is(err, ErrMissing):
				r.Problems = append(r.Problems, fmt.Sprintf("%s: %v", path, err))
				continue
			case err != nil:
				return err
			case d.Files[i].Damaged:
				r.Problems = append(r.Problems, path+": the file was damaged already when it was backed up")
			}
			r.Files++
			r.Bytes += n
		}
		return writeJSON(d, dir+place.Details()+"/"+names.Metadata, create)
	})
	return r, err
}

func writeJSON(d format.Document, path string, create func(string) (io.WriteCloser, error)) error {
	b, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return err
	}
	w, err := create(path)
	if err != nil {
		return err
	}
	_, err = w.Write(append(b, '\n'))
	return errors.Join(err, w.Close())
}

func (s Snapshot) write(ctx context.Context, b format.Blob, path string, create func(string) (io.WriteCloser, error)) (n int64, err error) {
	in, err := s.Open(ctx, b)
	if err != nil {
		return 0, err
	}
	defer func() { _ = in.Close() }()
	w, err := create(path)
	if err != nil {
		return 0, err
	}
	n, err = io.Copy(w, in)
	return n, errors.Join(err, w.Close())
}

// Archives writes the readable exports of a yearly archive: ZIP files for each
// tenant.
func (s Snapshot) Archives(ctx context.Context, c format.Contents, tenant string, create func(path string) (io.WriteCloser, error)) (r Extracted, err error) {
	for _, a := range c.Archives {
		if tenant != "" && !strings.EqualFold(tenant, a.Tenant) && tenant != a.TenantID {
			continue
		}
		n, err := s.write(ctx, a.Blob, a.Filename, create)
		if errors.Is(err, format.ErrDamaged) || errors.Is(err, ErrMissing) {
			r.Problems = append(r.Problems, fmt.Sprintf("%s: %v", a.Filename, err))
			continue
		}
		if err != nil {
			return r, err
		}
		r.Files++
		r.Documents += a.Documents
		r.Bytes += n
	}
	return r, nil
}
