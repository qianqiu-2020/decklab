//go:build arm64

package stationflash

import "golang.org/x/sys/unix"

func importMemoryAvailable() bool {
	return importPressureNormal(unix.SysctlUint32)
}

// Parallel readback adds a 1 MiB buffer to the normal pgzip path.
// Only admit a new run under confirmed normal system memory pressure.
func importPressureNormal(read func(string) (uint32, error)) bool {
	level, err := read("kern.memorystatus_vm_pressure_level")
	return err == nil && level == 1 // NOTE_MEMORYSTATUS_PRESSURE_NORMAL
}
