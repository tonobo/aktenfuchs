// Package dir reads a local copy of a backup, such as one on a USB disk. It
// cannot write.
package dir

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"aktenfuchs/internal/backup/format"
	"aktenfuchs/internal/backup/target"
)

const deepest = 6 // folders above the backup

// Dir is a folder with the folders keys, objects and snapshots.
type Dir struct{ root *os.Root }

// Open finds the backup in a folder or in one below it, since copies often have
// the folder names of the bucket.
func Open(path string) (*Dir, error) {
	var found []string
	err := filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(path, p)
		if err != nil {
			return err
		}
		switch {
		case d.Name()+"/" == format.SnapshotDir:
			found = append(found, filepath.Dir(p))
			return filepath.SkipDir
		case d.Name()+"/" == format.ObjectDir || strings.Count(filepath.ToSlash(rel), "/") > deepest:
			return filepath.SkipDir
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	switch len(found) {
	case 0:
		return nil, fmt.Errorf("%s has no backup: there is no folder %q", path, strings.TrimSuffix(format.SnapshotDir, "/"))
	case 1:
		r, err := os.OpenRoot(found[0])
		return &Dir{r}, err
	}
	return nil, fmt.Errorf("%s has more than one backup; choose one of %s", path, strings.Join(found, ", "))
}

// List implements target.Target. Every file has one version.
func (d *Dir) List(ctx context.Context, prefix string, fn func(target.Version) error) error {
	if name := strings.TrimSuffix(prefix, "/"); name == prefix { // one object
		info, err := d.root.Stat(filepath.FromSlash(name))
		if err == nil && info.Mode().IsRegular() {
			return fn(version(name, info))
		}
	}
	top, _, _ := strings.Cut(prefix, "/")
	err := fs.WalkDir(d.root.FS(), top, func(p string, e fs.DirEntry, err error) error {
		if err = errors.Join(err, ctx.Err()); err != nil {
			return err
		}
		if e.IsDir() || !strings.HasPrefix(p, prefix) {
			return nil
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		return fn(version(p, info))
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

func version(name string, info fs.FileInfo) target.Version {
	return target.Version{Name: name, Size: info.Size(), At: info.ModTime().UTC()}
}

// Get implements target.Target.
func (d *Dir) Get(_ context.Context, name, _ string) (io.ReadCloser, error) {
	f, err := d.root.Open(filepath.FromSlash(name))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%s: %w", name, target.ErrNotFound)
	}
	return f, err
}

// Put implements target.Target.
func (d *Dir) Put(context.Context, string, io.Reader, time.Time) (target.Version, error) {
	return target.Version{}, target.ErrUnsupported
}

// Lock implements target.Target.
func (d *Dir) Lock(context.Context, string, string, time.Time) error { return target.ErrUnsupported }

// Locked implements target.Target.
func (d *Dir) Locked(context.Context, string, string) (time.Time, error) { return time.Time{}, nil }

// Hide implements target.Target.
func (d *Dir) Hide(context.Context, string) error { return target.ErrUnsupported }
