package ingest

import (
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"aktenfuchs/internal/model"
)

// What can be found out on this machine, for documents without AI and until the
// AI has answered.

const maxTitle = 120

var (
	german  = wordSet(`der die das und ist nicht mit für von den dem des ein eine einen einer wir sie ihr ihre ihren ihnen auf zu zur zum im am bei werden wird bitte haben ich oder auch als nach durch über bis aus sehr geehrte vielen dank rechnung betrag datum`)
	english = wordSet(`the and is not with for of to in on we you your our please thank have has my this that are be by from was were or as at an will if any dear invoice amount date`)
	// More languages, only to tell text from garbage.
	others = wordSet(`le la les des et est pour dans une un du au el los las y en con por para il di che per una del i w z na do nie się de het een van op met je a o e da em`)

	replyPrefix = regexp.MustCompile(`(?i)^\s*(?:(?:re|aw|fwd?|wg|antw|sv|tr|rif)\s*(?:\[\d+\])?\s*:|\[(?:extern|external|ext)\])\s*`)
	// Names that a scanner, a camera or a careless sender gives.
	genericName = regexp.MustCompile(`(?i)^(?:` +
		`(?:img|dsc[nf]?|pxl|image|bild|foto|photo|picture|scan(?:ned)?|scn|doc(?:ument)?|dokument|datei|file|attachment|anhang|anlage|unbenannt|untitled|noname|unnamed|page|seite|kopie|copy|export|download|print|ausdruck|signal|whatsapp image|screenshot|bildschirmfoto|camscanner|adobe scan|clip|rechnung|invoice|beleg|receipt|brief|letter|rg|mail|email|e-mail|message|nachricht)?` +
		`[\s\d_.,:()#-]*(?:(?:at|um|von|from|vom|of|uhr|am|pm|wa|kopie|copy|a4|dpi)[\s\d_.,:()#-]*)*` +
		`|[0-9a-f]{8}-?[0-9a-f-]{12,}|[\d\s_.-]+|sk[mc]_\w+|kmbt_?\w+|scan[ _-]?(?:to|from|von|an)\b.*|(?:message|nachricht) (?:from|von) .*(?:mfp|printer|drucker|kyocera|brother|canon|epson|ricoh|hp).*|kein betreff|no subject)$`)
	headline = regexp.MustCompile(`(?i)(?:^|[^\pL])(?:[\pL-]*(?:rechnung|mahnung|zahlungserinnerung|gutschrift|quittung|bescheid|bescheinigung|vertrag|kündigung|angebot|auftragsbestätigung|lieferschein|kontoauszug|abrechnung|versicherungsschein|zeugnis|urkunde|befund|arztbrief|einladung|mitteilung|vereinbarung|vollmacht|garantie|antrag)|invoice|receipt|reminder|statement|contract|agreement|certificate|quote|offer|policy|warranty|report|notice)(?:$|[^\pL])`)

	monthNames = map[string]time.Month{
		"januar": 1, "january": 1, "jan": 1, "jänner": 1, "februar": 2, "february": 2, "feb": 2, "märz": 3, "maerz": 3, "mrz": 3, "mär": 3, "march": 3, "mar": 3,
		"april": 4, "apr": 4, "mai": 5, "may": 5, "juni": 6, "june": 6, "jun": 6, "juli": 7, "july": 7, "jul": 7, "august": 8, "aug": 8,
		"september": 9, "sept": 9, "sep": 9, "oktober": 10, "october": 10, "okt": 10, "oct": 10, "november": 11, "nov": 11, "dezember": 12, "december": 12, "dez": 12, "dec": 12,
	}
	dateForms = []struct {
		re               *regexp.Regexp
		day, month, year int
	}{
		{regexp.MustCompile(`\b(\d{1,2})[ \x{00A0}]?\.[ \x{00A0}]?(\d{1,2})[ \x{00A0}]?\.[ \x{00A0}]?['’]?(\d{4}|\d{2})\b`), 1, 2, 3},
		{regexp.MustCompile(`\b(\d{4})[-/](\d{2})[-/](\d{2})(?:\b|[T_])`), 3, 2, 1},
		{regexp.MustCompile(`\b(\d{1,2})(?:\.|st|nd|rd|th|[ \x{00A0}])[\s\x{00A0}]*(\pL{3,9})\.?,?[\s\x{00A0}]+(\d{4})\b`), 1, 2, 3},
		{regexp.MustCompile(`\b(\pL{3,9})\.?\s+(\d{1,2})(?:st|nd|rd|th)?,?\s+(\d{4})\b`), 2, 1, 3},
		{regexp.MustCompile(`\b(\d{1,2})[/-](\d{1,2})[/-](\d{4})\b`), 1, 2, 3},
	}
	dateLabel = regexp.MustCompile(`(?i)rechnungsdatum|belegdatum|briefdatum|ausstellungsdatum|ausgestellt am|\bdatum\b|invoice date|issue date|date of issue|\bdated?\b|\pL, (?:den )?\d`)
	notIssue  = regexp.MustCompile(`(?i)geburt|geb\.|born|birth|fällig|zahlbar|bis zum|bis spätestens|\bdue\b|gültig|valid|zeitraum|period|lieferdatum|leistungsdatum|kündig|expir`)
)

func wordSet(s string) map[string]bool {
	set := map[string]bool{}
	for _, w := range strings.Fields(s) {
		set[w] = true
	}
	return set
}

func words(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) })
}

// guessLang counts common words. It returns "" if there is nothing to go by.
func guessLang(text string) string {
	de, en := 0, 0
	for i, w := range words(clipText(text)) {
		if i > 20000 {
			break
		}
		if german[w] {
			de++
		}
		if english[w] {
			en++
		}
	}
	switch {
	case de+en < 3:
		return ""
	case en > de:
		return "en"
	}
	return "de"
}

// fallbackTitle makes a title from the subject of a mail, the name of the file
// or a headline in the text, whichever says something first.
func fallbackTitle(name, subject, text string) string {
	for {
		short := replyPrefix.ReplaceAllString(subject, "")
		if short == subject {
			break
		}
		subject = short
	}
	stem := name
	if ext := path.Ext(name); len(ext) > 1 && len(ext) <= 6 {
		stem = strings.TrimSuffix(name, ext)
	}
	stem = strings.Join(strings.Fields(strings.ReplaceAll(stem, "_", " ")), " ")
	generic := func(s string) bool { return utf8.RuneCountInString(s) < 3 || genericName.MatchString(s) }
	if !generic(stem) && !strings.Contains(stem, " ") && strings.Count(stem, "-") > 1 {
		stem = strings.ReplaceAll(stem, "-", " ")
	}
	isMail := strings.HasSuffix(strings.ToLower(name), ".eml")
	if !isMail && !generic(stem) {
		return oneLine(stem, maxTitle)
	}
	if subject = strings.TrimSpace(subject); !generic(subject) {
		return oneLine(subject, maxTitle)
	}
	if h := findHeadline(text); h != "" {
		return h
	}
	return oneLine(orElse(orElse(stem, subject), "Dokument"), maxTitle)
}

// findHeadline looks for a short line that names the sort of document.
func findHeadline(text string) string {
	i := 0
	for line := range strings.Lines(text) {
		line = strings.Trim(strings.TrimSpace(line), "#*|_ ")
		if line == "" {
			continue
		}
		if i++; i > 60 {
			break
		}
		if n := utf8.RuneCountInString(line); n >= 5 && n <= 90 && headline.MatchString(line) && !strings.HasSuffix(line, ",") {
			line = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(line, "Betreff:"), "Subject:"))
			return oneLine(line, maxTitle)
		}
	}
	return ""
}

// guessDate finds the date a letter was written: one with a label, else the
// first one near the top. Dates in the future are something else.
func guessDate(text string, now time.Time) model.Date {
	limit := now.AddDate(0, 0, 1)
	var first model.Date
	i := 0
	for line := range strings.Lines(text) {
		if line = strings.TrimSpace(line); line == "" {
			continue
		}
		if i++; i > 120 {
			break
		}
		if len(line) > 1000 {
			line = strings.ToValidUTF8(line[:1000], "")
		}
		for _, form := range dateForms {
			loc := form.re.FindStringSubmatchIndex(line)
			if loc == nil {
				continue
			}
			m := form.re.FindStringSubmatch(line)
			d, ok := makeDate(m[form.day], m[form.month], m[form.year], strings.Contains(m[0], "/") && guessLang(text) == "en")
			if !ok || d.Time().After(limit) || d.Time().Year() < 1950 || notIssue.MatchString(line[:loc[0]]) {
				continue
			}
			if dateLabel.MatchString(line[:min(len(line), loc[0]+1)]) {
				return d
			}
			if first == "" && i <= 60 {
				first = d
			}
		}
	}
	return first
}

// makeDate checks the parts of a date. 03/04/2025 is the third of April, as
// everywhere but in the US; only what cannot be a month tells otherwise.
func makeDate(day, month, year string, english bool) (model.Date, bool) {
	d, err := strconv.Atoi(day)
	if err != nil {
		return "", false
	}
	mon, ok := monthNames[strings.ToLower(month)]
	if !ok {
		n, err := strconv.Atoi(month)
		if err != nil {
			return "", false
		}
		if n > 12 && d <= 12 && english {
			n, d = d, n
		}
		mon = time.Month(n)
	}
	y, err := strconv.Atoi(year)
	if err != nil {
		return "", false
	}
	if y < 100 {
		if y += 2000; y > time.Now().Year()+20 {
			y -= 100
		}
	}
	t := time.Date(y, mon, d, 0, 0, 0, 0, time.UTC)
	if t.Day() != d || t.Month() != mon {
		return "", false
	}
	return model.DateOf(t), true
}

// readable reports whether the text of a PDF page is text. Some PDFs have
// fonts without a table of characters, or a bad OCR layer.
func readable(text string) bool {
	total, good, bad := 0, 0, 0
	for _, r := range text {
		switch {
		case unicode.IsSpace(r):
			continue
		case r == utf8.RuneError, unicode.Is(unicode.Co, r), unicode.IsControl(r):
			bad++
		case unicode.IsLetter(r), unicode.IsDigit(r), strings.ContainsRune(`.,;:!?()/%€$£§&@+-–—"'„“”’*=#|<>[]_•·°`, r):
			good++
		}
		total++
	}
	if total == 0 {
		return true
	}
	if bad*20 > total || good*10 < total*8 || strings.Count(text, "(cid:")*20 > total {
		return false
	}
	// Shifted characters look like letters but make no words.
	count, vowels, common, broken := 0, 0, 0, 0
	for _, token := range strings.Fields(text) {
		letters, inner := 0, false
		var before rune
		for _, r := range token {
			if unicode.IsLetter(r) {
				letters++
			}
			if unicode.IsUpper(r) && unicode.IsLower(before) || unicode.IsDigit(r) && unicode.IsLetter(before) {
				inner = true
			}
			before = r
		}
		if letters < 2 {
			continue
		}
		count++
		w := strings.Trim(strings.ToLower(token), ".,;:!?()\"'„“")
		if strings.ContainsAny(w, "aeiouyäöüàâéèêëïîôûùáíóúąęø") {
			vowels++
		}
		if german[w] || english[w] || others[w] {
			common++
		}
		if inner {
			broken++
		}
	}
	switch {
	case count >= 15 && vowels*2 < count:
		return false
	case count >= 40 && common == 0 && broken*5 > count:
		return false
	case count >= 80 && common == 0:
		return false
	}
	return true
}
