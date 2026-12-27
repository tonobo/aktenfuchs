// Package scratch gives each server process a directory of its own for temporary
// files, and removes what killed ones have left: whole documents, some of them
// without their password.
package scratch

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

const (
	prefix = "aktenfuchs-work-"
	// before there were directories, and never in use for that long
	oldFiles = "aktenfuchs-ingest-*"
	oldAge   = 48 * time.Hour
)

// Open makes the directory below base and removes those that nobody uses. The
// lock on a directory ends with its process, however that ends.
func Open(base string) (dir string, done func(), err error) {
	clean(base)
	for range 10 {
		if dir, err = os.MkdirTemp(base, prefix); err != nil {
			return "", nil, fmt.Errorf("directory for temporary files: %w", err)
		}
		f, err := lock(dir)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.EWOULDBLOCK) {
				continue // another process that starts right now took it for an old one
			}
			return "", nil, errors.Join(fmt.Errorf("lock %s: %w", dir, err), os.RemoveAll(dir))
		}
		if _, err := os.Stat(dir); err != nil {
			_ = f.Close()
			continue
		}
		return dir, func() {
			_ = os.RemoveAll(dir)
			_ = f.Close()
		}, nil
	}
	return "", nil, errors.New("no directory for temporary files")
}

func lock(dir string) (*os.File, error) {
	f, err := os.Open(dir) //nolint:gosec // our own directory
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil { //nolint:gosec // a small number
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

// clean does what it can: a directory of another user is not ours to remove.
func clean(base string) {
	dirs, _ := filepath.Glob(filepath.Join(base, prefix+"*"))
	for _, dir := range dirs {
		if f, err := lock(dir); err == nil {
			_ = os.RemoveAll(dir)
			_ = f.Close()
		}
	}
	files, _ := filepath.Glob(filepath.Join(base, oldFiles))
	for _, name := range files {
		if i, err := os.Lstat(name); err == nil && i.Mode().IsRegular() && time.Since(i.ModTime()) > oldAge {
			_ = os.Remove(name)
		}
	}
}
