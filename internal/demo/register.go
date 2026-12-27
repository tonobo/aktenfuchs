// Package demo runs a complete instance with an invented family: its own
// database, a fake AI provider and documents that go through the real ways in.
// Nothing leaves the machine, and nothing is kept.
package demo

import (
	"aktenfuchs/internal/app"
)

// Register adds the module to the application.
func Register(a *app.App) error {
	a.Command(app.Command{
		Name:     "demo",
		Short:    "start a demo with invented data (--database, --info)",
		NoConfig: true,
		Run:      run,
	})
	return nil
}
