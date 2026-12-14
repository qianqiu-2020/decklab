package stationflash

import (
	"os"
	"testing"
)

func TestImportHeadroomIncludesParentLimits(t *testing.T) {
	const parent = "/sys/fs/cgroup/station/"
	files := map[string]string{
		"/proc/meminfo":                 "MemAvailable: 3145728 kB\n",
		"/proc/self/cgroup":             "0::/station/collector\n",
		parent + "collector/memory.max": "max\n",
		parent + "memory.max":           "4294967296\n",
		parent + "memory.current":       "1073741824\n",
	}
	read := func(name string) ([]byte, error) {
		v, ok := files[name]
		if !ok {
			return nil, os.ErrNotExist
		}
		return []byte(v), nil
	}
	if !importLinuxMemory(read) {
		t.Fatal("expected exactly 3 GiB free")
	}
	for name, value := range map[string]string{
		"/proc/meminfo":                 "MemAvailable: 3145727 kB\n",
		"/proc/self/cgroup":             "not v2",
		parent + "collector/memory.max": "unexpected",
		parent + "memory.max":           "1073741823",
		parent + "memory.current":       "1073741825",
	} {
		old := files[name]
		files[name] = value
		if importLinuxMemory(read) {
			t.Error("unsafe memory estimate", name)
		}
		files[name] = old
	}
}
