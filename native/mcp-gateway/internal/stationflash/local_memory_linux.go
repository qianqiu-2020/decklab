package stationflash

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func importMemoryAvailable() bool {
	return importLinuxMemory(os.ReadFile)
}

func importLinuxMemory(read func(string) ([]byte, error)) bool {
	info, err := read("/proc/meminfo")
	if err != nil {
		return false
	}
	var free uint64
	for _, line := range strings.Split(string(info), "\n") {
		if fields := strings.Fields(line); len(fields) == 3 && fields[0] == "MemAvailable:" && fields[2] == "kB" {
			free, _ = strconv.ParseUint(fields[1], 10, 64)
			break
		}
	}
	if free < importHeadroom/1024 {
		return false
	}
	// Enclosing systemd slices and containers may have less room than the host.
	cg, err := read("/proc/self/cgroup")
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(cg), "\n") {
		if !strings.HasPrefix(line, "0::/") {
			continue
		}
		root := "/sys/fs/cgroup"
		for dir := filepath.Join(root, filepath.Clean(line[3:])); ; dir = filepath.Dir(dir) {
			raw, err := read(filepath.Join(dir, "memory.max"))
			if os.IsNotExist(err) && dir == root {
				return true
			}
			if err != nil {
				return false
			}
			if limit := strings.TrimSpace(string(raw)); limit != "max" {
				maxBytes, e := strconv.ParseUint(limit, 10, 64)
				current, err := read(filepath.Join(dir, "memory.current"))
				used, e2 := strconv.ParseUint(strings.TrimSpace(string(current)), 10, 64)
				if e != nil || err != nil || e2 != nil || used > maxBytes || maxBytes-used < importHeadroom {
					return false
				}
			}
			if dir == root {
				return true
			}
		}
	}
	return false
}
