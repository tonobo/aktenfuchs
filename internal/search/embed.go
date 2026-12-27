package search

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/metrics"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/tenancy"
)

const (
	patience     = 1200 * time.Millisecond // of a person who waits for results
	chatPatience = 5 * time.Second         // the answer takes longer anyway
	embedLimit   = 15 * time.Second        // for the request itself
	cacheSize    = 500
	cacheTime    = 30 * time.Minute
)

// vectors remembers the embeddings of recent searches, so that paging and
// going back cost nothing and always rank alike.
type vectors struct {
	mu      sync.Mutex
	entries map[vectorKey]vectorEntry
}

type vectorKey struct {
	user model.ID
	text string
}

type vectorEntry struct {
	vector []float32
	at     time.Time
}

func (v *vectors) get(k vectorKey) []float32 {
	v.mu.Lock()
	defer v.mu.Unlock()
	if e, ok := v.entries[k]; ok && time.Since(e.at) < cacheTime {
		return e.vector
	}
	return nil
}

func (v *vectors) put(k vectorKey, vector []float32) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.entries == nil {
		v.entries = map[vectorKey]vectorEntry{}
	}
	if len(v.entries) >= cacheSize {
		oldest := vectorKey{}
		for k, e := range v.entries {
			if o, ok := v.entries[oldest]; !ok || e.at.Before(o.at) {
				oldest = k
			}
		}
		delete(v.entries, oldest)
	}
	v.entries[k] = vectorEntry{vector, time.Now()}
}

// embed starts to embed text and returns a function that waits for the result.
// If that takes too long the search goes on without it, and the vector is kept
// for the next time. docs are the documents the text was derived from.
func (s *service) embed(ctx context.Context, text string, docs, mails []model.ID, patience time.Duration) (wait func() ([]float32, error)) {
	actor, _ := tenancy.For(ctx)
	key := vectorKey{actor.UserID, strings.ToLower(text)}
	if v := s.vectors.get(key); v != nil {
		s.app.Metrics.SearchVectors.WithLabelValues("hit").Inc()
		return func() ([]float32, error) { return v, nil }
	}
	s.app.Metrics.SearchVectors.WithLabelValues("miss").Inc()
	type result struct {
		vector []float32
		err    error
	}
	done := make(chan result, 1)
	call, cancel := context.WithTimeout(context.WithoutCancel(ctx), embedLimit)
	detach := context.AfterFunc(ctx, cancel) // the person typed on or left
	go func() {
		defer cancel()
		has, err := s.app.HasAI(call)
		if err == nil && has {
			err = s.spend(call)
		}
		if err != nil {
			done <- result{err: err}
			return
		}
		r, err := s.app.Services.AI().Embed(call, model.EmbedRequest{Texts: []string{text},
			Scope: model.AIScope{Docs: docs, NoDocuments: len(docs) == 0, Mails: mails}})
		if err == nil && len(r.Vectors) != 1 {
			err = errors.New("search: want one vector")
		}
		if err != nil {
			done <- result{err: err}
			return
		}
		s.vectors.put(key, r.Vectors[0])
		done <- result{vector: r.Vectors[0]}
	}()
	timer := time.NewTimer(patience)
	return func() ([]float32, error) {
		defer timer.Stop()
		select {
		case r := <-done:
			detach()
			return r.vector, r.err
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timer.C:
			detach()
			return nil, context.DeadlineExceeded
		}
	}
}

func degradedReason(err error) string {
	if errors.Is(err, app.ErrUnavailable) {
		return model.DegradedNotConfigured
	}
	if errors.Is(err, app.ErrAINoMeaning) {
		return model.DegradedNoMeaning
	}
	switch app.AIWaits(err) {
	case app.WaitsNotAllowed:
		return model.DegradedNotAllowed
	case app.WaitsCap, app.WaitsCapTotal:
		return model.DegradedCap
	case app.WaitsOwnCap, app.WaitsOwnOff, app.WaitsOwnStopped:
		return model.DegradedOwn
	}
	return model.DegradedProvider
}

// degradedWhy is the same in more detail, for the metrics.
func degradedWhy(err error) string {
	switch {
	case errors.Is(err, app.ErrUnavailable):
		return "not_configured"
	case errors.Is(err, app.ErrAINoMeaning):
		return "no_meaning"
	case errors.Is(err, errTooMany):
		return "limit"
	case errors.Is(err, context.DeadlineExceeded):
		return metrics.Timeout
	}
	return "provider"
}
