// Package stats aggregates facts for the statistics and the chat.
package stats

import "aktenfuchs/internal/app"

// Register adds the module to the application.
func Register(a *app.App) error {
	s := &Service{db: a.DB}
	a.Services.SetFacts(s)
	a.Handle("GET /stats", s.stats)
	a.Handle("GET /stats/spending", s.spending)
	a.Handle("GET /stats/filing", s.filing)
	a.Handle("GET /stats/fips", s.fips)
	a.Handle("GET /stats/documents", s.documents)
	return nil
}
