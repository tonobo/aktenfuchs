package stats

import (
	"cmp"
	"fmt"
	"slices"
	"time"

	"aktenfuchs/internal/model"
)

const (
	recurringMonths = 26 // long enough for two bills that come once a year
	regularShare    = 0.75
	amountSpread    = 3 // times the median: more is shopping, not a contract
)

// bill is a document with an amount to pay.
type bill struct {
	Sender       string // what makes the group
	SenderName   string
	SenderID     *model.ID
	Category     string
	CategoryName string
	CategoryKey  *string
	Day          model.Date
	Cents        int64
	Currency     string
}

var rhythms = []struct {
	name     string
	min, max int // days between two bills
	bills    int // that make it a rhythm
	perYear  int64
	patience int // days after the last bill until it counts as ended
}{
	{model.EveryMonth, 26, 35, 3, 12, 50},
	{model.EveryQuarter, 80, 101, 3, 4, 125},
	{model.EveryHalfYear, 165, 200, 3, 2, 230},
	{model.EveryYear, 345, 385, 2, 1, 456},
}

// recurring finds bills that come at regular intervals and still do. bills are
// sorted by day. A sender can have several contracts, which the category tells
// apart; what is not regular within its category is tried once more together,
// because the same contract is not always sorted the same way.
func recurring(bills []bill, today model.Date) []model.RecurringCost {
	type key struct{ sender, category, currency string }
	groups, loose := map[key][]bill{}, map[key][]bill{}
	for _, b := range bills {
		k := key{b.Sender, b.Category, b.Currency}
		groups[k] = append(groups[k], b)
	}
	var out []model.RecurringCost
	for k, g := range groups {
		if c, ok := regular(g, today); ok {
			out = append(out, c)
			continue
		}
		k.category = ""
		loose[k] = append(loose[k], g...)
	}
	for _, g := range loose {
		slices.SortStableFunc(g, func(a, b bill) int { return cmp.Compare(a.Day, b.Day) })
		if g[0].Category == g[len(g)-1].Category && !slices.ContainsFunc(g, func(b bill) bool { return b.Category != g[0].Category }) {
			continue // tried already
		}
		if c, ok := regular(g, today); ok {
			out = append(out, c)
		}
	}
	slices.SortFunc(out, func(a, b model.RecurringCost) int {
		return cmp.Or(cmp.Compare(cents(b.PerYear), cents(a.PerYear)), cmp.Compare(a.Name, b.Name), cmp.Compare(a.CategoryName, b.CategoryName), cmp.Compare(a.Currency, b.Currency))
	})
	return out
}

func regular(all []bill, today model.Date) (c model.RecurringCost, ok bool) {
	// Bills of one day are one payment, for example for two telephones.
	var bills []bill
	for _, b := range all {
		if n := len(bills); n > 0 && bills[n-1].Day == b.Day {
			bills[n-1].Cents += b.Cents
			continue
		}
		bills = append(bills, b)
	}
	if len(bills) < 2 {
		return c, false
	}
	var gaps []int
	for i, b := range bills[1:] {
		gaps = append(gaps, days(bills[i].Day, b.Day))
	}
	last := bills[len(bills)-1]
	for _, r := range rhythms {
		if len(bills) < r.bills || days(last.Day, today) > r.patience {
			continue
		}
		fits := 0
		for _, g := range gaps {
			if g >= r.min && g <= r.max {
				fits++
			}
		}
		if float64(fits) < regularShare*float64(len(gaps)) || !alike(bills) {
			continue
		}
		c = model.RecurringCost{CorrespondentID: last.SenderID, Name: last.SenderName, CategoryName: last.CategoryName, CategoryKey: last.CategoryKey,
			Every: r.name, Amount: money(last.Cents), Currency: last.Currency, First: bills[0].Day, Last: last.Day, Count: len(all)}
		start := len(bills) - 1 // of the present amount
		for start > 0 && bills[start-1].Cents == last.Cents {
			start--
		}
		recent := bills[max(0, len(bills)-4):]
		c.Varies = len(recent) >= 3 && changesOf(recent) >= 2
		perYear := last.Cents * r.perYear
		switch {
		case c.Varies: // the last one says little, so the average of a year
			year := bills[max(0, len(bills)-int(r.perYear)):]
			var sum int64
			for _, b := range year {
				sum += b.Cents
			}
			perYear = sum * r.perYear / int64(len(year))
		case start > 0:
			c.Before, c.Since = money(bills[start-1].Cents), bills[start].Day.Ptr()
		}
		c.PerYear = money(perYear)
		return c, true
	}
	return c, false
}

func changesOf(bills []bill) (n int) {
	for i, b := range bills[1:] {
		if b.Cents != bills[i].Cents {
			n++
		}
	}
	return n
}

// alike reports whether most amounts are of the same order.
func alike(bills []bill) bool {
	var all []int64
	for _, b := range bills {
		all = append(all, b.Cents)
	}
	slices.Sort(all)
	median, fits := all[len(all)/2], 0
	for _, v := range all {
		if v*amountSpread >= median && v <= median*amountSpread {
			fits++
		}
	}
	return float64(fits) >= regularShare*float64(len(all))
}

func days(from, to model.Date) int { return int(to.Time().Sub(from.Time()) / (24 * time.Hour)) }

func money(cents int64) string { return fmt.Sprintf("%d.%02d", cents/100, cents%100) }

func cents(money string) (n int64) {
	var c int64
	_, _ = fmt.Sscanf(money, "%d.%d", &n, &c)
	return n*100 + c
}
