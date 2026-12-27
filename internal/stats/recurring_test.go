package stats

import (
	"fmt"
	"strings"
	"testing"

	"aktenfuchs/internal/model"
)

const today = model.Date("2026-06-20")

func series(sender, category string, days []string, cents ...int64) (out []bill) {
	for i, d := range days {
		out = append(out, bill{Sender: sender, SenderName: sender, Category: category, CategoryName: category, Day: model.Date(d), Cents: cents[min(i, len(cents)-1)], Currency: "EUR"})
	}
	return out
}

func TestRecurring(t *testing.T) {
	t.Parallel()
	months := []string{"2026-01-05", "2026-02-05", "2026-03-05", "2026-04-07", "2026-05-05", "2026-06-05"}
	var twice []bill
	for _, m := range months {
		twice = append(twice, series("Funk", "tel", []string{m, m}, 3000, 2000)...)
	}
	for _, c := range []struct {
		name, want string
		bills      []bill
	}{
		{"every month", "Funk month 20.00 240.00", series("Funk", "tel", months, 2000)},
		{"more expensive", "Funk month 25.00 300.00 was 20.00 until 2026-05-05", series("Funk", "tel", months, 2000, 2000, 2000, 2000, 2500)},
		{"a new amount each time", "Funk month 24.00 270.00 varies", series("Funk", "tel", months, 2000, 2100, 2300, 2200, 2500, 2400)},
		{"every quarter", "Wasser quarter 90.00 360.00", series("Wasser", "", []string{"2025-11-14", "2026-02-15", "2026-05-15"}, 9000)},
		{"twice a year", "Kfz half_year 200.00 400.00", series("Kfz", "", []string{"2025-01-02", "2025-07-01", "2026-01-02"}, 20000)},
		{"every year", "Haft year 60.00 60.00 was 50.00 until 2026-01-10", series("Haft", "", []string{"2025-01-08", "2026-01-10"}, 5000, 6000)},
		{"ended", "", series("Funk", "tel", []string{"2025-01-05", "2025-02-05", "2025-03-05"}, 2000)},
		{"too few", "", series("Funk", "tel", months[4:], 2000)},
		{"shopping", "", series("Markt", "", []string{"2026-05-01", "2026-05-04", "2026-05-13", "2026-06-02", "2026-06-10"}, 2000)},
		{"amounts far apart", "", series("Markt", "", months, 100, 9000, 700, 30000, 100)},
		{"two of one day", "Funk month 50.00 600.00", twice},
	} {
		if got := describe(recurring(c.bills, today)); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.name, got, c.want)
		}
	}
}

func TestRecurringTellsContractsApart(t *testing.T) {
	t.Parallel()
	var bills []bill
	for i := 1; i <= 6; i++ {
		first, later := fmt.Sprintf("2026-%02d-05", i), fmt.Sprintf("2026-%02d-15", i)
		category := "tel"
		if i%2 == 0 {
			category = "" // the same contract, not sorted
		}
		bills = append(bills, series("Funk", category, []string{first}, 1000)...)
		bills = append(bills, series("Stadtwerke", "power", []string{first}, 8000)...)
		bills = append(bills, series("Stadtwerke", "water", []string{later}, 3000)...)
	}
	const want = "Stadtwerke month 80.00 960.00; Stadtwerke month 30.00 360.00; Funk month 10.00 120.00"
	if got := describe(recurring(bills, today)); got != want {
		t.Errorf("got %s\nwant %s", got, want)
	}
}

func describe(costs []model.RecurringCost) string {
	var out []string
	for _, c := range costs {
		s := fmt.Sprintf("%s %s %s %s", c.Name, c.Every, c.Amount, c.PerYear)
		if c.Varies {
			s += " varies"
		}
		if c.Before != "" {
			s += " was " + c.Before + " until " + string(*c.Since)
		}
		out = append(out, s)
	}
	return strings.Join(out, "; ")
}

func TestCompare(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ from, to, want string }{
		{"2025-01-01", "2025-12-31", "2025-01-01 2025-12-31 2024-01-01 2024-12-31"},
		{"2026-01-01", "2026-12-31", "2026-01-01 2026-06-20 2025-01-01 2025-06-20"},
		{"2025-07-01", "2026-06-30", "2025-07-01 2026-06-20 2024-07-01 2025-06-20"},
		{"2024-02-01", "2024-02-29", "2024-02-01 2024-02-29 2023-02-01 2023-02-28"},
		{"2025-02-01", "2025-02-28", "2025-02-01 2025-02-28 2024-02-01 2024-02-29"},
		{"2024-01-01", "2025-12-31", ""}, {"2025-01-01", "2026-01-01", ""}, {"2026-07-01", "2026-12-31", ""}, {"", "2025-01-01", ""},
	} {
		got := ""
		if x := compare(model.Date(c.from), model.Date(c.to), today); x != nil {
			got = fmt.Sprint(x.From, " ", x.To, " ", x.BeforeFrom, " ", x.BeforeTo)
		}
		if got != c.want {
			t.Errorf("%s to %s: got %q, want %q", c.from, c.to, got, c.want)
		}
	}
}
