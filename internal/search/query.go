package search

import (
	"math/big"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"aktenfuchs/internal/model"
)

const (
	maxQuery = 1000 // runes
	maxWords = 10
	maxExact = 6
)

var (
	quoted     = regexp.MustCompile(`"([^"]*)"|„([^“”"]*)[“”"]|“([^”]*)”|«([^»]*)»`)
	ibanLike   = regexp.MustCompile(`(?i)\b[a-z]{2}\d{2}(?: ?[a-z0-9]{4}){2,7}(?: ?[a-z0-9]{1,3})?\b`)
	amountText = regexp.MustCompile(`(?i)(^|[\s(])(€|eur|\$|usd|£|gbp|chf)?\s?(\d{1,3}(?:[.,'’]\d{3})+(?:[.,]\d{2})?|\d+[.,]\d{2}|\d+)(\s?(?:€|euros?\b|eur\b|\$|usd\b|£|gbp\b|chf\b|dollars?\b|pounds?\b))?([\s,;?!.)]|$)`)
	amountUnit = regexp.MustCompile(`(?i)^\s?(?:€|euros?\b|eur\b|\$|usd\b|£|gbp\b|chf\b|dollars?\b|pounds?\b)`)
	cents      = regexp.MustCompile(`[.,]\d{2}$`)
	digitRuns  = regexp.MustCompile(`\b\d{2,}(?: \d{2,})+\b`)
	letters    = regexp.MustCompile(`[\pL\pN]+`)
	nonAlnum   = regexp.MustCompile(`[^\pL\pN]+`)

	stopWords = wordSet(`aber alle allem allen aller alles als also am an ander andere anderen auch auf aus bei beim bin bis bist da damit dann das dass dein deine dem den denn der des
		dich die dies diese diesem diesen dieser dieses dir doch dort du durch ein eine einem einen einer eines er es etwas euch euer eure für gegen habe haben hat hatte hatten hier
		hin hinter ich ihm ihn ihr ihre ihrem ihren ihrer im in ins ist ja jede jedem jeden jeder jedes jetzt kann kein keine können könnte mal man mein meine meinem meinen meiner mich mir mit
		muss nach nicht noch nun nur ob oder ohne sehr sein seine seinem seinen seiner sich sie sind so soll über um und uns unser unsere unserem unseren unter viel vom von vor war waren
		warum was weil welche welchem welchen welcher welches wem wen wenn wer werde werden wie wieder will wir wird wo wollen wurde würde zu zum zur zwischen
		a about after all any are as at be been before but by can did do does for from had has have he her his how i if into is it its just me my no nor not of off on once only or our
		out over own she should some such than that the their them then there these they this those through to too up was we were what when where which who why will with you your`)

	// heads are frequent last parts of German compounds. Somebody who looks for
	// "Handyrechnung" also wants a "Rechnung" for a "Handy".
	heads = strings.Fields(`rechnungen rechnung abrechnungen abrechnung verträge vertrag versicherungen versicherung bescheide bescheid police scheine schein steuer kosten
		beiträge beitrag gebühren gebühr kündigung bestätigung bescheinigung erstattung mahnung zeugnis befund quittung nachweis`)
	endings = []string{"ungen", "innen", "ern", "en", "er", "es", "em", "e", "n", "s"}
)

// query is a search text taken apart.
type query struct {
	words      []word
	exact      []term // amounts, IBANs and numbers: found as they are, a hit goes first
	phrases    []term // in quotes: every result has them
	from, to   model.Date
	year       string // if the period is only a year: titles with it count, too
	periodText string
	meaning    string // what to embed; empty if there is nothing but exact terms
}

// word is a word and how else it may be written.
type word struct {
	text  string   // lower case
	forms []string // text first
	parts []string // the two halves of a German compound, if known
}

// term is something to be found exactly.
type term struct {
	text    string
	writing []string // ways to write it, to look it up in the text index
	pattern string   // regular expression for Postgres that proves the hit
	core    string   // the same without a look at what stands around it
	norm    string   // as in facts.norm
	amount  string   // decimal without trailing zeros
}

func parse(text string, period bool, now time.Time) query {
	var q query
	text = strings.Join(strings.Fields(clip(text, maxQuery)), " ")
	take := func(re *regexp.Regexp, use func(m []string) bool) {
		text = re.ReplaceAllStringFunc(text, func(s string) string {
			if use(re.FindStringSubmatch(s)) {
				return " "
			}
			return s
		})
	}
	var said []string // in quotes, still part of the meaning
	take(quoted, func(m []string) bool {
		p := strings.TrimSpace(strings.Join(m[1:], ""))
		if letters.MatchString(p) && len(q.phrases) < maxExact {
			q.phrases = append(q.phrases, phrase(p))
			said = append(said, p)
		}
		return true
	})
	add := func(t term) bool {
		if len(q.exact) == maxExact {
			return false
		}
		q.exact = append(q.exact, t)
		return true
	}
	for _, at := range ibanLike.FindAllStringIndex(text, -1) {
		if iban := validIBAN(text[at[0]:at[1]]); iban != "" && add(ibanTerm(iban)) {
			text = cutIBAN(text, at[0], iban)
			break // the positions have changed; nobody looks for two accounts
		}
	}
	if period {
		if s, start, end, ok := findPeriod(text, now); ok {
			q.from, q.to, q.periodText = dateOrEmpty(s.from), dateOrEmpty(s.to), text[start:end]
			if yearOnly.MatchString(q.periodText) {
				q.year = q.periodText
			}
			text = text[:start] + " " + text[end:]
		}
	}
	meaning := text
	take(amountText, func(m []string) bool {
		grouped := strings.ContainsAny(m[3], ".,'’")
		return (grouped || m[2] != "" || m[4] != "") && add(amountTerm(m[3]))
	})
	take(digitRuns, func(m []string) bool { return len(m[0]) > 5 && add(numberTerm(m[0])) })

	var stops []word
	for _, token := range strings.Fields(text) {
		token = strings.Trim(token, `.,;:!?()[]{}'’*/&+-_#"`)
		if isNumber(token) && add(numberTerm(token)) {
			continue
		}
		for _, w := range letters.FindAllString(token, -1) {
			w = strings.ToLower(w)
			if len(w) < 2 || slices.ContainsFunc(q.words, func(o word) bool { return o.text == w }) {
				continue
			}
			if stopWords[w] {
				stops = append(stops, newWord(w))
			} else if len(q.words) < maxWords {
				q.words = append(q.words, newWord(w))
			}
		}
	}
	if len(q.words) == 0 && len(q.exact) == 0 && len(q.phrases) == 0 && q.periodText == "" {
		q.words = stops[:min(len(stops), maxWords)] // "über uns"
	}
	if len(q.words) > 0 {
		q.meaning = strings.Join(append(strings.Fields(meaning), said...), " ")
	}
	return q
}

// empty means that the text asks for nothing but maybe a period.
func (q *query) empty() bool { return len(q.words)+len(q.exact)+len(q.phrases) == 0 }

func newWord(w string) word {
	out := word{text: w, forms: spellings(w)}
	for _, h := range heads {
		rest, ok := strings.CutSuffix(w, h)
		if rest = strings.TrimSuffix(rest, "s"); ok && len([]rune(rest)) >= 3 {
			out.parts = []string{rest, h}
			break
		}
	}
	return out
}

// spellings adds Mueller to Müller, Strasse to Straße, and the other way.
func spellings(w string) []string {
	out := []string{w}
	add := func(r *strings.Replacer) {
		for _, s := range slices.Clone(out) {
			if n := r.Replace(s); !slices.Contains(out, n) {
				out = append(out, n)
			}
		}
	}
	add(strings.NewReplacer("ä", "ae", "ö", "oe", "ü", "ue"))
	add(strings.NewReplacer("ae", "ä", "oe", "ö", "ue", "ü"))
	add(strings.NewReplacer("ß", "ss"))
	add(strings.NewReplacer("ss", "ß"))
	return out
}

// stem cuts common German and English endings, very roughly.
func stem(w string) string {
	for _, end := range endings {
		if s, ok := strings.CutSuffix(w, end); ok && len([]rune(s)) >= 4 {
			if end == "ungen" {
				return s + "ung"
			}
			return s
		}
	}
	return w
}

func phrase(p string) term {
	var parts []string
	for _, f := range strings.Fields(p) {
		parts = append(parts, quoteRegexp(f))
	}
	core := strings.Join(parts, `\s+`)
	return term{text: p, writing: []string{p}, core: core, pattern: bounded(core)}
}

func numberTerm(s string) term {
	parts := letters.FindAllString(s, -1)
	core := strings.Join(parts, `[-\s./_]*`)
	writing := distinct(s, strings.Join(parts, ""))
	if n := strings.Join(parts, ""); len(parts) == 1 && len(n) >= 6 && strings.Trim(n, "0123456789") == "" {
		// 123456789 may stand there as 123 456 789 or 1234 5678 9.
		for _, size := range []int{3, 4} {
			var groups []string
			for g := range slices.Chunk([]byte(n), size) {
				groups = append(groups, string(g))
			}
			writing = append(writing, strings.Join(groups, " "))
		}
		core = strings.Join(strings.Split(n, ""), ` ?`)
	}
	return term{text: s, writing: writing, norm: strings.ToLower(strings.Join(parts, "")), core: core, pattern: bounded(core)}
}

func ibanTerm(iban string) term {
	var groups []string
	for g := range slices.Chunk([]byte(iban), 4) {
		groups = append(groups, string(g))
	}
	core := strings.Join(groups, `\s*`)
	return term{text: iban, writing: []string{iban, strings.Join(groups, " ")}, norm: strings.ToLower(iban), core: core, pattern: bounded(core)}
}

// amountTerm reads 1.234,56 as well as 1,234.56.
func amountTerm(s string) term {
	whole, frac := s, ""
	if cents.MatchString(s) {
		whole, frac = s[:len(s)-3], s[len(s)-2:]
	}
	whole = strings.TrimLeft(nonAlnum.ReplaceAllString(whole, ""), "0")
	if whole == "" {
		whole = "0"
	}
	group := func(sep string) string {
		out := whole
		for i := len(whole) - 3; i > 0; i -= 3 {
			out = out[:i] + sep + out[i:]
		}
		return out
	}
	if frac == "" {
		frac = "00"
	}
	t := term{text: s, writing: distinct(group(".")+","+frac, whole+","+frac, group(",")+"."+frac, whole+"."+frac)}
	var ways []string
	for _, w := range t.writing {
		ways = append(ways, quoteRegexp(w))
	}
	t.core = strings.Join(ways, "|")
	t.pattern = `(?<![0-9][.,]|[0-9])(` + t.core + `)(?![0-9])`
	t.amount = whole
	if f := strings.TrimRight(frac, "0"); f != "" {
		t.amount += "." + f
	}
	return t
}

// isNumber tells invoice and contract numbers from words, years and counts.
func isNumber(s string) bool {
	digits, all := 0, 0
	for _, r := range s {
		if unicode.IsDigit(r) {
			digits++
		}
		if unicode.IsDigit(r) || unicode.IsLetter(r) {
			all++
		}
	}
	return digits >= 3 && all >= 4 && !yearOnly.MatchString(s)
}

// validIBAN drops words behind the number that look like part of it.
func validIBAN(s string) string {
	s = strings.ToUpper(strings.ReplaceAll(s, " ", ""))
	for n := len(s); n >= 15; n-- {
		if checksum(s[:n]) {
			return s[:n]
		}
	}
	return ""
}

func checksum(iban string) bool {
	var digits strings.Builder
	for _, r := range iban[4:] + iban[:4] {
		if r >= 'A' && r <= 'Z' {
			digits.WriteString(big.NewInt(int64(r - 'A' + 10)).String())
		} else {
			digits.WriteRune(r)
		}
	}
	n, ok := new(big.Int).SetString(digits.String(), 10)
	return ok && new(big.Int).Mod(n, big.NewInt(97)).Int64() == 1
}

// cutIBAN removes the characters of iban from text, which may have spaces.
func cutIBAN(text string, start int, iban string) string {
	end := start
	for n := 0; n < len(iban); end++ {
		if text[end] != ' ' {
			n++
		}
	}
	return text[:start] + " " + text[end:]
}

// bounded keeps "Strom" from matching in "Stromrechnung".
func bounded(pattern string) string { return `(?<![[:alnum:]])(` + pattern + `)(?![[:alnum:]])` }

func quoteRegexp(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r < 128 && !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

func distinct(s ...string) []string {
	var out []string
	for _, v := range s {
		if !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}

func wordSet(s string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields(s) {
		out[w] = true
	}
	return out
}

func clip(s string, runes int) string {
	if r := []rune(s); len(r) > runes {
		return string(r[:runes])
	}
	return s
}
