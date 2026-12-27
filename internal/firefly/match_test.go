package firefly

import (
	"math/big"
	"testing"
	"time"
)

func when(s string) time.Time {
	t, err := time.Parse(time.DateOnly, s)
	if err != nil {
		panic(err)
	}
	return t
}

func ptr(s string) *string { return &s }

func booking(id, date, amount, name string) split {
	return split{Type: withdrawal, Date: date + "T00:00:00+02:00", Amount: amount, CurrencyCode: "EUR", Description: "Lastschrift " + id, DestinationName: ptr(name)}
}

func group(t *testing.T, id string, splits ...split) transaction {
	t.Helper()
	g, ok := newTransaction(id, nil, splits)
	if !ok {
		t.Fatalf("%s is not usable", id)
	}
	return g
}

func TestFind(t *testing.T) {
	t.Parallel()
	bill := invoice{amount: big.NewRat(8990, 100), currency: "EUR", date: when("2026-03-01"), due: when("2026-03-15"),
		correspondent: "Stadtwerke Musterstadt GmbH", iban: "DE02120300000000202051", number: "RE-2026/0815"}
	named := booking("1", "2026-03-14", "89.900000000000", "STADTWERKE MUSTERSTADT")
	next := booking("2", "2026-04-14", "89.90", "Stadtwerke Musterstadt")
	numbered := next
	numbered.Description = "Rechnung re 2026 0815"
	byIBAN := booking("4", "2026-03-20", "89.90", "SWM")
	byIBAN.DestinationIBAN = ptr("DE02 1203 0000 0000 2020 51")
	dollars := named
	dollars.CurrencyCode = "USD"
	abroad := dollars
	abroad.ForeignAmount, abroad.ForeignCurrency = ptr("89.90"), ptr("EUR")

	for _, c := range []struct {
		name    string
		splits  [][]split
		best    int // 1 is the first; 0 none
		certain bool
	}{
		{"nothing", nil, 0, false},
		{"amount, name and date", [][]split{{named}}, 1, true},
		{"IBAN", [][]split{{byIBAN}}, 1, true},
		{"a cent off", [][]split{{booking("1", "2026-03-14", "89.91", "Stadtwerke Musterstadt")}}, 0, false},
		{"other currency", [][]split{{dollars}}, 0, false},
		{"foreign amount", [][]split{{abroad}}, 1, true},
		{"too early", [][]split{{booking("1", "2026-02-10", "89.90", "Stadtwerke Musterstadt")}}, 0, false},
		{"too late", [][]split{{booking("1", "2026-06-10", "89.90", "Stadtwerke Musterstadt")}}, 0, false},
		{"only the amount, right on time", [][]split{{booking("1", "2026-03-14", "89.90", "Buchladen")}}, 1, false},
		{"only the amount, weeks later", [][]split{{booking("1", "2026-04-20", "89.90", "Buchladen")}}, 0, false},
		{"the same every month", [][]split{{next}, {named}}, 2, false},
		{"the invoice number decides", [][]split{{named}, {numbered}}, 2, true},
		{"parts of one payment", [][]split{{booking("1", "2026-03-14", "80", "Stadtwerke Musterstadt"), booking("1", "2026-03-14", "9.90", "Stadtwerke Musterstadt")}}, 1, true},
		{"one part", [][]split{{named, booking("1", "2026-03-14", "5", "Stadtwerke Musterstadt")}}, 1, true},
		{"negative and scientific", [][]split{{booking("1", "2026-03-14", "8.99e1", "Stadtwerke")}}, 0, false},
	} {
		var all []transaction
		for i, s := range c.splits {
			g, ok := newTransaction(string(rune('1'+i)), nil, s)
			if ok {
				all = append(all, g)
			}
		}
		found, certain := bill.find(all, func(string) bool { return false })
		best := 0
		if len(found) > 0 {
			best = int(found[0].id[0] - '0')
		}
		if best != c.best || certain != c.certain {
			t.Errorf("%s: best %d, certain %v; %+v", c.name, best, certain, found)
		}
	}
	if found, _ := bill.find([]transaction{group(t, "1", named)}, func(id string) bool { return id == "1" }); len(found) != 0 {
		t.Error("a skipped transaction is found")
	}
}

func TestSimilar(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		a, b string
		want float64
	}{
		{"Stadtwerke Musterstadt GmbH", "STADTWERKE MUSTERSTADT", scoreName}, {"Müller KG", "MUELLER", scoreName}, {"Muster Versand", "MUSTER VERSAND BERLIN//DE", scoreName},
		{"Stadtwerke Musterstadt", "Stadtwerke Beispielhausen", scorePartly}, {"Alpha GmbH", "Beta GmbH", 0}, {"", "", 0}, {"GmbH", "GmbH", 0}, {"DM", "dm", scoreName},
	} {
		if got := similar(c.a, c.b); got != c.want {
			t.Errorf("%q and %q: %v", c.a, c.b, got)
		}
	}
}
