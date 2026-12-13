//go:build decklab_registry_slice

package stationcore

import (
	"math"
	"strconv"
)

func (s *Station) storage() object {
	total, free, ok := disk(s.config.Base)
	if !ok || total == 0 {
		return object{"available": false, "warning": true, "reason": "unavailable"}
	}
	percent := 100 * float64(free) / float64(total)
	mb, minimum := uint64(1024), uint64(5)
	if s.config.Settings != nil {
		env := s.config.Settings.Environment()
		if n, e := strconv.ParseUint(env["DISK_MIN_FREE_MB"], 10, 32); e == nil && n <= 1048576 {
			mb = n
		}
		if n, e := strconv.ParseUint(env["DISK_MIN_FREE_PERCENT"], 10, 32); e == nil && n <= 100 {
			minimum = n
		}
	}
	warn := free < mb<<20 || percent < float64(minimum)
	reason := ""
	if warn {
		reason = "low-space"
	}
	return object{"available": true, "total": total, "free": free, "free_percent": math.RoundToEven(percent*100) / 100, "warning": warn, "reason": reason}
}
