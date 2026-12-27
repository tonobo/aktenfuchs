package export

import (
	"archive/tar"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"

	"aktenfuchs/internal/export/names"
	"aktenfuchs/internal/iso9660"
)

// filename is safe in every file system and in export_volumes.
func (p *plan) filename(v *volume) string {
	name := "aktenfuchs-" + cmp.Or(names.Cut(p.owner.Name, 24), string(p.owner.ID[:8])) + "-" + p.createdAt.Format("2006-01-02")
	if len(p.volumes) > 1 {
		name += fmt.Sprintf("-%dof%d", v.n, len(p.volumes))
	}
	if p.byYear && v.from != "" {
		name += "-" + v.from
	}
	return name + "." + p.format
}

func (p *plan) image(ctx context.Context, v *volume) (*iso9660.Image, error) {
	im := iso9660.New(fmt.Sprintf("AF_%s_%d", p.createdAt.Format("20060102"), v.n), p.createdAt)
	for _, e := range v.entries {
		err := im.Add(iso9660.File{Path: e.path, Size: e.size, ModTime: e.at, Open: func() (io.ReadCloser, error) { return e.open(ctx) }})
		if errors.Is(err, iso9660.ErrFileTooLarge) { // without its path, which has the title
			return nil, fmt.Errorf("%w: %d bytes, use tar instead", iso9660.ErrFileTooLarge, e.size)
		}
		if err != nil {
			return nil, err
		}
	}
	return im, nil
}

// write streams a volume as ZIP, tar or ISO.
func (p *plan) write(ctx context.Context, v *volume, w io.Writer) error {
	if p.format == formatISO {
		im, err := p.image(ctx, v)
		if err != nil {
			return err
		}
		_, err = im.WriteTo(w)
		return err
	}
	if p.format == formatZIP {
		return writeZIP(ctx, v.entries, w)
	}
	t := tar.NewWriter(w)
	for _, e := range v.entries {
		if err := t.WriteHeader(&tar.Header{Name: e.path, Mode: 0o600, Size: e.size, ModTime: e.at.Truncate(1e9), Typeflag: tar.TypeReg, Format: tar.FormatUSTAR}); err != nil {
			return err
		}
		if err := e.copy(ctx, t); err != nil {
			return err
		}
	}
	return t.Close()
}

// copy writes the content. Its errors end up in the list of jobs, so they do
// not name the path, which has the title.
func (e entry) copy(ctx context.Context, w io.Writer) error {
	r, err := e.open(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = r.Close() }()
	_, err = io.Copy(w, r)
	return err
}

// writeFile writes a volume to dir under its final name only when it is
// complete.
func (p *plan) writeFile(ctx context.Context, v *volume, dir string) (err error) {
	name := filepath.Join(dir, p.filename(v))
	f, err := os.OpenFile(name+".partial", os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = os.Remove(f.Name())
		}
	}()
	err = p.write(ctx, v, f)
	if err == nil {
		err = f.Sync()
	}
	if err == nil {
		var st os.FileInfo
		if st, err = f.Stat(); err == nil {
			v.size = st.Size() // a ZIP file is smaller than planned
		}
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), name)
}

// writeDir writes the volume as plain files into dir, which must be new or
// empty: an older export must not mix with this one.
func (p *plan) writeDir(ctx context.Context, v *volume, dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if have, err := os.ReadDir(dir); err != nil || len(have) > 0 {
		return errors.Join(err, fmt.Errorf("%s is not empty", dir))
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	for _, e := range v.entries {
		if err := root.MkdirAll(path.Dir(e.path), 0o700); err != nil {
			return err
		}
		f, err := root.OpenFile(e.path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		if err := errors.Join(e.copy(ctx, f), f.Close()); err != nil {
			return err
		}
		if err := root.Chtimes(e.path, e.at, e.at); err != nil {
			return err
		}
	}
	return nil
}
