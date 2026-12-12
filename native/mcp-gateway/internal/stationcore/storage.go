//go:build decklab_registry_slice

package stationcore

import "math"

func (s *Station) storage() object {
	total, free, ok := disk(s.config.Base)
	if !ok || total == 0 {
		return object{"available": false, "warning": true, "reason": "unavailable"}
	}
	percent := 100 * float64(free) / float64(total)
	warn := free < 1<<30 || percent < 5
	reason := ""
	if warn {
		reason = "low-space"
	}
	return object{"available": true, "total": total, "free": free, "free_percent": math.RoundToEven(percent*100) / 100, "warning": warn, "reason": reason}
}
