// Package paperless imports from paperless-ngx.
//
// It reads an export made by the document_exporter of paperless-ngx, never
// paperless itself, and changes nothing there. A mapping file says who owns
// what, which tags stay behind and which documents must never go to an AI
// provider.
package paperless

import (
	"os"

	"aktenfuchs/internal/app"
)

// Register adds the module to the application.
func Register(a *app.App) error {
	c := &cli{out: os.Stdout, err: os.Stderr, sleep: sleep}
	a.Command(app.Command{Name: "import-paperless", Short: "import a paperless-ngx export", Run: c.run})
	return nil
}
