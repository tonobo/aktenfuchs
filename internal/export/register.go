// Package export writes self-describing exports and reads them back.
//
// An export holds the documents one tenant owns, as normal files in folders by
// year and sender, all their details as JSON, and a page that searches them in
// any browser. It comes as a directory, ZIP files, tar files or ISO images. With
// several volumes each one is complete in itself.
package export

import (
	"os"
	"time"

	"aktenfuchs/internal/app"
)

// Register adds the module to the application.
func Register(a *app.App) error {
	m := &module{app: a, maxInDatabase: maxInDatabase, now: time.Now}
	m.register()
	a.Services.SetExporter(exporter{a})
	c := &cli{out: os.Stdout, err: os.Stderr}
	a.Command(app.Command{Name: "export", Short: "write an export of one or all owners", Run: c.export})
	a.Command(app.Command{Name: "import", Short: "read exports of aktenfuchs back in", Run: c.restore})
	return nil
}
