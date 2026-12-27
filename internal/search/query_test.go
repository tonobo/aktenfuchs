package search

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// describe writes a query in one line.
func describe(q query) string {
	var out []string
	for _, w := range q.words {
		out = append(out, w.text)
	}
	for _, t := range q.exact {
		if t.amount != "" {
			out = append(out, "="+t.amount)
		} else {
			out = append(out, "#"+t.norm)
		}
	}
	for _, t := range q.phrases {
		out = append(out, fmt.Sprintf("%q", t.text))
	}
	if q.periodText != "" {
		out = append(out, "@"+q.periodText)
	}
	return strings.Join(out, " ")
}

func TestParse(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 3, 18, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct{ q, want string }{
		{"Stromrechnung", "stromrechnung"},
		{"Was haben wir für Strom bezahlt?", "strom bezahlt"},
		{"Strom 89,90", "strom =89.9"},
		{"89.90", "=89.9"},
		{"1.234,56 €", "=1234.56"},
		{"1,234.56", "=1234.56"},
		{"€50 Schuhe", "schuhe =50"},
		{"50 Euro", "=50"},
		{"0,99", "=0.99"},
		{"50 Blatt", "50 blatt"},
		{"RE-2024-0815", "#re20240815"},
		{"Kundennummer 123 456 789", "kundennummer #123456789"},
		{"2024", "@2024"},
		{"Miete 2000 Euro", "miete =2000"},
		{"DE02 1203 0000 0000 2020 51", "#de02120300000000202051"},
		{"Konto de02120300000000202051 Auto", "konto auto #de02120300000000202051"},
		{`"offener Betrag" Strom`, `strom "offener Betrag"`},
		{`„letztes Jahr“ Strom`, `strom "letztes Jahr"`},
		{`"" Strom`, "strom"},
		{"KFZ-Versicherung", "kfz versicherung"},
		{"über uns", "über uns"},
		{"??? ...", ""},
		{"Rechnung vom 1.2.2024 über 12,50", "rechnung =12.5 @1.2.2024"},
	} {
		if got := describe(parse(tc.q, true, now)); got != tc.want {
			t.Errorf("%q: %s, want %s", tc.q, got, tc.want)
		}
	}
	if got := describe(parse("Strom letztes Jahr", false, now)); got != "strom letztes jahr" {
		t.Errorf("without periods: %s", got)
	}
	if q := parse("RE-2024-0815", true, now); q.meaning != "" {
		t.Errorf("a number has no meaning: %q", q.meaning)
	}
	if q := parse("Strom letztes Jahr", true, now); q.meaning != "Strom" {
		t.Errorf("meaning: %q", q.meaning)
	}
	for w, want := range map[string]string{"müller": "müller mueller", "strasse": "strasse straße", "grüße": "grüße grueße grüsse gruesse", "haus": "haus"} {
		if got := strings.Join(newWord(w).forms, " "); got != want {
			t.Errorf("%s: %s, want %s", w, got, want)
		}
	}
	if got := newWord("versicherungsbeitrag").parts; len(got) != 2 || got[0] != "versicherung" || got[1] != "beitrag" {
		t.Errorf("parts: %q", got)
	}
}
