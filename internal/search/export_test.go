package search

import (
	"time"

	"aktenfuchs/internal/app"
)

// SetPatience changes how long a search waits for the embedding of the query.
func SetPatience(a *app.App, d time.Duration) {
	s := a.Services.Searcher().(*service)
	s.patience, s.chatPatience = d, d
}

// SetNow fixes the day.
func SetNow(a *app.App, t time.Time) {
	a.Services.Searcher().(*service).now = func() time.Time { return t }
}
