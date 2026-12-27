package fakeai

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"aktenfuchs/internal/model"
)

const isoDate = "2006-01-02"

// letter is what the rules find in the text of a document.
type letter struct {
	lang   string // de, en
	kind   *kind
	topic  *topic // nil if none fits
	sender string
	title  string
	date   string
	facts  []fact
}

type fact struct{ key, typ, value, currency string }

func (l *letter) fact(key string) (fact, bool) {
	i := slices.IndexFunc(l.facts, func(f fact) bool { return f.key == key })
	if i < 0 {
		return fact{}, false
	}
	return l.facts[i], true
}

// kind is a sort of document. The first one with a hit in the text wins, so
// the special ones come first.
type kind struct {
	key, de, en string
	words       *regexp.Regexp
	tags        []string // names such a document is often filed under
}

// topic is a subject; key, de and en are the built-in categories.
type topic struct {
	key, de, en string
	words       *regexp.Regexp
	prefix      string // German compound: Strom + Rechnung
	tags        []string
}

var (
	kinds = []*kind{
		{"reminder", "Mahnung", "Payment reminder", word(`mahnung|zahlungserinnerung|payment reminder|overdue notice`), []string{"mahnung", "reminder"}},
		{"payslip", "Gehaltsabrechnung", "Payslip", word(`gehaltsabrechnung|lohnabrechnung|entgeltabrechnung|payslip|pay slip`), []string{"gehalt", "lohn", "payslip", "salary"}},
		{"notice", "Bescheid", "Notice", word(`\w*bescheid|tax assessment|assessment notice`), []string{"bescheid", "behörde", "notice"}},
		{"termination", "Kündigung", "Cancellation", word(`kündigungsbestätigung|bestätigung ihrer kündigung|cancellation confirmed`), []string{"kündigung", "vertrag", "cancellation"}},
		{"invoice", "Rechnung", "Invoice", word(`\w*rechnung|rechnungsnummer|invoice|quittung|kassenbon|receipt`), []string{"rechnung", "invoice", "beleg", "receipt"}},
		{"warranty", "Garantie", "Warranty", word(`garantieschein|garantiekarte|garantie|warranty`), []string{"garantie", "warranty"}},
		{"policy", "Versicherungsschein", "Insurance policy", word(`versicherungsschein|police|insurance policy|policy schedule`), []string{"versicherung", "police", "insurance"}},
		{"contract", "Vertrag", "Contract", word(`\w*vertrag|vereinbarung|contract|agreement|lease`), []string{"vertrag", "contract"}},
		{"report", "Befund", "Medical report", word(`befund|arztbrief|laborbericht|medical report|test results`), []string{"befund", "arzt", "medical"}},
		{"certificate", "Zeugnis", "Certificate", word(`zeugnis|urkunde|bescheinigung|certificate`), []string{"zeugnis", "bescheinigung", "certificate"}},
	}
	plainLetter = &kind{"letter", "Schreiben", "Letter", nil, []string{"brief", "schreiben", "letter"}}

	topics = []*topic{
		{"electricity", "Strom", "Electricity", word(`strom\w*|ökostrom|kwh|electricity|power supply`), "Strom", []string{"energie", "energy"}},
		{"heating", "Gas/Heizung", "Gas/heating", word(`gas|erdgas\w*|gasrechnung|heizung\w*|heizkosten\w*|fernwärme|heating`), "Heizkosten", []string{"energie", "heizung", "energy"}},
		{"water", "Wasser", "Water", word(`wasser\w*|trinkwasser\w*|abwasser\w*|water|sewage`), "Wasser", []string{"nebenkosten"}},
		{"telecom", "Internet/Telefon", "Internet/phone", word(`internet\w*|dsl|glasfaser\w*|mobilfunk\w*|telefon(?:rechnung|tarif|anschluss)|broadband|mobile plan|fibre`), "Telefon", []string{"internet", "telefon", "handy", "phone"}},
		{"insurance", "Versicherung", "Insurance", word(`\w*versicherung|versicherungs\w+|haftpflicht\w*|insurance|premium`), "Versicherungs", []string{"versicherung", "insurance"}},
		{"housing", "Miete/Wohnen", "Rent/housing", word(`miet\w+|wohnung\w*|nebenkosten\w*|kaltmiete|hausverwaltung|rent|tenancy|landlord`), "Miet", []string{"miete", "wohnung", "rent", "housing"}},
		{"craftsmen", "Handwerker", "Craftsmen", word(`handwerk\w*|monteur\w*|reparatur\w*|montage|arbeitszeit|werkstatt|sanitär\w*|elektriker\w*|maler\w*|repair|plumb\w+|labour`), "Handwerker", []string{"reparatur", "handwerker", "repair"}},
		{"health", "Gesundheit", "Health", word(`arzt\w*|ärzt\w*|zahn\w*|praxis|patient\w*|behandlung\w*|apotheke\w*|klinik\w*|befund|doctor|dental|medical|treatment`), "Arzt", []string{"arzt", "gesundheit", "doctor", "health"}},
		{"tax", "Steuer", "Tax", word(`finanzamt|einkommensteuer\w*|steuer(?:bescheid|nummer|erklärung|berater)\w*|income tax|tax return|tax office`), "Steuer", []string{"steuer", "finanzamt", "tax"}},
		{"shopping", "Einkauf", "Shopping", word(`bestellung\w*|bestellnummer|artikel\w*|lieferschein|versandkosten|warenkorb|order|shipping|item|items`), "Einkaufs", []string{"einkauf", "shopping", "online"}},
	}
	otherTopic = &topic{"other", "Sonstiges", "Other", nil, "", nil}

	money        = regexp.MustCompile(`(€|EUR|\$|USD|£|GBP|CHF)?[ \t]*(-?(?:\d{1,3}(?:[.,'’ ]\d{3})+|\d+)[.,]\d{2})[ \t]*(€|EUR|\$|USD|£|GBP|CHF)?`)
	grossLabel   = regexp.MustCompile(`(?i)gesamtbetrag|rechnungsbetrag|endbetrag|zahlbetrag|zu zahlen|offener betrag|gesamtsumme|jahresbeitrag|bruttobetrag|amount due|total due|grand total|balance due`)
	offerTitle   = regexp.MustCompile(`(?im)^\W*(?:angebot|kostenvoranschlag|offer|quotation)\b`)
	weakLabel    = regexp.MustCompile(`(?i)\b(?:summe|brutto|gesamt|total|beitrag|betrag|auszahlung)\b`)
	netLabel     = regexp.MustCompile(`(?i)\bnetto\w*|\bsubtotal\b|\bnet (?:amount|total)\b|zwischensumme`)
	taxLabel     = regexp.MustCompile(`(?i)\bmwst|\bust\b|mehrwertsteuer|umsatzsteuer|\bvat\b|sales tax`)
	notAmount    = regexp.MustCompile(`(?i)\bnummer\b|\bnr\.|\bno\.`)
	dateDE       = regexp.MustCompile(`\b(\d{1,2})\.[ ]?(\d{1,2})\.[ ]?(\d{4}|\d{2})\b`)
	dateISO      = regexp.MustCompile(`\b(\d{4})-(\d{2})-(\d{2})\b`)
	dateSlash    = regexp.MustCompile(`\b(\d{1,2})/(\d{1,2})/(\d{4})\b`)
	dateDayFirst = regexp.MustCompile(`(?i)\b(\d{1,2})(?:\.|st|nd|rd|th)?\s+(` + monthNames() + `)\.?,?\s+(\d{4})\b`)
	dateMonth    = regexp.MustCompile(`(?i)\b(` + monthNames() + `)\s+(\d{1,2})(?:st|nd|rd|th)?,?\s+(\d{4})\b`)
	dateLabel    = regexp.MustCompile(`(?i)rechnungsdatum|belegdatum|ausgestellt|\bdatum\b|invoice date|issue date|issued|\bdate\b|, den |\bdated\b`)
	dueLabel     = regexp.MustCompile(`(?i)zahlbar bis|fällig|zahlen sie bis|überweisen sie .*bis|zahlungsziel|bis zum|bis spätestens|due (?:date|by|on)|payable by|pay by|payment due`)
	endLabel     = regexp.MustCompile(`(?i)vertragsende|laufzeit bis|läuft bis|endet am|gültig bis|contract end|ends on|valid until|expires`)
	cancelLabel  = regexp.MustCompile(`(?i)kündbar bis|kündigen sie bis|kündigung bis|spätestens zum .* kündig|cancel by|cancel before|notice by`)
	warrantyEnd  = regexp.MustCompile(`(?i)garantie (?:bis|endet)|warranty (?:until|expires|ends)`)
	warrantyFor  = regexp.MustCompile(`(?i)(?:garantie|warranty)[^\n.]{0,40}?(\d+)\s*(monat\w*|jahr\w*|months?|years?)|(\d+)[ -](monat\w*|jahr\w*|months?|years?)[^\n.]{0,20}(?:garantie|warranty)`)
	noticeFor    = regexp.MustCompile(`(?i)(?:kündigungsfrist|notice period|frist)[^\n.\d]{0,40}?(\d+|einem?r?|zwei|drei|vier|sechs|one|two|three|four|six)\s+(tag\w*|woche\w*|monat\w*|days?|weeks?|months?)|(\d+|one|two|three|four|six)\s+(days?|weeks?|months?)['’]? notice`)
	ibanText     = regexp.MustCompile(`\b[A-Z]{2}\d{2}(?: ?[A-Z0-9]{4}){3,7}(?: ?[A-Z0-9]{1,3})?\b`)
	invoiceNo    = regexp.MustCompile(`(?i)(?:rechnungs-?(?:nummer|nr\.?)|rechnung nr\.?|invoice (?:number|no\.?|#)|belegnummer|receipt no\.?)[ \t]*[:#]?[ \t]*([A-Z0-9][A-Z0-9./-]{2,30})`)
	customerNo   = regexp.MustCompile(`(?i)(?:kunden-?(?:nummer|nr\.?)|customer (?:number|no\.?|id)|versicherungsnummer|policy number|vertrags-?(?:nummer|nr\.?)|contract number)[ \t]*[:#]?[ \t]*([A-Z0-9][A-Z0-9./-]{2,30})`)
	company      = regexp.MustCompile(`\b(?:GmbH|AG|KG|OHG|UG|e\.\s?V\.|eG|SE|GbR|mbH|Ltd|Limited|Inc|LLC|PLC|plc)\b|(?i)stadtwerke|versicherung|finanzamt|praxis|schule|gymnasium|klinik|sparkasse|\bbank\b|werkstatt|apotheke|universität|\bcouncil\b|\bschool\b|\binsurance\b|\bstadt \w+|gemeinde|hausverwaltung|kindergarten|kita\b`)
	senderLabel  = regexp.MustCompile(`(?im)^(?:von|from|absender|sender)\s*:\s*(.+)$`)
	subjectLabel = regexp.MustCompile(`(?im)^(?:betreff|subject|re)\s*:\s*(.+)$`)
	greeting     = regexp.MustCompile(`(?i)^(?:sehr geehrte|liebe|hallo|guten tag|dear|hello|hi)\b`)
	mailAddress  = regexp.MustCompile(`\s*<[^>]*>`)
	markup       = regexp.MustCompile(`(?m)^#{1,6}\s+|\*\*|^\s*\|\s*|\s*\|\s*$`)
	months       = map[string]int{
		"januar": 1, "january": 1, "jan": 1, "februar": 2, "february": 2, "feb": 2, "märz": 3, "march": 3, "mar": 3, "april": 4, "apr": 4,
		"mai": 5, "may": 5, "juni": 6, "june": 6, "jun": 6, "juli": 7, "july": 7, "jul": 7, "august": 8, "aug": 8, "september": 9, "sep": 9,
		"oktober": 10, "october": 10, "oct": 10, "okt": 10, "november": 11, "nov": 11, "dezember": 12, "december": 12, "dec": 12, "dez": 12,
	}
	numerals = map[string]int{"ein": 1, "eine": 1, "einem": 1, "einer": 1, "one": 1, "zwei": 2, "two": 2, "drei": 3, "three": 3, "vier": 4, "four": 4, "sechs": 6, "six": 6}
	monthsDE = []string{"Januar", "Februar", "März", "April", "Mai", "Juni", "Juli", "August", "September", "Oktober", "November", "Dezember"}

	german  = wordSet("der die das und ist nicht mit für von den dem ein eine wir sie ihr ihre ihren ihnen auf zu im am bis bei werden wird bitte vielen dank wie viel was wo wann welche haben ich mein meine unser unsere rechnung betrag datum")
	english = wordSet("the and is not with for of to in on we you your our please thank thanks how much many what where when which have has my this that are be by from was were invoice amount date did do")
)

func word(pattern string) *regexp.Regexp {
	return regexp.MustCompile(`(?i)(?:^|[^\pL\pN])(` + pattern + `)(?:$|[^\pL\pN])`)
}

func monthNames() string {
	return `januar|january|jan|februar|february|feb|märz|march|mar|april|apr|mai|may|juni|june|jun|juli|july|jul|august|aug|september|sep|oktober|october|okt|oct|november|nov|dezember|december|dez|dec`
}

// understand reads a letter or an invoice.
func understand(text string) *letter {
	text = markup.ReplaceAllString(strings.ReplaceAll(text, "\u00a0", " "), "")
	lines := make([]string, 0, 64)
	for l := range strings.Lines(text) {
		if l = strings.TrimSpace(strings.ReplaceAll(l, "|", " ")); l != "" {
			lines = append(lines, l)
		}
	}
	l := &letter{lang: language(text), kind: kindOf(lines), topic: topicOf(text)}
	l.sender = senderOf(text, lines)
	l.date = dateOf(lines)
	l.facts = factsOf(l, text, lines)
	l.title = titleOf(l, text, lines)
	return l
}

func language(text string) string {
	de, en := 0, 0
	for _, w := range words(text) {
		if german[w] {
			de++
		}
		if english[w] {
			en++
		}
	}
	if strings.ContainsAny(text, "äöüÄÖÜß") {
		de++
	}
	if en > de {
		return "en"
	}
	return "de"
}

func kindOf(lines []string) *kind {
	// Headings say what a letter is; the rest only mentions other papers.
	for _, part := range []string{strings.Join(lines[:min(len(lines), 12)], "\n"), strings.Join(lines, "\n")} {
		for _, k := range kinds {
			if k.words.MatchString(part) {
				return k
			}
		}
	}
	return plainLetter
}

func topicOf(text string) *topic {
	var best *topic
	most := 0
	for _, t := range topics {
		if n := len(t.words.FindAllStringIndex(text, -1)); n > most {
			best, most = t, n
		}
	}
	return best
}

func senderOf(text string, lines []string) string {
	if m := senderLabel.FindStringSubmatch(text); m != nil {
		if s := strings.Trim(mailAddress.ReplaceAllString(m[1], ""), ` "`); s != "" {
			return s
		}
	}
	clean := func(s string) string {
		s, _, _ = strings.Cut(s, " · ")
		s, _, _ = strings.Cut(s, " • ")
		s, _, _ = strings.Cut(s, ", ")
		return strings.Trim(s, " ,-–")
	}
	head := lines[:min(len(lines), 10)]
	for _, l := range slices.Concat(head, lines[max(0, len(lines)-5):]) {
		if company.MatchString(l) && len([]rune(l)) < 90 && !strings.Contains(l, ":") && !greeting.MatchString(l) {
			return clean(l)
		}
	}
	for _, l := range head {
		letters := strings.IndexFunc(l, unicode.IsLetter) == 0
		if letters && len([]rune(l)) < 60 && !strings.Contains(l, ":") && !greeting.MatchString(l) && findDate(l) == "" && kindOf([]string{l}) == plainLetter {
			return clean(l)
		}
	}
	return ""
}

func dateOf(lines []string) string {
	for _, l := range lines {
		if dateLabel.MatchString(l) && !dueLabel.MatchString(l) {
			if d := findDate(l); d != "" {
				return d
			}
		}
	}
	for _, l := range lines {
		if d := findDate(l); d != "" && !dueLabel.MatchString(l) && !endLabel.MatchString(l) {
			return d
		}
	}
	return ""
}

func findDate(s string) string {
	number := func(s string) int { n, _ := strconv.Atoi(s); return n }
	valid := func(y, m, d int) string {
		if y < 100 {
			y += 2000
		}
		t := time.Date(y, time.Month(m), d, 0, 0, 0, 0, time.UTC)
		if y < 1900 || y > 2100 || int(t.Month()) != m || t.Day() != d {
			return ""
		}
		return t.Format(isoDate)
	}
	if m := dateISO.FindStringSubmatch(s); m != nil {
		return valid(number(m[1]), number(m[2]), number(m[3]))
	}
	if m := dateDE.FindStringSubmatch(s); m != nil {
		return valid(number(m[3]), number(m[2]), number(m[1]))
	}
	if m := dateDayFirst.FindStringSubmatch(s); m != nil {
		return valid(number(m[3]), months[strings.ToLower(m[2])], number(m[1]))
	}
	if m := dateMonth.FindStringSubmatch(s); m != nil {
		return valid(number(m[3]), months[strings.ToLower(m[1])], number(m[2]))
	}
	if m := dateSlash.FindStringSubmatch(s); m != nil {
		return valid(number(m[3]), number(m[2]), number(m[1]))
	}
	return ""
}

type amount struct{ value, currency string }

// amounts finds sums of money in a line, as plain decimals.
func amounts(line string) []amount {
	var out []amount
	for _, m := range money.FindAllStringSubmatchIndex(line, -1) {
		start, end := m[4], m[5]
		if start > 0 && strings.ContainsRune("0123456789.,/-", rune(line[start-1])) ||
			end < len(line) && strings.ContainsRune("0123456789/%", rune(line[end])) ||
			end+1 < len(line) && line[end] == '.' && line[end+1] >= '0' && line[end+1] <= '9' ||
			strings.HasPrefix(strings.TrimLeft(line[end:], " "), "%") {
			continue
		}
		digits := strings.Map(func(r rune) rune {
			if r >= '0' && r <= '9' || r == '-' {
				return r
			}
			return -1
		}, line[start:end])
		a := amount{value: digits[:len(digits)-2] + "." + digits[len(digits)-2:]}
		for _, g := range []int{2, 6} {
			if m[g] >= 0 && a.currency == "" {
				a.currency = currencyCode(line[m[g]:m[g+1]])
			}
		}
		out = append(out, a)
	}
	return out
}

func currencyCode(s string) string {
	switch s {
	case "€":
		return "EUR"
	case "$":
		return "USD"
	case "£":
		return "GBP"
	}
	return s
}

func factsOf(l *letter, text string, lines []string) []fact {
	var facts []fact
	add := func(key, value, currency string) {
		if value != "" {
			facts = append(facts, fact{key, string(model.FactTypes[key]), value, currency})
		}
	}
	// The last amount next to the label counts; scans put it on the next line.
	find := func(label *regexp.Regexp) (a amount) {
		for i, line := range lines {
			if !label.MatchString(line) || notAmount.MatchString(line) {
				continue
			}
			found := amounts(line)
			if len(found) == 0 && i+1 < len(lines) && len([]rune(line)) < 40 {
				found = amounts(lines[i+1])
			}
			if len(found) > 0 {
				a = found[len(found)-1]
			}
		}
		return a
	}
	day := func(label *regexp.Regexp) string {
		for i, line := range lines {
			at := label.FindStringIndex(line)
			if at == nil {
				continue
			}
			if d := findDate(line[at[0]:]); d != "" {
				return d
			}
			if d := findDate(line); d != "" {
				return d
			}
			if i+1 < len(lines) {
				if d := findDate(lines[i+1]); d != "" {
					return d
				}
			}
		}
		return ""
	}

	currency := ""
	for _, line := range lines {
		for _, a := range amounts(line) {
			if currency == "" {
				currency = a.currency
			}
		}
	}
	if currency == "" {
		currency = "EUR"
	}
	gross := find(grossLabel)
	if l.kind.key == "payslip" { // nothing to pay
		gross = amount{}
	} else if gross.value == "" {
		gross = find(weakLabel)
	}
	if gross.value == "" && (l.kind.key == "invoice" || l.kind.key == "reminder") {
		for _, line := range lines {
			for _, a := range amounts(line) {
				if cents(a.value) > cents(gross.value) {
					gross = a
				}
			}
		}
	}
	for _, m := range []struct {
		key string
		a   amount
	}{{model.FactGross, gross}, {model.FactNet, find(netLabel)}, {model.FactTax, find(taxLabel)}} {
		if m.a.currency == "" {
			m.a.currency = currency
		}
		add(m.key, m.a.value, m.a.currency)
	}
	switch {
	case gross.value == "":
	case offerTitle.MatchString(text):
		add(model.FactAmountKind, model.AmountOffer, "")
	default:
		add(model.FactAmountKind, model.AmountCost, "")
	}
	if m := invoiceNo.FindStringSubmatch(text); m != nil {
		add(model.FactInvoiceNumber, strings.TrimRight(m[1], ".-/"), "")
	}
	if m := customerNo.FindStringSubmatch(text); m != nil {
		add(model.FactCustomerNumber, strings.TrimRight(m[1], ".-/"), "")
	}
	add(model.FactDueDate, day(dueLabel), "")
	add(model.FactContractEnd, day(endLabel), "")
	add(model.FactCancelBy, day(cancelLabel), "")
	if until := day(warrantyEnd); until != "" {
		add(model.FactWarrantyUntil, until, "")
	} else if m := warrantyFor.FindStringSubmatch(text); m != nil && l.date != "" {
		n, _ := strconv.Atoi(m[1] + m[3])
		if unit := strings.ToLower(m[2] + m[4]); strings.HasPrefix(unit, "jahr") || strings.HasPrefix(unit, "year") {
			n *= 12
		}
		if t, err := time.Parse(isoDate, l.date); err == nil && n > 0 && n < 600 {
			add(model.FactWarrantyUntil, t.AddDate(0, n, 0).Format(isoDate), "")
		}
	}
	if m := noticeFor.FindStringSubmatch(text); m != nil {
		count := strings.ToLower(m[1] + m[3])
		n, err := strconv.Atoi(count)
		if err != nil {
			n = numerals[count]
		}
		switch unit := strings.ToLower(m[2] + m[4]); {
		case strings.HasPrefix(unit, "w"):
			n *= 7
		case strings.HasPrefix(unit, "m"):
			n *= 30
		}
		add(model.FactNoticePeriodDays, strconv.Itoa(n), "")
	}
	if m := ibanText.FindString(text); m != "" {
		add(model.FactIBANKey, strings.ReplaceAll(m, " ", ""), "")
	}
	return facts
}

func cents(decimal string) int64 {
	n, _ := strconv.ParseInt(strings.Replace(decimal, ".", "", 1), 10, 64)
	return n
}

func titleOf(l *letter, text string, lines []string) string {
	if m := subjectLabel.FindStringSubmatch(text); m != nil {
		return shorten(m[1], 90)
	}
	if l.kind.key != "invoice" && l.kind.key != "reminder" {
		// The line above the greeting is the subject.
		if i := slices.IndexFunc(lines, greeting.MatchString); i > 0 {
			if s := lines[i-1]; len(strings.Fields(s)) > 1 && s != l.sender && findDate(s) != s && !strings.Contains(s, ":") && len([]rune(s)) < 90 {
				return s
			}
		}
	}
	name := l.kind.en
	if l.lang == "de" {
		name = l.kind.de
		if l.topic != nil && l.topic.prefix != "" && l.kind.key == "invoice" {
			name = l.topic.prefix + "rechnung"
		}
	} else if l.topic != nil && l.kind.key == "invoice" {
		name = l.topic.en + " invoice"
	}
	if t, err := time.Parse(isoDate, l.date); err == nil && (l.kind.key == "invoice" || l.kind.key == "payslip") {
		if l.lang == "de" {
			name += fmt.Sprintf(" %s %d", monthsDE[t.Month()-1], t.Year())
		} else {
			name += t.Format(" January 2006")
		}
	}
	if l.sender != "" {
		name += " – " + l.sender
	}
	return shorten(name, 110)
}

func shorten(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return strings.TrimSpace(string(r[:n-1])) + "…"
	}
	return s
}

// words splits text into lower-case words and numbers.
func words(text string) []string {
	return strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}
