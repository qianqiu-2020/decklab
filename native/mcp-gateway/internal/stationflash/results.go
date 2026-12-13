package stationflash

import (
	"maps"
	"math"
)

func CombinedResult(fw, system Document, failed bool) Document {
	out := maps.Clone(system)
	if out == nil {
		out = Document{}
	}
	for _, k := range []string{"written_bytes", "verified_bytes", "readback_bytes"} {
		a, b := count64(fw[k]), count64(system[k])
		if fw[k] == nil {
			a = 0
		}
		if system[k] == nil {
			b = 0
		}
		if a >= 0 && b >= 0 && b <= math.MaxInt64-a {
			out[k] = a + b
		} else {
			delete(out, k)
		}
	}
	for _, key := range []string{"nor_after", "ec_result"} {
		if fw[key] != nil {
			out[key] = fw[key]
		}
	}
	if failed {
		delete(out, "ok")
		if system["write_result"] != "unknown" {
			out["write_result"] = "partial"
		}
		return out
	}
	before, after := fw["verify_result"], system["verify_result"]
	if before == "skipped" || after == "skipped" {
		out["verify_result"] = "skipped"
	} else if !(before == "verified" && after == "verified" || before == "not-requested" && after == "not-requested") {
		out["verify_result"] = "unavailable"
	}
	return out
}
