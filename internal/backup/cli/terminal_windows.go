package cli

import (
	"os"

	"golang.org/x/sys/windows"
)

// terminal reports whether f is a console, and how to hide what is typed.
func terminal(f *os.File) (bool, func() func()) {
	h := windows.Handle(f.Fd())
	var old uint32
	if err := windows.GetConsoleMode(h, &old); err != nil {
		return false, nil
	}
	return true, func() func() {
		_ = windows.SetConsoleMode(h, old&^windows.ENABLE_ECHO_INPUT|windows.ENABLE_LINE_INPUT|windows.ENABLE_PROCESSED_INPUT)
		return func() { _ = windows.SetConsoleMode(h, old) }
	}
}
