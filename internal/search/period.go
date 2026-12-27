package search

import (
	"regexp"
	"strconv"
	"strings"
	"time"

	"aktenfuchs/internal/model"
)

const (
	monthWord = `januar|january|jänner|jan|februar|february|feb|märz|maerz|march|mär|mar|april|apr|mai|may|juni|june|jun|juli|july|jul|august|aug|september|sept|sep|oktober|october|okt|oct|november|nov|dezember|december|dez|dec`
	yearWord  = `(?:19|20)\d{2}`
	countWord = `\d{1,3}|zwei|drei|vier|fünf|sechs|zwölf|two|three|four|five|six|twelve`
	unitWord  = `tage?n?|wochen?|monate?n?|jahre?n?|days?|weeks?|months?|years?`
	lastWord  = `letzte[nrsm]?|vergangene[nrsm]?|vorige[nrsm]?|last|past|previous`
	thisWord  = `diese[nrsm]?|laufende[nrsm]?|aktuelle[nrsm]?|this|current`
	// point is a time that has a beginning and an end.
	pointWord = `(?:\d{1,2}\.\s?\d{1,2}\.\s?` + yearWord + `|` + yearWord + `-\d{2}-\d{2}|(?:` + monthWord + `)\.?\s+` + yearWord + `|\d{1,2}[./]` + yearWord + `|` + yearWord + `|(?:` + monthWord + `))`
)

// span is a period with both ends included; the zero time leaves an end open.
type span struct{ from, to time.Time }

// periodRule finds one way to say when. read returns false if the words turn
// out to mean something else.
type periodRule struct {
	re   *regexp.Regexp
	read func(m []string, now time.Time) (span, bool)
}

var (
	monthNumber = map[string]time.Month{
		"jan": 1, "jän": 1, "feb": 2, "mär": 3, "mae": 3, "mar": 3, "apr": 4, "mai": 5, "may": 5, "jun": 6, "jul": 7,
		"aug": 8, "sep": 9, "okt": 10, "oct": 10, "nov": 11, "dez": 12, "dec": 12,
	}
	numberWord = map[string]int{"zwei": 2, "drei": 3, "vier": 4, "fünf": 5, "sechs": 6, "zwölf": 12, "two": 2, "three": 3, "four": 4, "five": 5, "six": 6, "twelve": 12}

	yearOnly   = regexp.MustCompile(`^` + yearWord + `$`)
	moreDigits = regexp.MustCompile(`^[.,]\d`)

	// The first rule that fits wins, so the longer wordings come first.
	periodRules = []periodRule{
		{whole(`(?:zwischen|between)\s+(` + pointWord + `)\s+(?:und|and)\s+(` + pointWord + `)`), readRange},
		{whole(`(?:von|vom|from)\s+(` + pointWord + `)\s+(?:bis(?:\s+zum)?|to|until|till)\s+(` + pointWord + `)`), readRange},
		{whole(`(` + pointWord + `)\s*(?:-|–|bis|to|until)\s*(` + pointWord + `)`), readRange},
		{whole(`(?:seit|ab|since)\s+(?:dem\s+)?(` + pointWord + `)`), func(m []string, now time.Time) (span, bool) {
			p, ok := readPoint(m[1], now)
			return span{from: p.from}, ok
		}},
		{whole(`(?:nach|after)\s+(?:dem\s+)?(` + pointWord + `)`), func(m []string, now time.Time) (span, bool) {
			p, ok := readPoint(m[1], now)
			return span{from: p.to.AddDate(0, 0, 1)}, ok
		}},
		{whole(`(?:vor|before)\s+(?:dem\s+)?(` + pointWord + `)`), func(m []string, now time.Time) (span, bool) {
			p, ok := readPoint(m[1], now)
			return span{to: p.from.AddDate(0, 0, -1)}, ok
		}},
		{whole(`(?:bis|until|till)\s+(?:zum\s+|ende\s+|end of\s+)?(` + pointWord + `)`), func(m []string, now time.Time) (span, bool) {
			p, ok := readPoint(m[1], now)
			return span{to: p.to}, ok
		}},
		{whole(`(?:(?:den|der|the)\s+)?(?:` + lastWord + `)\s+(` + countWord + `)\s+(` + unitWord + `)`), func(m []string, now time.Time) (span, bool) {
			n, err := strconv.Atoi(m[1])
			if err != nil {
				n = numberWord[strings.ToLower(m[1])]
			}
			y, mo, d := unit(m[2])
			return span{now.AddDate(-n*y, -n*mo, -n*d), now}, n > 0
		}},
		{whole(`(?:q([1-4])|([1-4])\.\s*quartal|([1-4])(?:st|nd|rd|th)\s+quarter)(?:\s+(` + yearWord + `))?`), func(m []string, now time.Time) (span, bool) {
			q, _ := strconv.Atoi(m[1] + m[2] + m[3])
			year := now.Year()
			if m[4] != "" {
				year, _ = strconv.Atoi(m[4])
			} else if time.Month(q*3-2) > now.Month() {
				year--
			}
			return months(year, time.Month(q*3-2), 3), true
		}},
		{whole(`(vorletzte[nrsm]?|vorvorige[nrsm]?|` + lastWord + `|` + thisWord + `)\s+(jahre?s?|year|monate?s?|month|woche|week|quartals?|quarter)`), readRelative},
		{whole(`(vorjahr(?:es)?|vormonats?|vorwoche)`), func(m []string, now time.Time) (span, bool) {
			return readRelative([]string{"", "last", strings.ToLower(m[1])[3:]}, now)
		}},
		{whole(`(vorgestern|gestern|yesterday|heute|today)`), func(m []string, now time.Time) (span, bool) {
			back := map[string]int{"vorgestern": -2, "gestern": -1, "yesterday": -1}[strings.ToLower(m[1])]
			day := now.AddDate(0, 0, back)
			return span{day, day}, true
		}},
		{whole(`(?:` + lastWord + `|` + thisWord + `|im|in)\s+(` + monthWord + `)(?:\s+(` + yearWord + `))?`), func(m []string, now time.Time) (span, bool) {
			return readPoint(strings.TrimSpace(m[1]+" "+m[2]), now)
		}},
		{whole(`(\d{1,2}\.\s?\d{1,2}\.\s?` + yearWord + `|` + yearWord + `-\d{2}-\d{2}|(?:` + monthWord + `)\.?\s+` + yearWord + `|\d{1,2}[./]` + yearWord + `)`), readOne},
		{whole(`(januar|january|jänner|februar|february|märz|maerz|march|april|mai|juni|june|juli|july|august|september|oktober|october|november|dezember|december)`), readOne},
		{whole(`(` + yearWord + `)`), readOne},
	}
)

// whole matches pattern between spaces, commas or the ends, so that the year in
// RE-2024-0815 stays part of the number.
func whole(pattern string) *regexp.Regexp {
	return regexp.MustCompile(`(?i)(?:^|[\s,;(])(?:` + pattern + `)(?:$|[\s,;?!.)])`)
}

// findPeriod returns the period in the text and where its wording stands.
func findPeriod(text string, now time.Time) (s span, start, end int, ok bool) {
	y, m, d := now.Date()
	now = time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	for _, r := range periodRules {
		at := r.re.FindStringSubmatchIndex(text)
		if at == nil {
			continue
		}
		groups := make([]string, len(at)/2)
		for i := range groups {
			if at[2*i] >= 0 {
				groups[i] = text[at[2*i]:at[2*i+1]]
			}
		}
		start, end = at[0], at[1]
		for start < end && strings.ContainsRune(" \t\n,;(", rune(text[start])) {
			start++
		}
		for end > start && strings.ContainsRune(" \t\n,;?!.)", rune(text[end-1])) {
			end--
		}
		if amountUnit.MatchString(text[end:]) || moreDigits.MatchString(text[end:]) {
			continue // 2000 Euro, 2024,50
		}
		if s, ok = r.read(groups, now); ok {
			return s, start, end, true
		}
	}
	return span{}, 0, 0, false
}

func readOne(m []string, now time.Time) (span, bool) { return readPoint(m[1], now) }

func readRange(m []string, now time.Time) (span, bool) {
	from, to := m[1], m[2]
	b, ok := readPoint(to, now)
	if !ok {
		return span{}, false
	}
	// "von Januar bis März 2024" means January 2024.
	if y := regexp.MustCompile(yearWord).FindString(to); y != "" && monthOf(from) > 0 && !strings.ContainsAny(from, "0123456789") {
		from += " " + y
	}
	a, ok := readPoint(from, now)
	return span{a.from, b.to}, ok && !b.to.Before(a.from)
}

func readRelative(m []string, now time.Time) (span, bool) {
	which, what := strings.ToLower(m[1]), strings.ToLower(m[2])
	back := 1
	switch {
	case strings.HasPrefix(which, "vorletzt"), strings.HasPrefix(which, "vorvorig"):
		back = 2
	case strings.HasPrefix(which, "dies"), strings.HasPrefix(which, "laufend"), strings.HasPrefix(which, "aktuell"), which == "this", which == "current":
		back = 0
	}
	switch what[0] {
	case 'j', 'y':
		return months(now.Year()-back, 1, 12), true
	case 'm':
		return months(now.Year(), now.Month()-time.Month(back), 1), true
	case 'q':
		return months(now.Year(), (now.Month()-1)/3*3+1-time.Month(3*back), 3), true
	}
	monday := now.AddDate(0, 0, -(int(now.Weekday())+6)%7-7*back)
	return span{monday, monday.AddDate(0, 0, 6)}, true
}

// readPoint reads a day, a month or a year. A month without a year is the
// latest one that has begun.
func readPoint(s string, now time.Time) (span, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	if yearOnly.MatchString(s) {
		y, _ := strconv.Atoi(s)
		return months(y, 1, 12), y <= now.Year()+20
	}
	for _, layout := range []string{"2.1.2006", "2006-1-2"} {
		if t, err := time.Parse(layout, strings.ReplaceAll(s, " ", "")); err == nil {
			return span{t, t}, true
		}
	}
	for _, layout := range []string{"1.2006", "1/2006"} {
		if t, err := time.Parse(layout, s); err == nil {
			return months(t.Year(), t.Month(), 1), true
		}
	}
	m := monthOf(s)
	if m == 0 {
		return span{}, false
	}
	year := now.Year()
	if fields := strings.Fields(s); len(fields) == 2 {
		year, _ = strconv.Atoi(fields[1])
	} else if m > now.Month() {
		year--
	}
	return months(year, m, 1), true
}

func monthOf(s string) time.Month {
	r := []rune(strings.ToLower(s))
	if len(r) < 3 {
		return 0
	}
	return monthNumber[string(r[:3])]
}

func months(year int, m time.Month, n int) span {
	from := time.Date(year, m, 1, 0, 0, 0, 0, time.UTC)
	return span{from, from.AddDate(0, n, -1)}
}

func unit(s string) (years, months, days int) {
	switch strings.ToLower(s)[0] {
	case 'j', 'y':
		return 1, 0, 0
	case 'm':
		return 0, 1, 0
	case 'w':
		return 0, 0, 7
	}
	return 0, 0, 1
}

func dateOrEmpty(t time.Time) model.Date {
	if t.IsZero() {
		return ""
	}
	return model.DateOf(t)
}
