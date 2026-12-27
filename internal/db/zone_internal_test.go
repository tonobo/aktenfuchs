package db

import "testing"

func TestFindZone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ local, tz, link, file, want string }{
		{"Europe/Berlin", "Europe/Berlin", "", "", "Europe/Berlin"},
		{"UTC", "", "", "", "UTC"},
		{"Local", "", "/usr/share/zoneinfo/Europe/Berlin", "", "Europe/Berlin"},
		{"Local", "", "../usr/share/zoneinfo/America/Argentina/Buenos_Aires", "", "America/Argentina/Buenos_Aires"},
		{"Local", "", "", "Europe/Vienna\n", "Europe/Vienna"},
		{"Local", ":/usr/share/zoneinfo/posix/Asia/Tokyo", "/usr/share/zoneinfo/Europe/Berlin", "", "Asia/Tokyo"},
		{"Local", ":/etc/localtime", "/usr/share/zoneinfo/Europe/Berlin", "", ""}, // rare, and UTC is consistent
		{"Local", "", "", "", ""},
		{"Local", "", "/etc/somewhere", "nonsense", ""},
	} {
		if got := findZone(tc.local, tc.tz, func() string { return tc.link }, func() string { return tc.file }); got != tc.want {
			t.Errorf("%+v: %q", tc, got)
		}
	}
}
