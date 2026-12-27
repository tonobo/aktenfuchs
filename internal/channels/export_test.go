package channels

import (
	"aktenfuchs/internal/app"
	"aktenfuchs/internal/mail"
)

// RegisterWith is Register with another resolver, so that tests ask nobody.
func RegisterWith(dns mail.Resolver) func(*app.App) error {
	return func(a *app.App) error { return register(a, dns) }
}
