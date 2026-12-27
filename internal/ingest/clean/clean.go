// Package clean brings values into the form that documents have them in. The
// ingest does so with whatever arrives; an import uses the same rules to say
// beforehand what will not fit.
package clean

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

// The most characters of a value. Line cuts what is longer.
const (
	MaxTitle    = 300
	MaxName     = 200 // of a correspondent
	MaxCategory = 100
	MaxTag      = 60
	MaxKey      = 100
	MaxValue    = 200
	MaxURL      = 4000 // bytes
)

var (
	aroundAmount = regexp.MustCompile(`^[A-Z]{3}|[A-Z]{3}$`)
	currencyCode = regexp.MustCompile(`^[A-Z]{3}$`)
	currencies   = strings.NewReplacer("€", "EUR", "$", "USD", "£", "GBP")
	thousands    = regexp.MustCompile(`^-?[0-9]{1,3}([.,'’ ][0-9]{3})+$`)
	touches      = regexp.MustCompile(`[0-9][.,]?$`)
	moreDigits   = regexp.MustCompile(`^[.,]?[0-9]`)
	commaCents   = regexp.MustCompile(`^,[0-9]{1,2}(?:[^0-9]|$)`)
	commaDecimal = regexp.MustCompile(`[0-9],[0-9]{2}(?:[^0-9]|$)`)
	pointDecimal = regexp.MustCompile(`[0-9]\.[0-9]{2}(?:[^0-9.]|$)`)

	// IBANLengths of the countries people here send money to. Others only need
	// the right checksum.
	IBANLengths = map[string]int{
		"DE": 22, "AT": 20, "CH": 21, "LI": 21, "LU": 20, "NL": 18, "BE": 16, "FR": 27, "IT": 27, "ES": 24, "PT": 25, "PL": 28,
		"CZ": 24, "DK": 18, "SE": 24, "NO": 15, "FI": 18, "GB": 22, "IE": 22, "HU": 28, "SK": 24, "SI": 19, "HR": 21, "GR": 27, "RO": 24, "BG": 22,
	}
)

// Text makes text that Postgres stores and people can read.
func Text(s string) string {
	s = strings.ToValidUTF8(s, "\uFFFD")
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return r
		case r == '\f' || r == '\v' || r == '\u2028' || r == '\u2029':
			return '\n'
		case unicode.IsControl(r), r == '\u00AD', r == '\uFEFF', r == '\u200B':
			return -1
		}
		return r
	}, strings.ReplaceAll(s, "\r\n", "\n"))
}

// Line makes a single line of at most n characters. Characters that change
// the direction of writing are dropped, because they can disguise a name.
func Line(s string, n int) string {
	s = strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Bidi_Control, r) {
			return -1
		}
		return r
	}, Text(s))), " ")
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)[:n-1]
	return strings.TrimSpace(string(r)) + "…"
}

// Fact brings a fact into the form the database wants. ok is false if the
// value makes no sense. text is the document, which tells how it writes numbers.
func Fact(f model.Fact, text string) (model.Fact, bool) {
	f.Key = Line(f.Key, MaxKey)
	if t, ok := model.FactTypes[f.Key]; ok {
		f.Type = t
	}
	v := Line(f.Value, 10*MaxValue)
	if f.Key == "" || v == "" {
		return f, false
	}
	f.Currency = strings.ToUpper(strings.TrimSpace(currencies.Replace(f.Currency)))
	if f.Type != model.FactMoney || !currencyCode.MatchString(f.Currency) {
		f.Currency = ""
	}
	f.Confidence = min(max(f.Confidence, 0), 1)
	var ok bool
	switch f.Type {
	case model.FactMoney:
		f.Value, ok = Amount(v, text)
		if f.Currency == "" {
			f.Currency = "EUR"
		}
	case model.FactNumber:
		f.Value, ok = Amount(v, text)
		if f.Key == model.FactNoticePeriodDays && ok {
			n, err := strconv.Atoi(f.Value)
			ok = err == nil && n > 0 && n <= 3660
		}
	case model.FactDate:
		d, err := model.ParseDate(v)
		f.Value, ok = v, err == nil && Plausible(d, 1900, time.Now().Year()+100)
	case model.FactIBAN:
		f.Value = IBAN(v)
		ok = ValidIBAN(f.Value)
	case model.FactText:
		f.Value = Line(v, MaxValue)
		ok = f.Key != model.FactAmountKind || slices.Contains(model.AmountKinds, f.Value)
	default:
		return f, false
	}
	return f, ok
}

// Plausible reports whether the year of a day lies between first and last.
func Plausible(d model.Date, first, last int) bool {
	y := d.Time().Year()
	return y >= first && y <= last
}

// Amount reads 1234.5, 1.234,56, 1,234.56, 1 234,56 € and returns a decimal.
// 89.905 is a decimal unless text shows that the point is one of thousands.
func Amount(s, text string) (string, bool) {
	s = strings.TrimSpace(aroundAmount.ReplaceAllString(currencies.Replace(strings.ToUpper(strings.TrimSpace(s))), ""))
	s = strings.ReplaceAll(s, "\u00A0", " ")
	s = strings.ReplaceAll(s, "−", "-")
	if rest, ok := strings.CutSuffix(s, "-"); ok { // 12,50-
		s = "-" + strings.TrimSpace(rest)
	}
	if !model.ValidAmount(s) || pointOfThousands(s, text) {
		if thousands.MatchString(s) {
			s = strings.NewReplacer(".", "", ",", "", "'", "", "’", "", " ", "").Replace(s)
		} else {
			point := strings.LastIndexAny(s, ".,")
			if point < 0 {
				return "", false
			}
			whole, cents := s[:point], s[point+1:]
			if strings.ContainsAny(whole, ".,'’ ") && !thousands.MatchString(whole) {
				return "", false
			}
			s = strings.NewReplacer(".", "", ",", "", "'", "", "’", "", " ", "").Replace(whole) + "." + cents
		}
	}
	return s, model.ValidAmount(s) && len(strings.SplitN(strings.TrimPrefix(s, "-"), ".", 2)[0]) <= 10
}

// pointOfThousands reports whether the text means thousands by the only point of
// s: 1.234 is followed by a comma and cents, or all other amounts have a comma.
func pointOfThousands(s, text string) bool {
	s = strings.TrimPrefix(s, "-")
	if !thousands.MatchString(s) || strings.Count(s, ".") != 1 || strings.HasPrefix(s, "0") {
		return false
	}
	bare := false
	for rest := text; ; {
		at := strings.Index(rest, s)
		if at < 0 {
			break
		}
		before, after := rest[:at], rest[at+len(s):]
		rest = after
		if touches.MatchString(before[max(0, len(before)-2):]) {
			continue // the end of another number
		}
		if commaCents.MatchString(after[:min(len(after), 8)]) {
			return true
		}
		bare = bare || !moreDigits.MatchString(after[:min(len(after), 2)])
	}
	return bare && commaDecimal.MatchString(text) && !pointDecimal.MatchString(text)
}

// IBAN writes one without spaces.
func IBAN(s string) string {
	return strings.ToUpper(strings.Map(func(r rune) rune {
		if r == ' ' || r == '\u00A0' || r == '\t' {
			return -1
		}
		return r
	}, s))
}

// ValidIBAN checks length and checksum (ISO 7064, mod 97).
func ValidIBAN(s string) bool {
	if len(s) < 15 || len(s) > 34 {
		return false
	}
	if n, ok := IBANLengths[s[:2]]; ok && n != len(s) {
		return false
	}
	rest := 0
	for i := range len(s) {
		c := s[(i+4)%len(s)]
		switch {
		case c >= '0' && c <= '9':
			rest = (rest*10 + int(c-'0')) % 97
		case c >= 'A' && c <= 'Z':
			rest = (rest*100 + int(c-'A') + 10) % 97
		default:
			return false
		}
	}
	return rest == 1
}
