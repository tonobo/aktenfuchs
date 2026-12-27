package export

import (
	"testing"
	"time"

	"aktenfuchs/internal/model"
)

// One of these times is on another day in UTC, or in the zone of this machine.
func TestDayOfArrival(t *testing.T) {
	t.Parallel()
	for hour := range 24 {
		at := time.Date(2026, 6, 1, hour, 30, 0, 0, time.Local)
		for _, offset := range []int{-11, 0, 13} { // the database returns UTC
			if got := dated(&Metadata{AddedAt: at.In(time.FixedZone("", offset*3600))}); got != "2026-06-01" {
				t.Errorf("%v at offset %d: %s", at, offset, got)
			}
		}
	}
	if got := dated(&Metadata{DocDate: "2025-01-02", AddedAt: time.Now()}); got != model.Date("2025-01-02") {
		t.Errorf("the date of the document counts: %s", got)
	}
}
