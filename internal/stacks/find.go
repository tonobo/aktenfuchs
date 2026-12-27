// Package stacks finds single scanned pages that are one document, and their
// order. It only compares what is there: no AI, no database.
//
// A wrong join is worse than a missed one, since nobody looks for it. So a stack
// is sure only if the pages say themselves where they belong, or if several
// signs agree, and never if one speaks against it.
package stacks

import (
	"cmp"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"aktenfuchs/internal/model"
)

const (
	maxPages  = 40               // of a stack
	together  = 10 * time.Minute // between two pages of one sitting at the scanner
	maxShared = 12               // documents with the same number: more is a customer number, not a letter
	edgeLines = 4                // at the top and the bottom, where page numbers are

	pointsPages = 4 // "2 of 3" follows "1 of 3"
	pointsID    = 3 // the same rare number
	pointsText  = 2 // a sentence goes on
	pointsName  = 2 // scan_1, scan_2
	pointsTime  = 1
	pointsFrom  = 1 // same sender and date

	maybe = 4 // points between two pages to propose them
	sure  = 6 // to join without asking
	clear = 3 // more than for any other page that is left over
)

// Doc is a document that may be a part.
type Doc struct {
	ID     model.ID
	Name   string // of the file
	Added  time.Time
	Sender string
	Date   model.Date
	Texts  []string // by page
}

// Stack is documents that belong together, in order.
type Stack struct {
	IDs     []model.ID
	Sure    bool
	Missing []int // printed page numbers that nobody has
}

type doc struct {
	Doc
	first, last mark // printed numbers of the first and last page
	base        string
	number      int // in the file name, -1 without
	ids         map[string]bool
	opens       bool // begins like a letter
	closes      bool // ends like one
	head, tail  string
}

// mark is a printed page number, 0 if there is none.
type mark struct{ n, of int }

var (
	pageOf    = regexp.MustCompile(`(?i)\b(?:seite|page|blatt)[ :]*(\d{1,3})[ ]*(?:von|of|/|aus)[ ]*(\d{1,3})\b`)
	pageOnly  = regexp.MustCompile(`(?i)^\W*(?:seite|page|blatt)[ :]*(\d{1,3})\W*$`)
	bareOf    = regexp.MustCompile(`^\W*(\d{1,3})[ ]*(?:/|von|of)[ ]*(\d{1,3})\W*$`)
	bare      = regexp.MustCompile(`^[-–—][ ]*(\d{1,3})[ ]*[-–—]$`)
	numbered  = regexp.MustCompile(`^(.*?)[ _.()-]*(\d{1,6})\)?$`)
	reference = regexp.MustCompile(`[\p{L}\d][\p{L}\d./-]{4,}[\p{L}\d]`)
	dateLike  = regexp.MustCompile(`^\d{1,4}[./-]\d{1,2}[./-]\d{1,4}$`)
	greeting  = regexp.MustCompile(`(?im)^\s*(?:sehr geehrte|liebe[rs]? |guten tag|hallo |dear )`)
	farewell  = regexp.MustCompile(`(?im)^\s*(?:mit freundlichen gr|freundliche gr|viele gr|yours |kind regards|best regards)`)
)

// Find returns the stacks among documents of one tenant. No document is in two.
func Find(list []Doc) []Stack {
	docs := make([]*doc, 0, len(list))
	seen := map[string]int{}
	for _, d := range list {
		x := read(d)
		for id := range x.ids {
			seen[id]++
		}
		docs = append(docs, x)
	}
	// The same documents give the same stacks, in whatever order they come.
	slices.SortFunc(docs, func(a, b *doc) int {
		return cmp.Or(a.Added.Compare(b.Added), cmp.Compare(a.base, b.base), cmp.Compare(a.number, b.number), cmp.Compare(a.ID, b.ID))
	})
	for _, d := range docs {
		for id := range d.ids {
			if seen[id] < 2 || seen[id] > maxShared {
				delete(d.ids, id)
			}
		}
	}

	type pair struct {
		a, b   *doc
		points int
		sure   bool
	}
	var pairs []pair
	for _, near := range candidates(docs) {
		a, b := near[0], near[1]
		ab, ba := follows(a, b), follows(b, a)
		if ba > ab {
			a, b, ab = b, a, ba
		}
		if ab >= maybe {
			pairs = append(pairs, pair{a, b, ab, ab >= sure && linked(a, b)})
		}
	}
	// The best first, between equal ones by the order of the documents.
	slices.SortStableFunc(pairs, func(x, y pair) int { return cmp.Compare(y.points, x.points) })

	next, before := map[*doc]pair{}, map[*doc]pair{}
	start := func(d *doc) *doc {
		for p, ok := before[d]; ok; p, ok = before[d] {
			d = p.a
		}
		return d
	}
	chain := func(d *doc) (c []*doc) {
		for c = []*doc{d}; ; c = append(c, d) {
			p, ok := next[d]
			if !ok {
				return c
			}
			d = p.b
		}
	}
	for _, p := range pairs {
		_, taken := next[p.a]
		_, led := before[p.b]
		if taken || led || start(p.a) == p.b {
			continue
		}
		if whole := append(chain(start(p.a)), chain(p.b)...); len(whole) > maxPages || !agrees(whole) {
			continue
		}
		next[p.a], before[p.b] = p, p
	}

	// Two letters of the same length, scanned one through the other: a page that is
	// left over, or has no sure place either, fits nearly as well.
	weak := func(c []*doc) bool {
		return slices.ContainsFunc(c, func(d *doc) bool { p, ok := next[d]; return ok && !p.sure })
	}
	unclear := map[*doc]bool{} // by the first page
	for _, p := range pairs {
		for _, o := range []struct {
			link pair
			ok   bool
			odd  *doc
		}{{next[p.a], next[p.a].b != nil, p.b}, {before[p.b], before[p.b].a != nil, p.a}} {
			if o.ok && o.link != p && o.link.points-p.points < clear {
				if c := chain(start(o.odd)); len(c) == 1 || len(missing(c)) > 0 || weak(c) {
					unclear[start(o.link.a)] = true
				}
			}
		}
	}

	var out []Stack
	for _, d := range docs {
		if _, inside := before[d]; inside {
			continue
		}
		c := chain(d)
		if len(c) < 2 {
			continue
		}
		s := Stack{Sure: !unclear[d] && !weak(c)}
		for _, x := range c {
			s.IDs = append(s.IDs, x.ID)
		}
		if s.Missing = missing(c); len(s.Missing) > 0 {
			s.Sure = false
		}
		out = append(out, s)
	}
	return out
}

func read(d Doc) *doc {
	x := &doc{Doc: d, number: -1, ids: map[string]bool{}}
	if len(d.Texts) > 0 {
		x.first, x.last = printed(d.Texts[0]), printed(d.Texts[len(d.Texts)-1])
		x.head, x.tail = d.Texts[0], d.Texts[len(d.Texts)-1]
	}
	name := strings.ToLower(d.Name)
	if i := strings.LastIndexByte(name, '.'); i > 0 {
		name = name[:i]
	}
	if m := numbered.FindStringSubmatch(name); m != nil {
		x.base = m[1]
		x.number, _ = strconv.Atoi(m[2])
	}
	for _, text := range d.Texts {
		for _, w := range reference.FindAllString(text, -1) {
			if digits(w) >= 5 && !dateLike.MatchString(w) {
				x.ids[strings.ToLower(w)] = true
			}
		}
		x.opens = x.opens || greeting.MatchString(text)
		x.closes = x.closes || farewell.MatchString(text)
	}
	return x
}

func digits(s string) (n int) {
	for _, r := range s {
		if unicode.IsDigit(r) {
			n++
		}
	}
	return n
}

func lines(text string) (out []string) {
	for l := range strings.Lines(text) {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

// printed finds the page number at the edges of a page. A number without "of"
// counts only if it stands alone.
func printed(text string) mark {
	all := lines(text)
	edge := all
	if len(all) > 2*edgeLines {
		edge = slices.Concat(all[:edgeLines], all[len(all)-edgeLines:])
	}
	for _, re := range []*regexp.Regexp{pageOf, bareOf, pageOnly, bare} {
		for _, l := range edge {
			m := re.FindStringSubmatch(l)
			if m == nil {
				continue
			}
			var p mark
			p.n, _ = strconv.Atoi(m[1])
			if len(m) > 2 {
				p.of, _ = strconv.Atoi(m[2])
			}
			if p.n > 0 && (p.of == 0 || p.n <= p.of) {
				return p
			}
		}
	}
	return mark{}
}

// candidates are pairs that are worth a look: neighbours by name or by time, and
// those with the same rare number.
func candidates(docs []*doc) (out [][2]*doc) {
	have := map[[2]*doc]bool{}
	add := func(a, b *doc) {
		if a != b && !have[[2]*doc{a, b}] && !have[[2]*doc{b, a}] {
			have[[2]*doc{a, b}] = true
			out = append(out, [2]*doc{a, b})
		}
	}
	const reach = 6
	near := func(sorted []*doc, ok func(a, b *doc) bool) {
		for i, a := range sorted {
			for _, b := range sorted[i+1 : min(len(sorted), i+1+reach)] {
				if ok(a, b) {
					add(a, b)
				}
			}
		}
	}
	named := slices.DeleteFunc(slices.Clone(docs), func(d *doc) bool { return d.number < 0 })
	slices.SortStableFunc(named, func(a, b *doc) int {
		return cmp.Or(cmp.Compare(a.base, b.base), cmp.Compare(a.number, b.number))
	})
	near(named, func(a, b *doc) bool { return a.base == b.base })
	timed := slices.Clone(docs)
	slices.SortStableFunc(timed, func(a, b *doc) int { return a.Added.Compare(b.Added) })
	near(timed, func(a, b *doc) bool { return b.Added.Sub(a.Added) <= together })

	byID := map[string][]*doc{}
	for _, d := range docs {
		for id := range d.ids {
			byID[id] = append(byID[id], d)
		}
	}
	for _, d := range docs { // not over the map: the order has to be the same every time
		for _, id := range slices.Sorted(keys(d.ids)) {
			for _, o := range byID[id] {
				add(d, o)
			}
		}
	}
	return out
}

func keys(m map[string]bool) func(yield func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// follows says how much speaks for b being what comes after a. 0 if something
// speaks against it.
func follows(a, b *doc) (points int) {
	switch {
	case b.first.n == 1, a.last.of > 0 && a.last.n == a.last.of: // b begins, or a is complete
		return 0
	case a.last.of > 0 && b.first.of > 0 && a.last.of != b.first.of:
		return 0
	case a.last.n > 0 && b.first.n > 0 && b.first.n <= a.last.n:
		return 0
	case b.opens && !a.opens && b.first.n == 0, b.opens && a.opens: // the next letter
		return 0
	case a.closes && a.last.n == 0 && b.first.n == 0 && !shares(a, b): // the letter has ended
		return 0
	case otherDates(a, b) && !counted(a, b): // the bill of the next month
		return 0
	case a.Sender != "" && b.Sender != "" && !strings.EqualFold(a.Sender, b.Sender) && !shares(a, b):
		return 0
	}
	if counted(a, b) {
		points += pointsPages
		if a.last.of == 0 { // "2" follows "1" in every pile
			points--
		}
	}
	if shares(a, b) {
		points += pointsID
	}
	if goesOn(a.tail, b.head) {
		points += pointsText
	}
	if a.number >= 0 && a.base == b.base && b.number == a.number+1 {
		points += pointsName
	}
	if gap := b.Added.Sub(a.Added); gap >= 0 && gap <= together {
		points += pointsTime
	}
	if a.Sender != "" && strings.EqualFold(a.Sender, b.Sender) && a.Date != "" && a.Date == b.Date {
		points += pointsFrom
	}
	return points
}

// linked is true if the pages say themselves that one follows the other. A shared
// number can be that of a customer or a phone, and names only tell the order of
// the scanner: many bills in a row have both.
func linked(a, b *doc) bool {
	return !otherDates(a, b) && (counted(a, b) || goesOn(a.tail, b.head) && shares(a, b))
}

func counted(a, b *doc) bool { return a.last.n > 0 && b.first.n == a.last.n+1 }

func otherDates(a, b *doc) bool { return a.Date != "" && b.Date != "" && a.Date != b.Date }

func shares(a, b *doc) bool {
	for id := range a.ids {
		if b.ids[id] {
			return true
		}
	}
	return false
}

// goesOn is true if a sentence runs over from one page to the next. Page numbers
// and the like are at the edges, so the line next to them counts.
func goesOn(tail, head string) bool {
	words := func(l string) bool { return len(strings.Fields(l)) >= 4 && printed(l) == (mark{}) }
	end, begin := lines(tail), lines(head)
	slices.Reverse(end)
	i, j := slices.IndexFunc(end, words), slices.IndexFunc(begin, words)
	if i < 0 || j < 0 || i >= edgeLines || j >= edgeLines {
		return false
	}
	last, _ := lastRune(end[i])
	first := []rune(begin[j])[0]
	return (unicode.IsLetter(last) || last == ',' || last == '-') && unicode.IsLower(first)
}

func lastRune(s string) (rune, bool) {
	r := []rune(s)
	if len(r) == 0 {
		return 0, false
	}
	return r[len(r)-1], true
}

// agrees looks at a stack as a whole: page numbers rise, all totals are the same,
// and there is one beginning and one sender.
func agrees(c []*doc) bool {
	n, of, sender := 0, 0, ""
	for i, d := range c {
		if i > 0 && (d.first.n == 1 || d.opens && c[0].opens) {
			return false
		}
		for _, m := range []mark{d.first, d.last} {
			if m.of > 0 && of > 0 && m.of != of || m.n > 0 && m.n < n {
				return false
			}
			of, n = max(of, m.of), max(n, m.n)
		}
		if i > 0 && d.first.n > 0 && d.first.n == c[i-1].last.n {
			return false
		}
		if d.Sender != "" {
			if sender != "" && !strings.EqualFold(sender, d.Sender) && !shares(c[i-1], d) {
				return false
			}
			sender = d.Sender
		}
	}
	return true
}

func missing(c []*doc) (out []int) {
	have, last := map[int]bool{}, 0
	for _, d := range c {
		if d.first.n == 0 || d.last.n == 0 {
			return nil // nobody can say
		}
		for n := d.first.n; n <= d.last.n; n++ {
			have[n] = true
		}
		last = max(last, d.last.n, d.last.of)
	}
	for n := 1; n <= last; n++ {
		if !have[n] {
			out = append(out, n)
		}
	}
	return out
}
