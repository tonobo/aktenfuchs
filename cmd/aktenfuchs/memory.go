package main

import (
	"math"
	"path"
	"runtime/debug"
	"strconv"
	"strings"
)

// Go may use this much of the memory of the container. The rest is for the
// programs that read PDFs.
const memoryShare = 0.85

// limitMemory makes the garbage collector work harder before the kernel kills
// the process. GOMEMLIMIT wins.
func limitMemory(getenv func(string) string, read func(string) ([]byte, error)) int64 {
	if getenv("GOMEMLIMIT") != "" {
		return 0
	}
	limit := cgroupLimit(read)
	if limit == 0 {
		return 0
	}
	limit = int64(float64(limit) * memoryShare)
	debug.SetMemoryLimit(limit)
	return limit
}

// cgroupLimit returns the lowest limit of the process and of the groups above
// it, or 0. In a container the root is its own group.
func cgroupLimit(read func(string) ([]byte, error)) int64 {
	lowest := int64(math.MaxInt64)
	look := func(name string) {
		b, err := read(name)
		if err != nil {
			return
		}
		// "max", or in version 1 a huge number, is no limit.
		if n, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64); err == nil && n > 0 && n < 1<<50 {
			lowest = min(lowest, n)
		}
	}
	look("/sys/fs/cgroup/memory.max")
	look("/sys/fs/cgroup/memory/memory.limit_in_bytes")
	own, _ := read("/proc/self/cgroup")
	for line := range strings.Lines(string(own)) {
		if group, ok := strings.CutPrefix(strings.TrimSpace(line), "0::"); ok {
			for ; group != "/" && group != "." && group != ""; group = path.Dir(group) {
				look(path.Join("/sys/fs/cgroup", group, "memory.max"))
			}
		}
	}
	if lowest == math.MaxInt64 {
		return 0
	}
	return lowest
}
