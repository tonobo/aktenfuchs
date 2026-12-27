package gfs

import (
	"slices"
	"testing"
	"time"
	_ "time/tzdata"
)

var usual = Policy{Daily: 7, Weekly: 5, Monthly: 12}

func zone(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

// run makes a snapshot every day at 2:30 local time, also when the clock jumps
// over that time, and drops what is not kept.
func run(from, to time.Time, loc *time.Location) (ids []string) {
	var left []Snapshot
	for d := from; !d.After(to); d = d.AddDate(0, 0, 1) {
		at := time.Date(d.Year(), d.Month(), d.Day(), 2, 30, 0, 0, loc)
		left = append(left, Snapshot{ID: d.Format("2006-01-02"), At: at.UTC()})
		keep := Keep(left, usual, loc)
		left = slices.DeleteFunc(left, func(s Snapshot) bool { return !keep[s.ID] })
	}
	for _, s := range left {
		ids = append(ids, s.ID)
	}
	return ids
}

func TestSeveralYears(t *testing.T) {
	t.Parallel()
	want := []string{
		"2023-06-14", "2024-01-01", "2025-01-01", "2026-01-01", "2027-01-01", // years
		"2027-03-01", "2027-04-01", "2027-05-01", "2027-06-01", "2027-07-01", "2027-08-01", "2027-09-01", "2027-10-01",
		"2027-11-01", "2027-12-01", "2028-01-01", "2028-02-01", // months
		"2028-01-31", "2028-02-07", "2028-02-14", "2028-02-21", "2028-02-28", // weeks begin on Monday
		"2028-02-23", "2028-02-24", "2028-02-25", "2028-02-26", "2028-02-27", "2028-02-29", // days, with the 28th
	}
	slices.Sort(want)
	// Over the leap year 2024, ending on 29 February of the next one.
	from, to := time.Date(2023, 6, 14, 0, 0, 0, 0, time.UTC), time.Date(2028, 2, 29, 0, 0, 0, 0, time.UTC)
	for _, name := range []string{"Europe/Berlin", "UTC", "America/New_York", "Pacific/Kiritimati", "Pacific/Pago_Pago"} {
		if got := run(from, to, zone(t, name)); !slices.Equal(got, want) {
			t.Errorf("%s:\n got %v\nwant %v", name, got, want)
		}
	}
}

// Of a day the last snapshot counts, of a week and a month the first.
func TestSeveralOnADay(t *testing.T) {
	t.Parallel()
	first := time.Date(2026, 3, 3, 1, 0, 0, 0, time.UTC) // a Tuesday
	list := []Snapshot{{ID: "older year", At: first.AddDate(0, -1, 0)}}
	for i, id := range []string{"3 a", "3 b", "4 a", "4 b", "4 c", "5 a"} {
		list = append(list, Snapshot{ID: id, At: first.AddDate(0, 0, []int{0, 0, 1, 1, 1, 2}[i]).Add(time.Duration(i) * time.Minute)})
	}
	keep := Keep(list, Policy{Daily: 2}, time.UTC)
	if !keep["4 c"] || keep["4 a"] || keep["4 b"] || keep["3 a"] || keep["3 b"] {
		t.Errorf("days: %v", keep)
	}
	keep = Keep(list, Policy{Monthly: 1}, time.UTC)
	if !keep["3 a"] || keep["3 b"] || keep["4 c"] {
		t.Errorf("months: %v", keep)
	}
}

// The same moments are different days for people in different places.
func TestZoneDecides(t *testing.T) {
	t.Parallel()
	list := []Snapshot{
		{ID: "a", At: time.Date(2026, 12, 31, 22, 30, 0, 0, time.UTC)}, // 23:30 in Berlin
		{ID: "b", At: time.Date(2026, 12, 31, 23, 30, 0, 0, time.UTC)}, // 00:30 in Berlin, next year
		{ID: "c", At: time.Date(2027, 1, 1, 0, 30, 0, 0, time.UTC)},
	}
	if k := Keep(list, Policy{}, zone(t, "Europe/Berlin")); !k["a"] || !k["b"] || !k["c"] {
		t.Errorf("Berlin: %v", k) // first of 2026, first of 2027, the newest
	}
	if k := Keep(list, Policy{}, time.UTC); !k["a"] || k["b"] || !k["c"] {
		t.Errorf("UTC: %v", k)
	}
}

func TestPausesAndRepeats(t *testing.T) {
	t.Parallel()
	old := time.Date(2025, 3, 10, 2, 0, 0, 0, time.UTC)
	var list []Snapshot
	for i := range 7 {
		at := old.AddDate(0, 0, i)
		list = append(list, Snapshot{ID: at.Format("0102"), At: at})
	}
	// Nothing for a year, then two on one day: the old days still count.
	list = append(list, Snapshot{ID: "x", At: old.AddDate(1, 0, 0)}, Snapshot{ID: "y", At: old.AddDate(1, 0, 0).Add(time.Hour)})
	keep := Keep(list, usual, time.UTC)
	for _, id := range []string{"0310", "0311", "0312", "0316", "x", "y"} { // 0310 for its month and year
		if !keep[id] {
			t.Errorf("%s is dropped", id)
		}
	}
	if len(Keep(nil, usual, time.UTC)) != 0 {
		t.Error("something of nothing")
	}
}

func TestDamagedOnesReplaceNothing(t *testing.T) {
	t.Parallel()
	list := []Snapshot{
		{ID: "bad", At: time.Date(2026, 1, 1, 2, 0, 0, 0, time.UTC), Damaged: true},
		{ID: "good", At: time.Date(2026, 1, 2, 2, 0, 0, 0, time.UTC)},
		{ID: "newest", At: time.Date(2026, 5, 2, 2, 0, 0, 0, time.UTC)},
	}
	if k := Keep(list, Policy{}, time.UTC); !k["good"] || !k["bad"] || !k["newest"] {
		t.Errorf("%v", k)
	}
}
