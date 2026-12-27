// Package gfs chooses which snapshots to keep: grandfather, father, son.
package gfs

import (
	"cmp"
	"slices"
	"strings"
	"time"
)

// Policy says how many days, weeks and months with a snapshot are kept. Of
// every year one is kept for good.
type Policy struct{ Daily, Weekly, Monthly int }

// Snapshot is a finished snapshot.
type Snapshot struct {
	ID string
	At time.Time
	// Damaged ones are kept like others, but never take the place of a sound
	// one.
	Damaged bool
}

// Keep returns the ids to keep. Periods are those of loc, because "daily" means
// the day of the people. Only periods that have a snapshot count: after a
// pause nothing is dropped because of its age alone.
//
// Of a day the last snapshot counts. Of a week, month and year it is the first:
// it is chosen when it is made and stays the same afterwards.
func Keep(all []Snapshot, p Policy, loc *time.Location) map[string]bool {
	keep := map[string]bool{}
	choose(keep, all, p, loc)
	choose(keep, slices.DeleteFunc(slices.Clone(all), func(s Snapshot) bool { return s.Damaged }), p, loc)
	return keep
}

func choose(keep map[string]bool, all []Snapshot, p Policy, loc *time.Location) {
	if len(all) == 0 {
		return
	}
	all = slices.Clone(all)
	slices.SortFunc(all, func(a, b Snapshot) int { return cmp.Or(a.At.Compare(b.At), strings.Compare(a.ID, b.ID)) })
	keep[all[len(all)-1].ID] = true
	for _, rule := range []struct {
		n      int
		last   bool
		period func(time.Time) [3]int
	}{
		{p.Daily, true, func(t time.Time) [3]int { return [3]int{t.Year(), int(t.Month()), t.Day()} }},
		{p.Weekly, false, func(t time.Time) [3]int { y, w := t.ISOWeek(); return [3]int{y, w} }},
		{p.Monthly, false, func(t time.Time) [3]int { return [3]int{t.Year(), int(t.Month())} }},
		{len(all), false, func(t time.Time) [3]int { return [3]int{t.Year()} }},
	} {
		chosen := map[[3]int]string{}
		var periods [][3]int // in order of time
		for _, s := range all {
			k := rule.period(s.At.In(loc))
			_, known := chosen[k]
			if !known {
				periods = append(periods, k)
			}
			if !known || rule.last {
				chosen[k] = s.ID
			}
		}
		for _, k := range periods[max(0, len(periods)-rule.n):] {
			keep[chosen[k]] = true
		}
	}
}
