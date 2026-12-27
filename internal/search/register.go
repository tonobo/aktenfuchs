// Package search finds documents by words, exact values and meaning.
//
// The query is taken apart in Go (parse), Postgres makes one list per way to
// find something (findText, findNear), and fuse puts the lists together.
// Results never wait long for the embedding of the query: without it the search
// is degraded, not broken.
package search

import (
	"net/http"
	"strings"
	"time"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
)

type service struct {
	app          *app.App
	vectors      vectors
	now          func() time.Time
	patience     time.Duration
	chatPatience time.Duration
}

// Register adds the module to the application.
func Register(a *app.App) error {
	s := &service{app: a, now: time.Now, patience: patience, chatPatience: chatPatience}
	a.Services.SetSearcher(s)
	a.Handle("GET /search", s.handleSearch)
	a.Handle("GET /search/quick", s.handleQuick)
	return nil
}

func (s *service) handleSearch(w http.ResponseWriter, r *http.Request) error {
	filter, err := httpx.DocumentFilter(r)
	if err != nil {
		return err
	}
	limit, err := httpx.Limit(r)
	if err != nil {
		return err
	}
	q := r.URL.Query()
	if strings.TrimSpace(q.Get("q")) == "" {
		return httpx.JSON(w, http.StatusOK, model.SearchResult{})
	}
	result, err := s.Search(r.Context(), model.SearchRequest{
		Query: q.Get("q"), Filter: filter, Limit: limit, Cursor: q.Get("cursor"), NoPeriod: q.Get("noPeriod") == "1",
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, result.SearchResult)
}
