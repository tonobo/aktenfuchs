package search

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/metrics"
	"aktenfuchs/internal/model"
)

const (
	defaultLimit = 50
	maxSnippets  = 3
	perDocument  = 2    // passages for the chat
	passageRunes = 4000 // of one passage
)

// cursor is the position in the ranking. The second page follows the first one
// only if both know the meaning, or both do not.
type cursor struct {
	Offset int  `json:"o"`
	Near   bool `json:"v"`
}

// passage is a chunk with the pages it stands on.
type passage struct {
	id       model.ID
	document model.ID
	from, to int
	text     string
	mail     bool       // of the mail that the document came with
	pages    []pageText // if there are several
}

type pageText struct {
	n    int
	text string
}

// Search implements app.Searcher.
func (s *service) Search(ctx context.Context, r model.SearchRequest) (model.SearchResponse, error) {
	start := time.Now()
	out, err := s.search(ctx, r)
	kind := "page"
	if r.Passages {
		kind = "tool"
	}
	s.count(ctx, kind, out.Degraded, len(out.Items), err)
	if err == nil {
		metrics.Since(s.app.Metrics.SearchDuration, start)
	}
	return out, err
}

// count notes the end of a search. One that a person has given up is none.
func (s *service) count(ctx context.Context, kind string, degraded bool, found int, err error) {
	result := metrics.OK
	switch {
	case ctx.Err() != nil:
		return
	case err != nil:
		result = metrics.Error
	case degraded:
		result = "degraded"
	case found == 0:
		result = "empty"
	}
	s.app.Metrics.Searches.WithLabelValues(kind, result).Inc()
}

func (s *service) phase(name string, start time.Time) {
	metrics.Since(s.app.Metrics.SearchPhase.WithLabelValues(name), start)
}

func (s *service) search(ctx context.Context, r model.SearchRequest) (model.SearchResponse, error) {
	var out model.SearchResponse
	at := cursor{Near: true}
	if r.Cursor != "" {
		b, err := base64.RawURLEncoding.DecodeString(r.Cursor)
		if err != nil || json.Unmarshal(b, &at) != nil || at.Offset < 0 || at.Offset > maxRanked {
			return out, httpx.ErrBadRequest.With("The cursor is not valid.")
		}
	}
	limit := min(cmp.Or(max(r.Limit, 0), defaultLimit), maxRanked)
	q := parse(r.Query, !r.NoPeriod, s.now())
	if r.Filter.From != "" || r.Filter.To != "" {
		q.from, q.to, q.year = "", "", "" // chosen dates win
	} else {
		out.Interpreted = model.Interpreted{From: q.from, To: q.to, PeriodText: q.periodText}
	}
	for _, p := range q.phrases {
		out.Interpreted.Phrases = append(out.Interpreted.Phrases, p.text)
	}

	wait := func() ([]float32, error) { return nil, nil }
	if q.meaning != "" && at.Near {
		patience := s.patience
		if r.Passages {
			patience = s.chatPatience
		}
		wait = s.embed(ctx, q.meaning, r.QueryDocs, r.QueryMails, patience)
	}
	var hits []hit
	var documents int
	start := time.Now()
	err := s.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) (err error) {
		hits, documents, err = findText(ctx, tx, q, r.Filter)
		return err
	})
	if err != nil {
		return out, err
	}
	s.phase("text", start)
	start = time.Now()
	vector, err := wait()
	if ctx.Err() != nil {
		return out, ctx.Err()
	}
	if q.meaning != "" && vector == nil {
		reason := model.DegradedProvider
		if at.Near {
			reason = degradedReason(err)
			s.app.Metrics.SearchDegraded.WithLabelValues(degradedWhy(err)).Inc()
		}
		out.Degraded, out.DegradedReason = true, &reason
	}

	if q.meaning != "" && at.Near {
		s.phase("embed", start)
	}

	var page []ranked
	var passages []passage
	err = s.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if vector != nil && documents > 0 {
			start := time.Now()
			more, err := findNear(ctx, tx, q, r.Filter, vector, documents)
			s.phase("near", start)
			if err != nil {
				return err
			}
			hits = append(hits, more...)
		}
		if r.ExcludeNoAI {
			if hits, err = withoutMails(ctx, tx, hits); err != nil {
				return err
			}
		}
		found := fuse(q, hits, documents)
		if r.ExcludeNoAI {
			found, out.ExcludedNoAI = withoutNone(found, at.Offset+limit)
		}
		out.Total = len(found)
		page = found[min(at.Offset, len(found)):min(at.Offset+limit, len(found))]
		if next := at.Offset + limit; next < len(found) {
			out.NextCursor = httpx.EncodeCursor(cursor{next, vector != nil || q.meaning == ""})
		}
		start = time.Now()
		passages, err = loadPassages(ctx, tx, page, r.Passages)
		return err
	})
	if err != nil {
		return out, err
	}
	if len(page) == 0 {
		return out, nil
	}
	ids := make([]model.ID, len(page))
	for i, d := range page {
		ids[i] = d.id
	}
	docs, err := s.app.Services.Documents().ByIDs(ctx, ids)
	if err != nil {
		return out, err
	}
	s.phase("load", start)
	m := newMarker(q)
	for _, d := range page {
		i := slices.IndexFunc(docs, func(x model.Document) bool { return x.ID == d.id })
		if i < 0 || (r.ExcludeNoAI && docs[i].AIPolicy != model.AIStandard) {
			continue // changed a moment ago
		}
		h := model.SearchHit{Document: docs[i], Score: d.score, Matched: d.matched}
		mine := slices.DeleteFunc(slices.Clone(passages), func(p passage) bool { return p.document != d.id })
		if r.Passages {
			for _, p := range mine {
				out.Passages = append(out.Passages, model.Passage{DocumentID: d.id, Title: docs[i].Title, PageFrom: p.from, PageTo: p.to, Text: clip(p.text, passageRunes), Mail: p.mail})
			}
		} else {
			h.Snippets = snippets(m, mine)
		}
		out.Items = append(out.Items, h)
	}
	return out, nil
}

// withoutNone drops the documents without AI and counts those that would have
// been among the first n results and really fit.
func withoutNone(found []ranked, n int) (rest []ranked, excluded int) {
	for _, d := range found {
		switch {
		case !d.none:
			rest = append(rest, d)
		case d.strong && len(rest) < n:
			excluded++
		}
	}
	return rest, excluded
}

// withoutMails drops the passages of mails that are closed to the AI because a
// document that came with them is without AI.
func withoutMails(ctx context.Context, tx pgx.Tx, hits []hit) ([]hit, error) {
	var ids []model.ID
	for _, h := range hits {
		if h.chunk != "" {
			ids = append(ids, h.chunk)
		}
	}
	rows, err := tx.Query(ctx, `select id from chunks where id = any ($1::uuid[]) and owner_only and app_mail_closed(document_id)`, ids)
	if err != nil {
		return nil, err
	}
	closed, err := pgx.CollectRows(rows, pgx.RowTo[model.ID])
	return slices.DeleteFunc(hits, func(h hit) bool { return h.chunk != "" && slices.Contains(closed, h.chunk) }), err
}

// loadPassages reads the best chunks of each document. For the chat a document
// that was found by its name gets its beginning.
func loadPassages(ctx context.Context, tx pgx.Tx, page []ranked, chat bool) ([]passage, error) {
	n := maxSnippets
	if chat {
		n = perDocument
	}
	var ids, bare []model.ID
	for _, d := range page {
		ids = append(ids, d.chunks[:min(len(d.chunks), n)]...)
		if chat && len(d.chunks) == 0 {
			bare = append(bare, d.id)
		}
	}
	if len(ids)+len(bare) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `select c.id, c.document_id, c.page_from, c.page_to, c.text, c.owner_only from chunks c
		where c.id = any ($1::uuid[]) and (not $3 or not c.owner_only or not app_mail_closed(c.document_id))
		union all (select distinct on (c.document_id) c.id, c.document_id, c.page_from, c.page_to, c.text, c.owner_only from chunks c
			where c.document_id = any ($2::uuid[]) and (not c.owner_only or not app_mail_closed(c.document_id)) order by c.document_id, c.idx)`, ids, bare, chat)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (p passage, err error) {
		return p, r.Scan(&p.id, &p.document, &p.from, &p.to, &p.text, &p.mail)
	})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(out, func(a, b passage) int { return slices.Index(ids, a.id) - slices.Index(ids, b.id) })
	if chat {
		return out, nil
	}
	// A chunk can cross pages; the viewer wants the one with the words.
	rows, err = tx.Query(ctx, `select c.id, p.n, p.text from chunks c join pages p on p.document_id = c.document_id and p.n between c.page_from and c.page_to
		where c.id = any ($1::uuid[]) and c.page_to > c.page_from order by p.n`, ids)
	if err != nil {
		return nil, err
	}
	var id model.ID
	var pt pageText
	_, err = pgx.ForEachRow(rows, []any{&id, &pt.n, &pt.text}, func() error {
		i := slices.IndexFunc(out, func(p passage) bool { return p.id == id })
		if i >= 0 {
			out[i].pages = append(out[i].pages, pt)
		}
		return nil
	})
	return out, err
}

func snippets(m marker, passages []passage) []model.Snippet {
	var out []model.Snippet
	blank := true
	for _, p := range passages {
		s := model.Snippet{Page: p.from}
		var value int
		s.HTML, value = m.snippet(p.text)
		if value > 0 {
			best := 0
			for _, pt := range p.pages {
				if h, v := m.snippet(pt.text); v > best {
					s, best = model.Snippet{Page: pt.n, HTML: h}, v
				}
			}
		}
		if value == 0 && len(out) > 0 || s.HTML == "" || slices.ContainsFunc(out, func(o model.Snippet) bool { return o.HTML == s.HTML }) {
			continue
		}
		if value > 0 && blank {
			out, blank = nil, false // better than the start of a passage without the words
		}
		out = append(out, s)
	}
	return out
}
