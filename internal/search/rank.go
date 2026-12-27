package search

import (
	"cmp"
	"math"
	"slices"
	"strconv"
	"strings"

	"aktenfuchs/internal/model"
)

const (
	maxRanked = 500 // see docs/api.md
	rankBase  = 60  // the usual constant of reciprocal rank fusion

	// Vector search always finds something. A passage counts when it is close
	// and not much farther than the best one.
	minSimilarity = 0.4
	maxBehind     = 0.2
)

// weights of the lists. A list without order counts like the given rank. The
// lists of single words share theirs, see shares.
var weights = map[string]struct {
	weight float64
	rank   int
}{
	inNames: {weight: 1}, inText: {weight: 0.8}, alike: {weight: 0.5}, atEnd: {weight: 0.5, rank: 20},
	inNamesAll: {weight: 1}, inTextAll: {weight: 1.2}, near: {weight: 1}, number: {weight: 1}, listed: {},
}

// ranked is a document found.
type ranked struct {
	id      model.ID
	score   float64
	matched []model.MatchKind
	chunks  []model.ID // best first
	none    bool
	share   float64 // how much of the words it has, from 0 to 1
	strong  bool    // more than a few common words
	date    string
}

// fuse puts the lists together by reciprocal ranks. What was found exactly
// comes before all the rest, and phrases must be there.
// documents is how many there are to choose from.
func fuse(q query, hits []hit, documents int) []ranked {
	docs := map[model.ID]*ranked{}
	found := map[string]map[model.ID]float64{} // list, document, best score
	bestNear := 0.0
	for _, h := range hits {
		if h.list == near {
			bestNear = max(bestNear, h.score)
		}
	}
	exactChunks := map[model.ID][]model.ID{}
	for _, h := range hits {
		if h.list == near && (h.score < minSimilarity || h.score < bestNear-maxBehind) {
			continue
		}
		d := docs[h.document]
		if d == nil {
			d = &ranked{id: h.document, none: h.none, date: h.date}
			docs[h.document] = d
		}
		if found[h.list] == nil {
			found[h.list] = map[model.ID]float64{}
		}
		if strings.HasPrefix(h.list, alike) {
			found[h.list][h.document] += h.score // title and correspondent
		} else {
			found[h.list][h.document] = max(found[h.list][h.document], h.score)
		}
		if strings.HasPrefix(h.list, exactly) || strings.HasPrefix(h.list, quotation) {
			exactChunks[h.document] = append(exactChunks[h.document], h.chunk)
		}
	}
	// The passages for snippets and for the chat: proof of an exact hit, then
	// all words, the meaning, some words.
	for id, chunks := range exactChunks {
		docs[id].chunks = append(docs[id].chunks, chunks...)
	}
	for _, list := range []string{inTextAll, near, inText} {
		mine := slices.DeleteFunc(slices.Clone(hits), func(h hit) bool { return h.chunk == "" || !strings.HasPrefix(h.list, list) })
		slices.SortStableFunc(mine, func(a, b hit) int { return cmp.Compare(b.score, a.score) })
		for _, h := range mine {
			if _, ok := found[h.list][h.document]; ok {
				docs[h.document].chunks = append(docs[h.document].chunks, h.chunk)
			}
		}
	}

	share := shares(len(q.words), found, documents)
	for i, part := range share {
		for id, d := range docs {
			if hasWord(found, i, id) {
				d.share += part
			}
		}
	}
	for list, scores := range found {
		exact, phrase := strings.HasPrefix(list, exactly), strings.HasPrefix(list, quotation)
		kind := model.MatchText
		switch {
		case exact, phrase:
			kind = model.MatchExact
		case list == near:
			kind = model.MatchVector
		}
		w, part := weights[list], 1.0
		if name := strings.TrimRight(list, "0123456789"); name != list && !exact && !phrase {
			i, _ := strconv.Atoi(list[len(name):])
			w, part = weights[name], share[i]
		}
		order := make([]float64, 0, len(scores))
		for _, s := range scores {
			order = append(order, s)
		}
		slices.SortFunc(order, func(a, b float64) int { return cmp.Compare(b, a) })
		ranks := make(map[float64]int, len(order)) // equals share a rank
		for i, s := range order {
			if ranks[s] == 0 {
				ranks[s] = i + 1
			}
		}
		for id, s := range scores {
			d := docs[id]
			if !slices.Contains(d.matched, kind) {
				d.matched = append(d.matched, kind)
			}
			d.strong = d.strong || exact || phrase || list == number || list == listed || d.share >= 0.5
			if exact {
				d.score++
				continue
			}
			rank := w.rank
			if rank == 0 {
				rank = ranks[s]
			}
			d.score += part * w.weight / float64(rankBase+rank)
		}
	}

	out := make([]ranked, 0, len(docs))
	for id, d := range docs {
		missing := false
		for i := range q.phrases {
			if _, ok := found[quotation+strconv.Itoa(i)][id]; !ok {
				missing = true
			}
		}
		if missing {
			continue
		}
		slices.Sort(d.matched)
		seen := map[model.ID]bool{"": true}
		d.chunks = slices.DeleteFunc(d.chunks, func(c model.ID) bool { was := seen[c]; seen[c] = true; return was })
		out = append(out, *d)
	}
	slices.SortFunc(out, func(a, b ranked) int {
		return cmp.Or(cmp.Compare(b.score, a.score), cmp.Compare(b.date, a.date), cmp.Compare(b.id, a.id))
	})
	return out[:min(len(out), maxRanked)]
}

// shares says how much each word counts: in "Müller Rechnung" the name says
// more than the word that half of the documents have, and a word that nobody
// has says nothing. The sum is 1.
func shares(words int, found map[string]map[model.ID]float64, documents int) []float64 {
	out := make([]float64, words)
	sum := 0.0
	for i := range out {
		n := 0
		for _, list := range []string{inNames, inText, atEnd} {
			n = max(n, len(found[list+strconv.Itoa(i)]))
		}
		n = max(n, min(1, len(found[alike+strconv.Itoa(i)])))
		if n > 0 {
			out[i] = math.Log(1 + float64(max(documents, 1))/float64(n))
		}
		sum += out[i]
	}
	for i := range out {
		if sum > 0 {
			out[i] /= sum
		}
	}
	return out
}

func hasWord(found map[string]map[model.ID]float64, i int, id model.ID) bool {
	for _, list := range []string{inNames, inText, atEnd, alike} {
		if _, ok := found[list+strconv.Itoa(i)][id]; ok {
			return true
		}
	}
	return false
}
