package einvoice

import (
	"math/big"
	"regexp"
	"strings"

	"aktenfuchs/internal/model"
)

const maxDigits = 40

var (
	decimalForm  = regexp.MustCompile(`^([+-]?)([0-9]*)(?:\.([0-9]*))?$`)
	currencyForm = regexp.MustCompile(`^[A-Z]{3}$`)
	ibanForm     = regexp.MustCompile(`^[A-Z]{2}[0-9]{2}[A-Z0-9]{11,30}$`)
	subjectCode  = regexp.MustCompile(`^#[A-Z]{3}#`)
)

// decimal returns s as a plain decimal with its digits as written, or "" if it
// is none. "1.234,56" is not guessed at.
func decimal(s string) string {
	m := decimalForm.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil || m[2]+m[3] == "" || len(m[2])+len(m[3]) > maxDigits {
		return ""
	}
	whole := strings.TrimLeft(m[2], "0")
	if whole == "" {
		whole = "0"
	}
	out := whole
	if m[3] != "" {
		out += "." + m[3]
	}
	if m[1] == "-" && !isZero(out) {
		out = "-" + out
	}
	return out
}

// isZero reports whether a decimal is zero. An empty string is not.
func isZero(d string) bool { return d != "" && strings.Trim(d, "0.") == "" }

// negate turns the sign of a decimal around.
func negate(d string) string {
	switch {
	case d == "" || isZero(d):
		return d
	case d[0] == '-':
		return d[1:]
	}
	return "-" + d
}

// trimZeros drops trailing zeros behind the point but keeps at least places
// digits there, adding zeros if needed.
func trimZeros(d string, places int) string {
	whole, frac, _ := strings.Cut(d, ".")
	frac = strings.TrimRight(frac, "0")
	if n := places - len(frac); n > 0 {
		frac += strings.Repeat("0", n)
	}
	if frac == "" {
		return whole
	}
	return whole + "." + frac
}

// subtract returns a - b with two or more digits, or "" if one is missing.
func subtract(a, b string) string {
	if a == "" || b == "" {
		return ""
	}
	x, okA := new(big.Rat).SetString(a)
	y, okB := new(big.Rat).SetString(b)
	if !okA || !okB {
		return ""
	}
	return trimZeros(x.Sub(x, y).FloatString(maxDigits), 2)
}

// unitPrice divides a price for base units, e.g. 5.00 for 30 days. Only here a
// number is rounded, to six digits, for display.
func unitPrice(price, base string) string {
	if price == "" || base == "" || isZero(base) || trimZeros(base, 0) == "1" {
		return price
	}
	p, okP := new(big.Rat).SetString(price)
	b, okB := new(big.Rat).SetString(base)
	if !okP || !okB {
		return price
	}
	return trimZeros(p.Quo(p, b).FloatString(6), 0)
}

// isoDate reads 2026-10-05, also with a time or time zone behind it.
func isoDate(s string) model.Date {
	if len(s) > 10 && strings.ContainsRune("TZ+-", rune(s[10])) {
		s = s[:10]
	}
	d, err := model.ParseDate(s)
	if err != nil || d < "1900" {
		return ""
	}
	return d
}

// compact removes white space and makes upper case: for IBAN and BIC.
func compact(s string) string { return strings.ToUpper(strings.Join(strings.Fields(s), "")) }

// validIBAN checks form and check digits.
func validIBAN(s string) bool {
	if !ibanForm.MatchString(s) {
		return false
	}
	rest := 0
	for _, c := range s[4:] + s[:4] {
		if c >= 'A' {
			rest = (rest*100 + int(c-'A') + 10) % 97
		} else {
			rest = (rest*10 + int(c-'0')) % 97
		}
	}
	return rest == 1
}

func currency(s string) string {
	if s = strings.ToUpper(s); currencyForm.MatchString(s) {
		return s
	}
	return ""
}

// appendNew appends the texts that are not in the list yet.
func appendNew(list []string, texts ...string) []string {
next:
	for _, s := range texts {
		for _, old := range list {
			if old == s {
				continue next
			}
		}
		if s != "" {
			list = append(list, s)
		}
	}
	return list
}

// notes removes the subject codes that XRechnung puts in front of UBL notes.
func notes(texts []string) []string {
	var out []string
	for _, s := range texts {
		out = appendNew(out, strings.TrimSpace(subjectCode.ReplaceAllString(s, "")))
	}
	return out
}

func email(s string) string {
	s = strings.TrimPrefix(s, "mailto:")
	if !strings.Contains(s, "@") {
		return ""
	}
	return s
}

// inCurrency picks the amount in the currency of the invoice: tax may be
// stated in the currency of the tax office as well.
func inCurrency(amounts []*node, cur string) *node {
	var unmarked *node
	for _, n := range amounts {
		switch c := currency(n.attr("currencyID")); {
		case c != "" && c == cur:
			return n
		case unmarked == nil && (c == "" || cur == ""):
			unmarked = n
		}
	}
	return unmarked
}
