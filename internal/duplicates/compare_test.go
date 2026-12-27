package duplicates

import (
	"slices"
	"strings"
	"testing"

	"aktenfuchs/internal/model"
)

func swap(texts []string, pairs ...string) []string {
	out := slices.Clone(texts)
	for i := range out {
		out[i] = strings.NewReplacer(pairs...).Replace(out[i])
	}
	return out
}

func TestCompare(t *testing.T) {
	s := newSender(random(1), 0)
	bill := s.bill(40, 0)
	lease := contract(random(2), 77, 4)
	terms := []string{"Allgemeine Geschäftsbedingungen der Stadtwerke Fuchsbau\nStand: 01.03.2025\n" + strings.Join(sentences, "\n")}
	undated := swap(terms, "Stand: 01.03.2025", "")
	long := func(b []string) []string { return append(slices.Clone(b), terms...) } // the terms are most of the letter
	letter := []string{"Praxis Eulental\nTermin am 12.05.2025 um 10:30\nSehr geehrte Frau Beispiel,\n" + strings.Join(sentences[20:30], "\n")}
	facts := func(d Doc, date model.Date, pairs ...string) Doc {
		d.Date, d.Facts = date, map[string]string{}
		for i := 0; i < len(pairs); i += 2 {
			d.Facts[pairs[i]] = pairs[i+1]
		}
		return d
	}
	printedOn := model.Date("2018-05-01")

	for name, c := range map[string]struct {
		a, b Doc
		same bool
	}{
		"twice the same":                     {doc(bill), doc(bill), true},
		"a scan with errors":                 {doc(bill), doc(scan(random(3), bill, 0.01)), true},
		"another order of the lines":         {doc(bill), doc([]string{strings.Join(reversed(strings.Split(bill[0], "\n")), "\n")}), true},
		"divided at the end of a line":       {doc(bill), doc(swap(bill, "Rechnungsbetrag", "Rech-\nnungsbetrag")), true},
		"the iban without spaces":            {doc(bill), doc(swap(bill, s.iban, strings.ReplaceAll(s.iban, " ", ""))), true},
		"a stamp":                            {doc(bill), doc(swap(bill, "Kundennummer", "Eingegangen 7. Mai\nKundennummer")), false}, // a month: rather not
		"a note by hand":                     {doc(bill), doc(swap(bill, "Kundennummer", "bezahlt\nKundennummer")), true},
		"an empty back":                      {doc(bill), Doc{ID: "b", Pages: 2, Texts: append(slices.Clone(bill), "")}, true},
		"the next month":                     {doc(bill), doc(s.bill(41, 0)), false},
		"only the amount of a line differs":  {doc(bill), doc(swap(bill, "Grundpreis 1 Monat "+euro(s.price), "Grundpreis 1 Monat "+euro(s.price+1))), false},
		"only the number differs":            {doc(bill), doc(swap(bill, "Rechnung Nr. R-2018-", "Rechnung Nr. R-2018-9")), false},
		"only the customer number differs":   {doc(bill), doc(swap(bill, "Kundennummer ", "Kundennummer 7")), false},
		"only the recipient differs":         {doc(bill), doc(swap(bill, "Frau Anna", "Herr Ben")), false},
		"only the first name differs":        {doc(bill), doc(swap(bill, "Anna", "Ben")), false},
		"a name that is nearly the same":     {doc(bill), doc(swap(bill, "Beispiel", "Beispiele")), false},
		"the period in words":                {doc(swap(bill, "1 Monat", "Abrechnung Juni")), doc(swap(bill, "1 Monat", "Abrechnung Juli")), false},
		"a bill with the terms on its back":  {doc(long(bill)), doc(long(s.bill(41, 0))), false},
		"the same with the terms, scanned":   {doc(long(bill)), doc(scan(random(4), long(bill), 0.002)), true},
		"a reminder":                         {doc(bill), doc(swap(bill, "Rechnung Nr.", "Zahlungserinnerung zur Rechnung Nr.")), false},
		"the second and the third reminder":  {doc(swap(bill, "Rechnung Nr.", "2. Mahnung zur Rechnung Nr.")), doc(swap(bill, "Rechnung Nr.", "3. Mahnung zur Rechnung Nr.")), false},
		"a cancellation":                     {doc(bill), doc(swap(bill, "Rechnung Nr.", "Stornorechnung Nr.")), false},
		"a contract twice":                   {doc(lease), doc(scan(random(5), lease, 0.005)), true},
		"a contract with one other page":     {doc(lease), doc([]string{lease[0], lease[1], contract(random(9), 78, 4)[2], lease[3]}), false},
		"a contract with one other number":   {doc(lease), doc(swap(lease, "vom 22.", "vom 23.")), false},
		"a contract with one other word":     {doc(swap(lease, "jährlich", "monatlich")), doc(lease), false},
		"a contract without a not":           {doc(lease), doc(swap(lease, "bestehen nicht und", "bestehen und")), false},
		"a contract without its last page":   {doc(lease), doc(lease[:3]), false},
		"a letter without its second page":   {doc(append(slices.Clone(letter), "Mit freundlichen Grüßen\nSeite 2 von 2")), doc(letter), false},
		"the same, as one text":              {doc(append(slices.Clone(letter), "Mit freundlichen Grüßen\nSeite 2 von 2")), Doc{ID: "b", Texts: letter}, false},
		"the terms of two years":             {doc(terms), doc(swap(terms, "2025", "2024")), false},
		"the same terms with their date":     {doc(terms), doc(terms), true},
		"terms that nobody can tell apart":   {doc(undated), doc(undated), false},
		"an appointment one hour later":      {doc(letter), doc(swap(letter, "10:30", "11:30")), false},
		"a short note":                       {doc([]string{"Zahlung 12,50 erhalten"}), doc([]string{"Zahlung 12,50 erhalten"}), false},
		"an empty page":                      {doc([]string{""}), doc([]string{""}), false},
		"facts that contradict each other":   {facts(doc(bill), printedOn, "gross", "10.00"), facts(doc(bill), printedOn, "gross", "11.00"), false},
		"the date of the mail":               {facts(doc(bill), printedOn), facts(doc(bill), "2018-05-09"), true},
		"another date":                       {facts(doc(bill), printedOn), facts(doc(swap(bill, "01.05.2018", "02.05.2018")), "2018-05-02"), false},
		"a digit was misread":                {doc(bill), doc(swap(bill, "Umsatzsteuer 19", "Umsatzsteuer 13")), false},
		"another amount in a table, certain": {facts(doc(bill), printedOn, "gross", "1.00", "invoice_number", "R1"), facts(doc(swap(bill, "Nettobetrag "+euro(s.price), "Nettobetrag 9"+euro(s.price)[1:])), printedOn, "gross", "1.00", "invoice_number", "R 1"), true},
	} {
		for _, v := range []Verdict{Compare(c.a, c.b), Compare(c.b, c.a)} {
			if v.Same != c.same {
				t.Errorf("%s: %+v", name, v)
			}
		}
	}
}

func reversed(s []string) []string { slices.Reverse(s); return s }

// A payslip comes by mail and as a scan. The scanner misreads the small print
// and the account, but the figures say that it is the same one.
func TestPayslips(t *testing.T) {
	t.Parallel()
	slip := func(month string, wage float64) []string {
		var b strings.Builder
		b.WriteString("Beispiel Werke GmbH\nEntgeltabrechnung " + month + " 2023\nFrau Anna Beispiel\nPersonalnummer 4711 Steuerklasse Gleitzone Fünftelregelung Monatssummen Arbeitstage\n")
		for i := range 30 {
			b.WriteString("Lohnart " + euro(wage+float64(i)*13.7) + " Freiwilliger Anteil\n")
		}
		return []string{b.String() + "Auszahlung auf DE89 3704 0044 0532 0130 00\n"}
	}
	misread := func(s []string) []string {
		for _, x := range [][2]string{{"Personalnummer", "Persomalnumner 1"}, {"Gleitzone", "Glaitzome"}, {"Fünftelregelung", "Fumfteiregelumg"}, {"Monatssummen", "Momatssumnen XY"}, {"0532 0130 00", "0532 0180 001"}} {
			s = swap(s, x[0], x[1])
		}
		return s
	}
	on := func(texts []string, facts ...string) Doc {
		d := doc(texts)
		d.Date, d.Facts = "2023-05-04", map[string]string{}
		for i := 0; i < len(facts); i += 2 {
			d.Facts[facts[i]] = facts[i+1]
		}
		return d
	}
	april := slip("April", 2000)
	total := strings.ReplaceAll(euro(2000), ",", ".")
	other := strings.ReplaceAll(euro(2013.7), ",", ".")
	for name, c := range map[string]struct {
		b    Doc
		same bool
	}{
		"a scan":                   {on(misread(april)), true},
		"another amount was taken": {on(misread(april), "gross", other), true},
		"an amount from nowhere":   {on(misread(april), "gross", "1.23"), false},
		"the next month":           {on(misread(slip("Mai", 2000))), false},
		"a correction":             {on(misread(slip("April", 2001))), false},
		"one other figure":         {on(misread(swap(april, euro(2013.7), euro(2013.8)))), false},
		"somebody else":            {on(misread(swap(april, "Anna", "Ben"))), false},
	} {
		if v := Compare(on(april, "gross", total), c.b); v.Same != c.same {
			t.Errorf("%s: %+v", name, v)
		}
	}
}

func TestDistance(t *testing.T) {
	for pair, want := range map[[2]string]int{{"", "abc"}: 3, {"abc", "abc"}: 0, {"kitten", "sitting"}: 3} {
		if d := digitsApart(pair[0], pair[1]); d != want {
			t.Errorf("%v: %d", pair, d)
		}
	}
}

func TestMisread(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"Rechnung", "Rechnnng", true}, {"Rechnung", "Rcchnuug", true}, {"Versicherung", "Versiclnerung", true}, {"Strom", "Stron", false}, {"Modern", "Modem", true}, {"und", "uud", true},
		{"Meier", "Meyer", false}, {"Maier", "Meier", false}, {"Schmidt", "Schmitt", false}, {"Schmid", "Schmidt", false}, {"Hofmann", "Hoffmann", false}, {"Anna", "Anne", false}, {"Tim", "Tom", false},
		{"Daniel", "Daniela", false}, {"Christian", "Christina", false}, {"Alexander", "Alexandra", false}, {"Juni", "Juli", false}, {"zwei", "drei", false}, {"3monate", "6monate", false},
	} {
		if misread(fold(c.a), fold(c.b), true) != c.want || misread(fold(c.b), fold(c.a), true) != c.want {
			t.Errorf("%s and %s: not %t", c.a, c.b, c.want)
		}
	}
}

// How good it is: of copies that were scanned well and badly, and of letters
// that are nearly alike.
func TestQuality(t *testing.T) {
	r := random(11)
	for _, c := range []struct {
		rate float64
		want int // percent
	}{{0, 100}, {0.002, 78}, {0.005, 60}, {0.01, 33}, {0.02, 8}} {
		found, met := 0, 0
		const n = 400
		why := map[string]int{}
		for i := range n {
			a := newSender(r, i).bill(r.IntN(120), 0)
			if i%4 == 0 {
				a = contract(r, i, 1+i%3)
			}
			b := scan(r, a, c.rate)
			if v := Compare(doc(a), doc(b)); v.Same {
				found++
			} else {
				why[v.Why]++
			}
			if p, q := Fingerprint(a), Fingerprint(b); slices.ContainsFunc(p.Bands, func(x int64) bool { return slices.Contains(q.Bands, x) }) {
				met++
			}
		}
		t.Logf("%.1f%% wrong characters: %d%% candidates, %d%% found, missed because of %v", c.rate*100, met*100/n, found*100/n, why)
		if found*100/n < c.want || met*100/n < 97 {
			t.Error("worse than before")
		}
	}

	wrong, pairs := 0, 0
	for i := range 30 {
		s := newSender(r, i)
		var scans [][]string
		for m := range 16 {
			scans = append(scans, scan(r, s.bill(m, float64(m%2)), []float64{0, 0.005, 0.02}[m%3]))
		}
		for m := range scans {
			for k := range m {
				pairs++
				if Compare(doc(scans[m]), doc(scans[k])).Same {
					wrong++
				}
			}
		}
	}
	t.Logf("%d of %d pairs of other months taken for one", wrong, pairs)
	if wrong > 0 {
		t.Error("bills of different months were taken for one")
	}
}
