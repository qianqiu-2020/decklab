package stationuart

import (
	"context"
	"os"
	"os/exec"
	"time"
)

// TIOCEXCL only prevents future opens. Check both names of each UART for
// existing readers in one pass, without opening any device for inspection.
func ExternalReaders(ports []Port) map[Port]*Conflict {
	paths := macReaderPaths(ports)
	if len(paths) == 0 {
		return nil
	}
	args := []string{"-nP", "-F0pcfan", "--"}
	for path := range paths {
		args = append(args, path)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	// lsof can exit 1 when only some of the supplied paths are open.
	data, _ := exec.CommandContext(ctx, "/usr/sbin/lsof", args...).Output()
	return macReaders(data, paths, os.Getpid())
}
