// Package channels manages the ways documents come in: the settings of a
// channel, its test and the start of a scan. Packages mail, watch and escl do
// the work; feed has what they share. These four belong together, so this one
// imports the others.
package channels

import (
	"net"

	"aktenfuchs/docs"
	"aktenfuchs/internal/app"
	"aktenfuchs/internal/channels/feed"
	"aktenfuchs/internal/mail"
)

// Register adds the module to the application.
func Register(a *app.App) error { return register(a, net.DefaultResolver) }

func register(a *app.App, dns mail.Resolver) error {
	smtp, err := feed.PublicSMTP(a.Config)
	if err != nil {
		return err
	}
	m := &module{app: a, smtp: smtp, dns: dns, looks: feed.NewThrottle(looksPerMin, limitWindow), tries: feed.NewThrottle(triesPerWindow, limitWindow), changes: feed.NewThrottle(changesPerWindow, limitWindow)}
	a.Handle("GET /channels", m.list)
	a.Handle("POST /channels", m.create)
	a.Handle("GET /channels/guide", m.guide(docs.ScanToMail))
	a.Handle("GET /channels/{id}", m.get)
	a.Handle("PATCH /channels/{id}", m.update)
	a.Handle("DELETE /channels/{id}", m.remove)
	a.Handle("POST /channels/{id}/test", m.test)
	a.Handle("POST /channels/{id}/scan", m.scan)

	m.registerChoose()
	a.Handle("GET /channels/{id}/folders", m.folders)
	a.Handle("POST /channels/{id}/folders", m.createFolder)
	a.Handle("GET /mailboxes", m.ways)
	a.Handle("GET /mailboxes/guide", m.guide(docs.Mailboxes))
	a.Handle("POST /mailboxes/find", m.find)
	a.Handle("POST /mailboxes/login", m.login)
	a.Handle("POST /mailboxes/sign-in", m.signIn)
	a.Handle("POST /mailboxes/server", m.server)
	a.Handle("GET /mailboxes/callback", m.callback, app.Public())
	a.Handle("GET /mailboxes/client", m.client, app.Public())
	a.Handle("GET /mailboxes/{id}", m.showLogin)
	a.Handle("GET /mailboxes/{id}/accounts", m.accounts)
	a.Handle("POST /mailboxes/{id}/channels", m.connect)
	a.Handle("GET /mailboxes/{id}/folders", m.folders)
	a.Handle("POST /mailboxes/{id}/folders", m.createFolder)
	a.Handle("POST /mailboxes/{id}/preview", m.preview)
	return nil
}
