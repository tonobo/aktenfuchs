package search

import (
	"html"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	snippetLead   = 60  // bytes before the first hit
	snippetLength = 220 // bytes in all
)

var (
	foldUmlauts  = strings.NewReplacer("ä", "ae", "ö", "oe", "ü", "ue", "ß", "ss")
	foldDigraphs = strings.NewReplacer("ae", "a", "oe", "o", "ue", "u")
)

// marker finds the words of a query in a text, in any ending or compound.
type marker struct {
	stems []string
	terms []*regexp.Regexp
}

// mark is a place in a text that answers to one part of the query.
type mark struct{ start, end, what int }

func newMarker(q query) marker {
	var m marker
	for _, w := range q.words {
		for _, part := range append([]string{w.text}, w.parts...) {
			m.stems = append(m.stems, stem(fold(part)))
		}
	}
	for _, t := range slices.Concat(q.phrases, q.exact) {
		if re, err := regexp.Compile(`(?i)` + t.core); err == nil {
			m.terms = append(m.terms, re)
		}
	}
	return m
}

func fold(s string) string {
	return foldDigraphs.Replace(foldUmlauts.Replace(strings.ToLower(s)))
}

func (m marker) find(text string) []mark {
	var out []mark
	for i, re := range m.terms {
		for _, at := range re.FindAllStringIndex(text, -1) {
			before, _ := utf8.DecodeLastRuneInString(text[:at[0]])
			after, _ := utf8.DecodeRuneInString(text[at[1]:])
			if !isWord(before) && !isWord(after) {
				out = append(out, mark{at[0], at[1], -1 - i})
			}
		}
	}
	for _, at := range letters.FindAllStringIndex(text, -1) {
		word := fold(text[at[0]:at[1]])
		for i, s := range m.stems {
			hit := word == s || stem(word) == s
			if len(s) >= 4 {
				hit = hit || strings.HasPrefix(word, s) || strings.HasSuffix(stem(word), s)
			}
			if hit && !slices.ContainsFunc(out, func(o mark) bool { return o.start < at[1] && at[0] < o.end }) {
				out = append(out, mark{at[0], at[1], i})
				break
			}
		}
	}
	slices.SortFunc(out, func(a, b mark) int { return a.start - b.start })
	return out
}

// snippet returns the best part of text as HTML that has nothing but <mark>,
// and how good it is: 0 means that no word of the query is in the text.
func (m marker) snippet(text string) (string, int) {
	text = strings.Join(strings.Fields(strings.ToValidUTF8(text, "")), " ")
	marks := m.find(text)
	start, best := 0, 0
	for i, first := range marks {
		seen := map[int]bool{}
		value := 0
		for _, k := range marks[i:] {
			if k.end > first.start+snippetLength-snippetLead {
				break
			}
			if !seen[k.what] {
				value += 10
				if k.what < 0 {
					value += 40
				}
			} else {
				value++
			}
			seen[k.what] = true
		}
		if value > best {
			start, best = first.start, value
		}
	}
	from := 0
	if start > snippetLead {
		from = start - snippetLead
		if i := strings.IndexByte(text[from:start], ' '); i >= 0 {
			from += i + 1
		} else {
			from = start
		}
	}
	to := len(text)
	if to-from > snippetLength {
		to = from + snippetLength
		if i := strings.LastIndexByte(text[from:to], ' '); i > snippetLead {
			to = from + i
		}
		for to < len(text) && !utf8.RuneStart(text[to]) {
			to--
		}
	}
	var b strings.Builder
	if from > 0 {
		b.WriteString("… ")
	}
	at := from
	for _, k := range marks {
		if k.start < at || k.end > to {
			continue
		}
		b.WriteString(html.EscapeString(text[at:k.start]) + "<mark>" + html.EscapeString(text[k.start:k.end]) + "</mark>")
		at = k.end
	}
	b.WriteString(html.EscapeString(text[at:to]))
	if to < len(text) {
		b.WriteString(" …")
	}
	return b.String(), best
}

func isWord(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }
