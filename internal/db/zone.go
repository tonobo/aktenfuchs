package db

import (
	"os"
	"strings"
	"sync"
	"time"
)

const zoneinfo = "zoneinfo/"

// zoneName is the name of time.Local for Postgres, so that a time belongs to
// the same day there and here. Without a name that both know, everything is UTC.
var zoneName = sync.OnceValue(func() string {
	name := findZone(time.Local.String(), os.Getenv("TZ"), func() string {
		target, _ := os.Readlink("/etc/localtime")
		return target
	}, func() string {
		b, _ := os.ReadFile("/etc/timezone")
		return string(b)
	})
	if name == "" {
		name, time.Local = "UTC", time.UTC
	}
	return name
})

// LocalZone returns the name of the time zone that decides what "today" is. If
// the zone of the machine has no name that can be found, time.Local becomes UTC.
// Call it early, before anything else uses time.Local.
func LocalZone() string { return zoneName() }

// findZone returns the name behind local, which is only "Local" when the zone
// comes from a file, or "" if there is none.
func findZone(local, tz string, link, file func() string) string {
	names := []string{local}
	if local == "Local" {
		names = []string{tz}
		if tz == "" {
			names = []string{link(), file()}
		}
	}
	for _, name := range names {
		name = strings.TrimPrefix(strings.TrimSpace(name), ":")
		if i := strings.LastIndex(name, zoneinfo); i >= 0 {
			name = name[i+len(zoneinfo):]
		}
		for _, variant := range []string{"posix/", "right/"} {
			name = strings.TrimPrefix(name, variant)
		}
		if name == "" || name == "Local" {
			continue
		}
		if _, err := time.LoadLocation(name); err == nil {
			return name
		}
	}
	return ""
}
