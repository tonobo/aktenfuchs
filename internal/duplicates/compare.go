// Package duplicates finds documents that are in an archive twice, for example
// once as a mail attachment and once as a scan, and proposes them. A person
// decides, and can take it back.
//
// The bills of a sender look almost alike every month, so how much two texts
// have in common only makes them worth a look. What decides is what they do not
// have in common: one other number, or one other word that is no misreading,
// and they are two documents. A missed duplicate harms nobody.
package duplicates

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"aktenfuchs/internal/model"
)

const (
	minWords   = 12 // different ones; with fewer there is nothing to compare
	maxRun     = 7  // pieces that a reader may have made of one word or number, as in an IBAN
	minDigits  = 4  // of a number that says which document it is
	minFigures = 25 // different ones that two tables have in common
	phoneReach = 5  // numbers after "Tel."
	ibanReach  = 6
)

// Doc is what is compared of a document.
type Doc struct {
	ID    model.ID
	Pages int      // of the file, 0 if unknown
	Texts []string // by page
	Date  model.Date
	Facts map[string]string // key to normalized value
}

// Verdict says whether two documents are the same paper.
type Verdict struct {
	Same bool
	Why  string // the reason against it, for tests
	Only [2][]string
}

type class int

const (
	plain    class = iota
	number         // has digits: every single one counts
	telling        // a word that changes the meaning: every single one counts
	phone          // of the letterhead, often misread and never what differs
	ibanPart       // has a check sum, so that one other digit is a misreading
)

type token struct {
	raw, key string
	class    class
	page     int
}

func (t token) capital() bool { r, _ := utf8.DecodeRuneInString(t.raw); return !unicode.IsLower(r) }

type text struct {
	tokens []token
	count  map[string]int
	sheets int // pages with something on them
	pages  int
}

// tellingWords by their key. Months, small numbers and what turns a bill into
// something else.
var tellingWords = func() map[string]bool {
	m := map[string]bool{}
	for w := range strings.FieldsSeq(`zwei drei vier fünf sechs sieben acht neun zehn elf zwölf fünfzehn zwanzig dreißig sechzig neunzig hundert
		two three four five six seven eight nine ten eleven twelve fifteen twenty thirty sixty ninety hundred
		januar februar märz april mai juni juli august september oktober november dezember january february march may june july october december
		jan feb mär mrz apr jun jul aug sep sept okt oct nov dez dec quartal
		montag dienstag mittwoch donnerstag freitag samstag sonntag
		nicht kein keine keinen keiner ohne nie not no none without never
		herr herrn frau mr mrs ms
		storno stornierung stornorechnung gutschrift korrektur korrekturrechnung korrigiert berichtigt berichtigung mahnung mahngebühr zahlungserinnerung erinnerung
		angebot auftragsbestätigung lieferschein entwurf nachtrag änderung kündigung abschlagsrechnung teilrechnung schlussrechnung
		cancelled cancellation credit correction corrected reminder overdue offer quote draft amendment`) {
		m[fold(w)] = true
	}
	return m
}()

// folded maps what a scanner mixes up to one sign. Case and accents go as well.
func folded(r rune) rune {
	switch r = unicode.ToLower(r); r {
	case 'o':
		return '0'
	case 'i', 'l', '|', 'í', 'ì', 'î':
		return '1'
	case 's':
		return '5'
	case 'b', 'ß':
		return '8'
	case 'z':
		return '2'
	case 'ä', 'á', 'à', 'â':
		return 'a'
	case 'ö', 'ó', 'ò', 'ô':
		return '0'
	case 'ü', 'ú', 'ù', 'û':
		return 'u'
	case 'é', 'è', 'ê', 'ë':
		return 'e'
	case 'ç':
		return 'c'
	}
	return r
}

func fold(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r == '|' || unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(folded(r))
		}
	}
	return b.String()
}

// pieces splits a word at signs, except between digits: 1.234,50 is one number.
func pieces(field string) (out []string) {
	runes := []rune(field)
	start := -1
	for i, r := range runes {
		inside := r == '|' || unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.Is(unicode.Mn, r) ||
			i > 0 && i+1 < len(runes) && unicode.IsDigit(runes[i-1]) && unicode.IsDigit(runes[i+1])
		switch {
		case inside && start < 0:
			start = i
		case !inside && start >= 0:
			out, start = append(out, string(runes[start:i])), -1
		}
	}
	if start >= 0 {
		out = append(out, string(runes[start:]))
	}
	return out
}

var ibanStart = regexp.MustCompile(`^[A-Z]{2}\d{2}`)

func read(texts []string) text {
	t := text{count: map[string]int{}, pages: len(texts)}
	for page, s := range texts {
		phones, ibans, n := 0, 0, 0
		for field := range strings.FieldsSeq(s) {
			for _, raw := range pieces(field) {
				x := token{raw: raw, key: fold(raw), page: page}
				if x.key == "" {
					continue
				}
				digits, all := 0, 0
				for _, r := range raw {
					all++
					if unicode.IsDigit(r) {
						digits++
					}
				}
				switch lower := strings.ToLower(raw); {
				case digits*3 >= all:
					x.class = number
					if ibanStart.MatchString(raw) {
						ibans = ibanReach
					}
					switch {
					case ibans > 0:
						x.class = ibanPart
						ibans--
					case phones > 0 && !strings.ContainsAny(raw, ",."):
						x.class = phone
						phones--
					}
				case tellingWords[x.key]:
					x.class, phones, ibans = telling, 0, 0
				case slices.Contains([]string{"tel", "telefon", "fax", "telefax", "mobil", "hotline", "phone"}, lower):
					phones = phoneReach
				case all > 2:
					phones, ibans = 0, 0
				}
				t.tokens = append(t.tokens, x)
				t.count[x.key]++
				n++
			}
		}
		if n > 2 {
			t.sheets++
		}
	}
	return t
}

// left is what one text has and the other has not: positions in its tokens.
type left map[int]bool

func (t text) without(o text) left {
	out, more := left{}, map[string]int{}
	for i := len(t.tokens) - 1; i >= 0; i-- {
		x := t.tokens[i]
		if x.class == plain {
			if o.count[x.key] == 0 {
				out[i] = true
			}
			continue
		}
		if _, ok := more[x.key]; !ok {
			more[x.key] = t.count[x.key] - o.count[x.key]
		}
		if more[x.key] > 0 {
			more[x.key]--
			out[i] = true
		}
	}
	return out
}

// sorted positions, for the same result every time.
func (l left) sorted() []int {
	out := make([]int, 0, len(l))
	for i := range l {
		out = append(out, i)
	}
	slices.Sort(out)
	return out
}

// rejoin finds what is one word here and several there.
func rejoin(a, b text, la, lb left) {
	whole := map[string][]int{}
	for _, i := range lb.sorted() {
		if k := b.tokens[i].key; len(k) > 2 {
			whole[k] = append(whole[k], i)
		}
	}
	for _, i := range la.sorted() {
		// The piece that is left can be any of the run.
		for start := max(0, i-maxRun+1); start <= i && la[i]; start++ {
			key := ""
			for end := start; end < min(len(a.tokens), start+maxRun); end++ {
				if key += a.tokens[end].key; end == start || end < i {
					continue
				}
				at := whole[key]
				if len(at) == 0 {
					continue
				}
				for k := start; k <= end; k++ {
					delete(la, k)
				}
				for _, k := range at {
					delete(lb, k)
				}
				break
			}
		}
	}
}

// blurred are the signs that a reader takes for each other, after fold.
var blurred = map[string]bool{"ce": true, "0e": true, "0c": true, "nu": true, "8h": true, "ft": true, "1t": true, "uv": true, "vy": true, "1j": true, "1r": true, "fr": true}

// What a misread sign costs. Another letter is more often another word.
const (
	costBlurred = 2
	costLost    = 3
	costOther   = 4
)

// misread is true if one of these words can be a misreading of the other. A
// name must not be just another name: Meier and Meyer, Daniel and Daniela.
func misread(a, b string, name bool) bool {
	name = name || tellingWords[a] || tellingWords[b]
	if tellingWords[a] && tellingWords[b] || strings.ContainsAny(a+b, "34679") { // digits that look like no letter
		return false
	}
	a, b = strings.ReplaceAll(a, "rn", "m"), strings.ReplaceAll(b, "rn", "m")
	if a == b {
		return true
	}
	if name && (strings.HasPrefix(a, b) || strings.HasPrefix(b, a) || single(a) == single(b)) {
		return false
	}
	x, y := []rune(a), []rune(b)
	short := min(len(x), len(y))
	if short < 2 || max(len(x), len(y))-short > 2 {
		return false
	}
	var most int
	switch {
	case short < 5:
		most = costLost
	case short < 8:
		most = costOther
	case short < 12:
		most = 2 * costLost
	default:
		most = 2 * costOther
	}
	if name && short < 12 {
		most--
	}
	return distance(x, y, costLost, func(p, q rune) int {
		if blurred[string([]rune{min(p, q), max(p, q)})] {
			return costBlurred
		}
		return costOther
	}) <= most
}

// single writes double letters once.
func single(s string) string { return string(slices.Compact([]rune(s))) }

func digitsApart(a, b string) int {
	return distance([]rune(a), []rune(b), 1, func(rune, rune) int { return 1 })
}

func distance(a, b []rune, lost int, other func(p, q rune) int) int {
	row := make([]int, len(b)+1)
	for j := range row {
		row[j] = j * lost
	}
	for i := range a {
		last := row[0]
		row[0] = (i + 1) * lost
		for j := range b {
			d := last
			if a[i] != b[j] {
				d = min(last+other(a[i], b[j]), row[j]+lost, row[j+1]+lost)
			}
			last, row[j+1] = row[j+1], d
		}
	}
	return row[len(b)]
}

// forgive takes misread words off what is left of a. It returns false if the
// same word is another one throughout: that is a name, not a misreading.
func forgive(a, b text, la, lb left) bool {
	words := make([]string, 0, len(b.count))
	small := map[string]bool{} // not a noun or a name
	for _, x := range b.tokens {
		if x.class == number {
			continue
		}
		if _, seen := small[x.key]; !seen {
			words = append(words, x.key)
		}
		small[x.key] = small[x.key] || !x.capital()
	}
	taken := map[string]string{}
	for _, i := range la.sorted() {
		x := a.tokens[i]
		if !la[i] || x.class != plain && x.class != telling {
			continue
		}
		for _, joined := range []bool{false, true} {
			key := x.key
			if joined {
				if !la[i+1] || a.tokens[i+1].class != plain {
					break
				}
				key += a.tokens[i+1].key
			}
			like, ok := taken[key]
			if !ok {
				if at := slices.IndexFunc(words, func(w string) bool { return misread(key, w, x.capital() && !small[w]) }); at >= 0 {
					like = words[at]
				}
				taken[key] = like
			}
			if like == "" || x.class == telling && !unique(b, lb, like) {
				continue
			}
			if !joined && a.count[key] > 1 && a.count[key] == b.count[like] && a.count[like] == 0 && b.count[key] == 0 {
				return false
			}
			delete(la, i)
			if joined {
				delete(la, i+1)
			}
			for _, k := range lb.sorted() {
				if b.tokens[k].key == like {
					delete(lb, k)
					if b.tokens[k].class == telling {
						break // each of them counts
					}
				}
			}
			break
		}
	}
	return true
}

// unique is true if the word is left over there as well.
func unique(b text, lb left, key string) bool {
	for i := range lb {
		if b.tokens[i].key == key {
			return true
		}
	}
	return false
}

// replaced is true if both have another word between the same neighbours.
func replaced(a, b text, la, lb left) bool {
	key := func(t text, i int) string {
		if i < 0 || i >= len(t.tokens) {
			return ""
		}
		return t.tokens[i].key
	}
	counts := func(t text, i int) bool { return t.tokens[i].class == plain && len([]rune(t.tokens[i].raw)) > 2 }
	for i := range la {
		if !counts(a, i) {
			continue
		}
		for j := range lb {
			if !counts(b, j) {
				continue
			}
			if p := key(a, i-1); p != "" && p == key(b, j-1) {
				return true
			}
			if n := key(a, i+1); n != "" && n == key(b, j+1) {
				return true
			}
		}
	}
	return false
}

func (t text) of(l left, classes ...class) (out []int) {
	for _, i := range l.sorted() {
		if slices.Contains(classes, t.tokens[i].class) {
			out = append(out, i)
		}
	}
	return out
}

// exact are the facts that two copies cannot disagree about.
var exact = []string{
	model.FactInvoiceNumber, model.FactCustomerNumber, model.FactGross, model.FactNet, model.FactTax, model.FactDueDate, model.FactRecipient, model.FactIBANKey,
	model.FactContractEnd, model.FactCancelBy, model.FactNoticePeriodDays, "period", "contract_number", "order_number",
}

// Compare looks for something that speaks against a and b being the same paper.
func Compare(a, b Doc) Verdict {
	no := func(why string) Verdict { return Verdict{Why: why} }
	x, y := read(a.Texts), read(b.Texts)
	for _, key := range exact {
		p, q := fold(a.Facts[key]), fold(b.Facts[key])
		if p == "" || q == "" || p == q {
			continue
		}
		// In a table full of amounts one reader takes this one for the total, another that one.
		if !slices.Contains(totals, key) || min(x.count[p], y.count[p], x.count[q], y.count[q]) == 0 || !sameFigures(a, b, x, y) {
			return no(key)
		}
	}
	if otherDates(a, b) {
		return no("date")
	}
	if len(x.count) < minWords || len(y.count) < minWords {
		return no("too little text")
	}
	if n, m := x.papers(a.Pages), y.papers(b.Pages); n != m {
		return no("number of pages")
	}
	if n, m := len(x.tokens), len(y.tokens); max(n, m)-min(n, m) > 8+max(n, m)/8 {
		return no("length")
	}
	if !identified(x, y) {
		return no("nothing that says which document it is")
	}
	la, lb := x.without(y), y.without(x)
	if min(len(la), len(lb)) > 20+max(len(x.tokens), len(y.tokens))/3 { // the rest costs time
		return no("text")
	}
	if sameFigures(a, b, x, y) {
		return found(x, y, la, lb)
	}
	rejoin(x, y, la, lb)
	rejoin(y, x, lb, la)
	if n, m := x.of(la, ibanPart), y.of(lb, ibanPart); len(n) > 1 || len(m) > 1 || len(n) == 1 && len(m) == 1 && digitsApart(x.tokens[n[0]].key, y.tokens[m[0]].key) > 1 {
		return no("iban")
	}
	n, m := x.of(la, number), y.of(lb, number)
	if len(n) > 0 && len(m) > 0 && (!certain(a, b) || !blurredNumbers(x, y, n, m)) {
		return no("a number")
	}
	if !forgive(x, y, la, lb) || !forgive(y, x, lb, la) {
		return no("a name")
	}

	if len(x.of(la, telling))+len(y.of(lb, telling)) > 0 {
		return no("a word that counts")
	}
	numbers := 0
	for _, t := range x.tokens {
		if t.class == number {
			numbers++
		}
	}
	if len(n)+len(m) > 2+numbers/12 {
		return no("numbers")
	}
	if otherPage(x, y) {
		return no("a page")
	}
	if replaced(x, y, la, lb) {
		return no("another word")
	}
	for _, s := range []struct {
		t text
		l left
	}{{x, la}, {y, lb}} {
		if len(s.l) > 6+len(s.t.tokens)*3/100 {
			return no("text")
		}
		on, all := make([]int, s.t.pages), make([]int, s.t.pages)
		for i, t := range s.t.tokens {
			all[t.page]++
			if s.l[i] {
				on[t.page]++
			}
		}
		for p, n := range all {
			if n > 2 && (on[p]*4 > n && n >= 8 || on[p]*2 > n) {
				return no("a page")
			}
		}
	}
	return found(x, y, la, lb)
}

// totals are the facts that depend on which amount of a table was taken.
var totals = []string{model.FactGross, model.FactNet, model.FactTax}

// sameFigures is true for two papers of one day that are full of figures, all of
// which agree, such as payslips. Their small print and the long numbers of
// accounts are often misread, but no other paper has the same figures: the next
// month has other sums, and so has a correction.
func sameFigures(a, b Doc, x, y text) bool {
	if a.Date == "" || a.Date != b.Date {
		return false
	}
	common := map[string]bool{}
	for _, t := range x.tokens {
		if t.figure() && y.count[t.key] > 0 {
			common[t.key] = true
		}
	}
	return len(common) >= minFigures && !x.differs(y) && !y.differs(x)
}

func (t token) figure() bool {
	return t.class == number && (len(t.key) >= minDigits || strings.ContainsAny(t.raw, ",."))
}

// differs is true if t has a figure, a word that counts or a name after "Herr"
// or "Frau" that o has not. A single digit can be a line of the table.
func (t text) differs(o text) bool {
	var accounts strings.Builder
	for _, x := range o.tokens {
		if x.class == ibanPart {
			accounts.WriteString(x.key)
		}
	}
	for i := range t.without(o) {
		switch x := t.tokens[i]; x.class {
		case number:
			piece := len(x.key) >= 6 && !strings.ContainsAny(x.raw, ",.") && strings.Contains(accounts.String(), x.key)
			if len(x.key) > 1 && !piece {
				return true
			}
		case telling:
			return true
		case plain:
			for _, before := range t.tokens[max(0, i-2):i] { // the first name and the surname
				if slices.Contains(salutations, before.key) && !slices.ContainsFunc(o.tokens, func(y token) bool { return misread(x.key, y.key, true) }) {
					return true
				}
			}
		}
	}
	return false
}

var salutations = []string{fold("Herr"), fold("Herrn"), fold("Frau")}

// found is the answer for two that are the same, with what only one of them has.
func found(x, y text, la, lb left) Verdict {
	v := Verdict{Same: true}
	for i, s := range []struct {
		t text
		l left
	}{{x, la}, {y, lb}} {
		for _, k := range s.l.sorted() {
			if t := s.t.tokens[k]; len([]rune(t.raw)) > 2 || t.class == number {
				v.Only[i] = append(v.Only[i], t.raw)
			}
		}
	}
	return v
}

// otherPage is true if a page has other words than the same page of the other
// document. In a long contract that is little, and they may all occur elsewhere.
func otherPage(a, b text) bool {
	split := func(t text) (out []map[string]int) {
		out = make([]map[string]int, t.pages)
		if a.pages != b.pages { // one was imported as a single text
			out = out[:1]
		}
		for i := range out {
			out[i] = map[string]int{}
		}
		for _, x := range t.tokens {
			out[min(x.page, len(out)-1)][x.key]++
		}
		return out
	}
	x, y := split(a), split(b)
	for i := range x {
		all, other := 0, 0
		for _, side := range [][2]map[string]int{{x[i], y[i]}, {y[i], x[i]}} {
			for key, n := range side[0] {
				all += n
				other += max(0, n-side[1][key])
			}
		}
		if other > 6+all/5 {
			return true
		}
	}
	return false
}

// papers is the number of pages without the empty ones.
func (t text) papers(pages int) int { return max(pages, t.pages) - (t.pages - t.sheets) }

// certain is true if both have been read as the same bill.
func certain(a, b Doc) bool {
	same := func(key string) bool { return a.Facts[key] != "" && fold(a.Facts[key]) == fold(b.Facts[key]) }
	return same(model.FactInvoiceNumber) && same(model.FactGross) && a.Date != "" && a.Date == b.Date
}

// blurredNumbers is true if each number that is left has a digit that was misread.
func blurredNumbers(x, y text, n, m []int) bool {
	if len(n) != len(m) || len(n) > 2 {
		return false
	}
	for _, i := range n {
		at := slices.IndexFunc(m, func(j int) bool {
			p, q := x.tokens[i].key, y.tokens[j].key
			return len(p) == len(q) && len(p) > 2 && digitsApart(p, q) == 1
		})
		if at < 0 {
			return false
		}
		m = slices.Delete(slices.Clone(m), at, at+1)
	}
	return true
}

// identified is true if both have a date, an amount or a number in common. The
// same words alone can be a leaflet.
func identified(a, b text) bool {
	return slices.ContainsFunc(a.tokens, func(t token) bool { return t.identifies() && b.count[t.key] > 0 })
}

func (t token) identifies() bool {
	return (t.class == number || t.class == ibanPart) && (len(t.key) >= minDigits || strings.ContainsAny(t.raw, ",."))
}

var (
	dayDate   = regexp.MustCompile(`\b(\d{1,2})\. ?(\d{1,2})\. ?(\d{4}|\d{2})\b`)
	isoDate   = regexp.MustCompile(`\b\d{4}-\d{2}-\d{2}\b`)
	monthDate = regexp.MustCompile(`(?i)\b(\d{1,2})\. ?(jan|feb|mär|mrz|apr|mai|jun|jul|aug|sep|okt|nov|dez)\pL*\.? (\d{4})\b`)
	months    = map[string]int{"jan": 1, "feb": 2, "mär": 3, "mrz": 3, "apr": 4, "mai": 5, "jun": 6, "jul": 7, "aug": 8, "sep": 9, "okt": 10, "nov": 11, "dez": 12}
)

func printed(texts []string, d model.Date) bool {
	is := func(year, month, day int) bool {
		if year < 100 {
			year += 2000
		}
		return time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.UTC).Format(time.DateOnly) == string(d)
	}
	for _, s := range texts {
		if slices.Contains(isoDate.FindAllString(s, -1), string(d)) {
			return true
		}
		for _, m := range dayDate.FindAllStringSubmatch(s, -1) {
			if is(num(m[3]), num(m[2]), num(m[1])) {
				return true
			}
		}
		for _, m := range monthDate.FindAllStringSubmatch(s, -1) {
			if is(num(m[3]), months[strings.ToLower(m[2])], num(m[1])) {
				return true
			}
		}
	}
	return false
}

func num(s string) int { n, _ := strconv.Atoi(s); return n }

// otherDates is true if the documents have different dates. That one was given
// the date of its mail, or another one of those printed on it, is no difference.
func otherDates(a, b Doc) bool {
	if a.Date == "" || b.Date == "" || a.Date == b.Date {
		return false
	}
	return printed(a.Texts, a.Date) != printed(b.Texts, a.Date) || printed(a.Texts, b.Date) != printed(b.Texts, b.Date)
}
