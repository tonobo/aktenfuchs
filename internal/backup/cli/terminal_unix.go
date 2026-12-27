//go:build linux || darwin

package cli

import (
	"os"

	"golang.org/x/sys/unix"
)

// terminal reports whether f is a terminal, and how to hide what is typed.
func terminal(f *os.File) (bool, func() func()) {
	fd := int(f.Fd()) //nolint:gosec // a file descriptor is small
	old, err := unix.IoctlGetTermios(fd, getTermios)
	if err != nil {
		return false, nil
	}
	return true, func() func() {
		quiet := *old
		quiet.Lflag &^= unix.ECHO
		quiet.Lflag |= unix.ICANON | unix.ISIG
		_ = unix.IoctlSetTermios(fd, setTermios, &quiet)
		return func() { _ = unix.IoctlSetTermios(fd, setTermios, old) }
	}
}
