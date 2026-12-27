package main

import (
	"math"
	"os"
	"runtime/debug"
	"testing"
)

func TestLimitMemory(t *testing.T) {
	before := debug.SetMemoryLimit(-1)
	defer debug.SetMemoryLimit(before)
	none := func(string) string { return "" }
	for name, c := range map[string]struct {
		files map[string]string
		want  int64
	}{
		"version 2":  {map[string]string{"/sys/fs/cgroup/memory.max": "2000000000\n"}, 1700000000},
		"no limit":   {map[string]string{"/sys/fs/cgroup/memory.max": "max\n"}, 0},
		"version 1":  {map[string]string{"/sys/fs/cgroup/memory/memory.limit_in_bytes": "1000000000\n"}, 850000000},
		"unlimited":  {map[string]string{"/sys/fs/cgroup/memory/memory.limit_in_bytes": "9223372036854771712\n"}, 0},
		"no cgroups": {nil, 0},
		"a service": {map[string]string{"/proc/self/cgroup": "0::/system.slice/a.service\n", "/sys/fs/cgroup/system.slice/memory.max": "1000000000",
			"/sys/fs/cgroup/system.slice/a.service/memory.max": "max"}, 850000000},
	} {
		debug.SetMemoryLimit(math.MaxInt64)
		read := func(name string) ([]byte, error) {
			if s, ok := c.files[name]; ok {
				return []byte(s), nil
			}
			return nil, os.ErrNotExist
		}
		got := limitMemory(none, read)
		want := c.want
		if want == 0 {
			want = math.MaxInt64
		}
		if got != c.want || debug.SetMemoryLimit(-1) != want {
			t.Errorf("%s: %d, set %d, want %d", name, got, debug.SetMemoryLimit(-1), c.want)
		}
		if limitMemory(func(string) string { return "1GiB" }, read) != 0 {
			t.Errorf("%s: GOMEMLIMIT does not win", name)
		}
	}
}
