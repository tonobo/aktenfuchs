// Package mcp lets other AI assistants search and read documents through the
// Model Context Protocol, and manages the tokens they use.
//
// The assistant is an external provider: it has the rights of the user, but
// documents without AI do not exist for it, and it can change nothing.
package mcp

import (
	"net/http"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/mcp/oauth"
	"aktenfuchs/internal/tenancy"
)

type service struct{ app *app.App }

// Register adds the module to the application.
func Register(a *app.App) error {
	s := &service{a}
	apps := oauth.New(a)
	apps.Register()
	// Whatever the person may do, here nothing but documents can be read.
	token := app.BearerToken(func(w http.ResponseWriter, r *http.Request) (tenancy.Actor, error) {
		actor, err := apps.Actor(w, r)
		return actor.Reader(), err
	})
	// Whoever has the token may ask from everywhere: a browser never adds it by
	// itself, so there is nothing a foreign page could abuse.
	a.Handle("POST /mcp", s.post, app.Absolute(), app.CrossOrigin(), token)
	a.Handle("GET /mcp", s.noStream, app.Absolute(), token)
	a.Handle("DELETE /mcp", s.noStream, app.Absolute(), app.CrossOrigin(), token)
	a.Handle("GET /api-tokens", s.listTokens)
	a.Handle("POST /api-tokens", s.createToken)
	a.Handle("POST /api-tokens/{id}/enable", s.wakeToken)
	a.Handle("DELETE /api-tokens/{id}", s.deleteToken)
	return nil
}
