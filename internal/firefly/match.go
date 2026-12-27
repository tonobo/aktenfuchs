package firefly

import (
	"cmp"
	"math/big"
	"slices"
	"strings"
	"time"
	"unicode"

	"aktenfuchs/internal/model"
)

const (
	daysBefore = 7  // paid by card, the invoice came later
	daysAfter  = 45 // paid late

	// A match is linked by itself only if it is this good and clearly better
	// than the next one. Two months of the same rent are not clear.
	linkAt     = 0.85
	linkMargin = 0.2
	suggestAt  = 0.6
	maxSuggest = 3

	// The amount is a condition; these are the reasons that add up.
	scoreAmount  = 0.5
	scoreIBAN    = 0.4
	scoreName    = 0.35
	scorePartly  = 0.15
	scoreNumber  = 0.4
	scoreDate    = 0.15 // on the expected day, less the further away
	minNumberLen = 5
)

// invoice is what is known of a document.
type invoice struct {
	id            model.ID
	amount        *big.Rat // negative for a credit note
	currency      string
	date, due     time.Time // due may be zero
	correspondent string
	iban, number  string
}

// transaction is a group of splits, for example one card payment for two
// purposes.
type transaction struct {
	id                      string
	date                    time.Time
	title, counterparty     string
	iban                    string
	amounts                 []money // the whole and its parts
	text                    string  // description, notes and reference
	totalAmount, totalMoney string
}

type money struct {
	value    *big.Rat
	currency string
}

type match struct {
	transaction
	score float64
}

func newTransaction(id string, title *string, splits []split) (t transaction, ok bool) {
	if id == "" || len(splits) == 0 {
		return t, false
	}
	first := splits[0]
	date := first.Date
	if len(date) > len(time.DateOnly) {
		date = date[:len(time.DateOnly)] // the day as Firefly III shows it
	}
	t.date, _ = time.Parse(time.DateOnly, date)
	if t.date.IsZero() {
		return t, false
	}
	t.id = id
	t.title = cmp.Or(value(title), strings.TrimSpace(first.Description))
	t.counterparty, t.iban = value(first.DestinationName), value(first.DestinationIBAN)
	if first.Type == deposit {
		t.counterparty, t.iban = value(first.SourceName), value(first.SourceIBAN)
	}
	t.iban = compact(t.iban)
	sums := map[string]*big.Rat{}
	add := func(amount, currency string) {
		v, valid := decimal(amount)
		if !valid || currency == "" {
			return
		}
		currency = strings.ToUpper(currency)
		t.amounts = append(t.amounts, money{v, currency})
		if sums[currency] == nil {
			sums[currency] = new(big.Rat)
		}
		sums[currency].Add(sums[currency], v)
	}
	var text []string
	for _, s := range splits {
		add(s.Amount, s.CurrencyCode)
		add(value(s.ForeignAmount), value(s.ForeignCurrency))
		text = append(text, s.Description, value(s.Notes), value(s.InternalRef))
	}
	t.text = strings.Join(append(text, t.title), " ")
	if len(splits) > 1 {
		for c, v := range sums {
			t.amounts = append(t.amounts, money{v, c})
		}
	}
	if len(t.amounts) == 0 {
		return t, false
	}
	t.totalMoney = t.amounts[0].currency
	t.totalAmount = sums[t.totalMoney].FloatString(2)
	return t, true
}

func decimal(s string) (*big.Rat, bool) {
	s = strings.TrimSpace(s)
	if len(s) > 60 || !strings.ContainsFunc(s, unicode.IsDigit) || strings.ContainsAny(s, "eE/_xX") {
		return nil, false
	}
	v, ok := new(big.Rat).SetString(s)
	if !ok {
		return nil, false
	}
	return v.Abs(v), true
}

// kind says where to look: money for a credit note comes in.
func (i invoice) kind() string {
	if i.amount.Sign() < 0 {
		return deposit
	}
	return withdrawal
}

// window is when the payment may be booked.
func (i invoice) window() (from, to time.Time) {
	last := i.date
	if i.due.After(last) {
		last = i.due
	}
	return i.date.AddDate(0, 0, -daysBefore), last.AddDate(0, 0, daysAfter)
}

// find returns the possible transactions, best first, and whether the first one
// is certain. skip names transactions that are out of the question.
func (i invoice) find(all []transaction, skip func(id string) bool) (found []match, certain bool) {
	for _, t := range all {
		if s := i.score(t); s >= suggestAt && !skip(t.id) {
			found = append(found, match{t, s})
		}
	}
	slices.SortStableFunc(found, func(a, b match) int { return cmp.Or(cmp.Compare(b.score, a.score), cmp.Compare(a.id, b.id)) })
	certain = len(found) > 0 && found[0].score >= linkAt && (len(found) == 1 || found[0].score-found[1].score >= linkMargin)
	return found[:min(len(found), maxSuggest)], certain
}

// score is 0 if the transaction cannot be the one, and may be more than 1.
func (i invoice) score(t transaction) float64 {
	want := new(big.Rat).Abs(i.amount)
	if !slices.ContainsFunc(t.amounts, func(m money) bool { return m.currency == i.currency && m.value.Cmp(want) == 0 }) {
		return 0
	}
	from, to := i.window()
	if t.date.Before(from) || t.date.After(to) {
		return 0
	}
	s := scoreAmount
	if i.iban != "" && i.iban == t.iban {
		s += scoreIBAN
	}
	s += max(similar(i.correspondent, t.counterparty), similar(i.correspondent, t.title))
	if n := compact(i.number); len(n) >= minNumberLen && strings.Contains(compact(t.text), n) {
		s += scoreNumber
	}
	// Between the invoice and its due date every day is as good.
	off := 0.0
	if t.date.Before(i.date) {
		off = i.date.Sub(t.date).Hours() / 24
	} else if last := to.AddDate(0, 0, -daysAfter); t.date.After(last) {
		off = t.date.Sub(last).Hours() / 24
	}
	s += scoreDate * max(0, 1-off/daysAfter)
	return s
}

// compact leaves letters and digits, for numbers written in different ways.
func compact(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToUpper(r)
		}
		return -1
	}, s)
}

var (
	umlauts = strings.NewReplacer("ä", "ae", "ö", "oe", "ü", "ue", "ß", "ss", "é", "e", "è", "e", "á", "a", "à", "a", "ç", "c")

	// Words that say nothing about who it is.
	fillers = map[string]bool{"gmbh": true, "mbh": true, "ag": true, "kg": true, "kgaa": true, "ohg": true, "gbr": true, "ug": true, "se": true, "eg": true,
		"ev": true, "co": true, "und": true, "and": true, "der": true, "die": true, "das": true, "the": true, "inc": true, "ltd": true, "llc": true,
		"sarl": true, "bv": true, "deutschland": true, "germany": true, "europe": true, "haftungsbeschraenkt": true}
)

func nameWords(s string) (words []string) {
	for _, w := range strings.FieldsFunc(umlauts.Replace(strings.ToLower(s)), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if len(w) > 1 && !fillers[w] {
			words = append(words, w)
		}
	}
	return words
}

// similar compares names: banks shorten them, add places and drop legal forms.
func similar(a, b string) float64 {
	x, y := nameWords(a), nameWords(b)
	if len(x) > len(y) {
		x, y = y, x
	}
	common, long := 0, false
	for _, w := range x {
		if slices.Contains(y, w) {
			common++
			long = long || len(w) >= 4
		}
	}
	switch {
	case common > 0 && common == len(x) && (long || len(x) == len(y)):
		return scoreName
	case long:
		return scorePartly
	}
	return 0
}
