package ingest

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/ingest/clean"
	"aktenfuchs/internal/model"
)

var (
	ibanText    = regexp.MustCompile(`\b[A-Z]{2}\d{2}(?:[ \x{00A0}]?[A-Z0-9]{4}){2,7}(?:[ \x{00A0}]?[A-Z0-9]{1,3})?\b`)
	creditTitle = regexp.MustCompile(`(?i)^(?:rechnungskorrektur|stornorechnung|gutschrift|credit (?:note|memo))(?:\s*(?:nr\.?|no\.?|nummer|number|#|:|zur?\b|vom\b|for\b|-|–).*|\s+[\pL\d/-]*\d)?$`)
	centsAtEnd  = regexp.MustCompile(`\d[.,]\d{2}(?:\s*(?:€|EUR|[+H]))?$`)
	monthOnly   = regexp.MustCompile(`(?:^|[^\pL\d./-])(\d{1,2}|\pL{3,9})\.?[ /.](\d{4})\b`)
	digits      = regexp.MustCompile(`[0-9]+`)
)

// dateInText reports whether the text has the date in any common form. A month
// stands for its first and its last day.
func dateInText(day model.Date, text string) bool {
	for _, form := range dateForms {
		for _, m := range form.re.FindAllStringSubmatch(text, -1) {
			if d, ok := makeDate(m[form.day], m[form.month], m[form.year], true); ok && d == day {
				return true
			}
			if d, ok := makeDate(m[form.month], m[form.day], m[form.year], false); ok && d == day && strings.Contains(m[0], "/") { // American
				return true
			}
		}
	}
	t := day.Time()
	if t.Day() != 1 && t.AddDate(0, 0, 1).Day() != 1 {
		return false
	}
	for _, m := range monthOnly.FindAllStringSubmatch(text, -1) {
		if year, _ := strconv.Atoi(m[2]); year != t.Year() {
			continue
		}
		if n, _ := strconv.Atoi(m[1]); time.Month(n) == t.Month() || monthNames[strings.ToLower(m[1])] == t.Month() {
			return true
		}
	}
	return false
}

// isCreditNote reports whether a heading near the top says so. A line of a bank
// statement with an amount does not count.
func isCreditNote(text string) bool {
	i := 0
	for line := range strings.Lines(text) {
		if line = strings.Trim(strings.TrimSpace(line), "#*|_ "); line == "" {
			continue
		}
		if i++; i > 25 {
			break
		}
		if len(line) < 100 && creditTitle.MatchString(line) && !centsAtEnd.MatchString(line) {
			return true
		}
	}
	return false
}

// negative turns the sign of the amounts of a credit note, so that sums come
// out right. They are printed without one.
func negative(amount string) string {
	if strings.HasPrefix(amount, "-") || strings.Trim(amount, "0.") == "" {
		return amount
	}
	return "-" + amount
}

// ibansIn returns the valid IBANs of a text. A match can have taken a word too
// much, so shorter ones are tried, too.
func ibansIn(text string) (out []string) {
	seen := map[string]bool{}
	for _, m := range ibanText.FindAllString(text, 200) {
		s := clean.IBAN(m)
		if n, ok := clean.IBANLengths[s[:2]]; ok && len(s) > n {
			s = s[:n]
		}
		if clean.ValidIBAN(s) && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// inText reports whether the digits of an amount or number appear in the text,
// however it separates them. The AI sometimes invents what it does not find.
func inText(value, text string) bool {
	parts := digits.FindAllString(value, -1)
	if len(parts) == 0 {
		return true
	}
	whole := strings.TrimLeft(parts[0], "0")
	if whole == "" {
		whole = "0"
	}
	want := whole
	if len(parts) > 1 && strings.Trim(parts[1], "0") != "" {
		want += (parts[1] + "0")[:max(2, len(parts[1]))]
	}
	flat := strings.Map(func(r rune) rune {
		if strings.ContainsRune(".,'’ \u00A0", r) {
			return -1
		}
		return r
	}, text)
	return strings.Contains(flat, want)
}

// writeFact stores a fact unless a better source has set it already.
func writeFact(ctx context.Context, tx pgx.Tx, document model.ID, f model.Fact) error {
	_, err := tx.Exec(ctx, `insert into facts (document_id, key, type, value, currency, source, confidence)
		values ($1, $2, $3, $4, nullif($5, ''), $6, $7)
		on conflict (document_id, key) do update set type = excluded.type, value = excluded.value, currency = excluded.currency,
			source = excluded.source, confidence = excluded.confidence
		where array_position(array['local', 'ai', 'einvoice', 'import', 'user'], facts.source)
			<= array_position(array['local', 'ai', 'einvoice', 'import', 'user'], excluded.source)`,
		document, f.Key, string(f.Type), f.Value, f.Currency, string(f.Source), f.Confidence)
	return err
}
