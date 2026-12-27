package search

import (
	"testing"
	"time"
)

func TestPeriods(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 3, 18, 22, 0, 0, 0, time.UTC) // a Wednesday
	for _, tc := range []struct{ q, text, from, to string }{
		{"Stromrechnung letztes Jahr", "letztes Jahr", "2025-01-01", "2025-12-31"},
		{"Was haben wir im letzten Jahr bezahlt?", "letzten Jahr", "2025-01-01", "2025-12-31"},
		{"vorletztes Jahr", "vorletztes Jahr", "2024-01-01", "2024-12-31"},
		{"insurance last year", "last year", "2025-01-01", "2025-12-31"},
		{"Rechnungen dieses Jahr", "dieses Jahr", "2026-01-01", "2026-12-31"},
		{"letzten Monat", "letzten Monat", "2026-02-01", "2026-02-28"},
		{"this month", "this month", "2026-03-01", "2026-03-31"},
		{"Post letzte Woche", "letzte Woche", "2026-03-09", "2026-03-15"},
		{"this week", "this week", "2026-03-16", "2026-03-22"},
		{"letztes Quartal", "letztes Quartal", "2025-10-01", "2025-12-31"},
		{"Q2 2024", "Q2 2024", "2024-04-01", "2024-06-30"},
		{"4. Quartal", "4. Quartal", "2025-10-01", "2025-12-31"},
		{"gestern", "gestern", "2026-03-17", "2026-03-17"},
		{"today", "today", "2026-03-18", "2026-03-18"},
		{"Miete 2024", "2024", "2024-01-01", "2024-12-31"},
		{"Miete im Oktober", "im Oktober", "2025-10-01", "2025-10-31"},
		{"Miete Januar", "Januar", "2026-01-01", "2026-01-31"},
		{"invoice March 2024", "March 2024", "2024-03-01", "2024-03-31"},
		{"Rechnung 03/2024", "03/2024", "2024-03-01", "2024-03-31"},
		{"vom 1.2.2024", "1.2.2024", "2024-02-01", "2024-02-01"},
		{"2024-02-29", "2024-02-29", "2024-02-29", "2024-02-29"},
		{"seit 2023", "seit 2023", "2023-01-01", ""},
		{"Verträge vor 2020", "vor 2020", "", "2019-12-31"},
		{"after March 2024", "after March 2024", "2024-04-01", ""},
		{"bis Ende 2022", "bis Ende 2022", "", "2022-12-31"},
		{"zwischen 2020 und 2022", "zwischen 2020 und 2022", "2020-01-01", "2022-12-31"},
		{"2020-2022", "2020-2022", "2020-01-01", "2022-12-31"},
		{"von Januar bis März 2024", "von Januar bis März 2024", "2024-01-01", "2024-03-31"},
		{"die letzten 3 Monate", "letzten 3 Monate", "2025-12-18", "2026-03-18"},
		{"last 30 days", "last 30 days", "2026-02-16", "2026-03-18"},
		{"Vorjahr", "Vorjahr", "2025-01-01", "2025-12-31"},
		// Not a period:
		{"RE-2024-0815", "", "", ""},
		{"2000 Euro", "", "", ""},
		{"2024,50", "", "", ""},
		{"we may cancel", "", "", ""},
		{"31.02.2024", "", "", ""},
		{"Augustin", "", "", ""},
		{"2022-2020", "", "", ""},
	} {
		s, start, end, ok := findPeriod(tc.q, now)
		if got := tc.q[start:end]; ok != (tc.text != "") || got != tc.text || string(dateOrEmpty(s.from)) != tc.from || string(dateOrEmpty(s.to)) != tc.to {
			t.Errorf("%q: %q %s to %s, want %q %s to %s", tc.q, got, dateOrEmpty(s.from), dateOrEmpty(s.to), tc.text, tc.from, tc.to)
		}
	}
}
