package app

import "time"

import (
	"io/fs"
	"net/http"
)

// SPA opens the handler of the user interface to the tests.
func SPA(files fs.FS) http.Handler { return spa(files) }

// SetBodyTimeout shortens the wait for request bodies.
func SetBodyTimeout(a *App, d time.Duration) { a.bodyTimeout = d }
