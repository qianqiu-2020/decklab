//go:build decklab_registry_slice

package stationcore

import (
	"encoding/json"
	"math/big"
	"regexp"
	"strconv"
	"strings"
)

type usageSample struct {
	At     float64        `json:"sampled_at"`
	Source string         `json:"source,omitempty"`
	CPU    *float64       `json:"cpu,omitempty"`
	Cores  *usageCores    `json:"cpu_cores,omitempty"`
	Memory *usageCapacity `json:"memory,omitempty"`
	Disk   *usageCapacity `json:"disk,omitempty"`
}
type usageCores struct {
	Used   float64      `json:"used"`
	Total  int          `json:"total"`
	Models []usageModel `json:"models"`
}
type usageModel struct {
	Name    string   `json:"name"`
	Count   int      `json:"count"`
	Used    *float64 `json:"used,omitempty"`
	Percent *float64 `json:"percent,omitempty"`
}
type usageCapacity struct {
	Percent float64     `json:"percent"`
	Used    json.Number `json:"used_kib"`
	Total   json.Number `json:"total_kib"`
}

func usageRound(v float64) float64 {
	n, _ := strconv.ParseFloat(strconv.FormatFloat(v, 'f', 2, 64), 64)
	return n
}

// The inherited protocol accepts up to 20 decimal digits per counter.
// Subtract before converting to float so a small delta is never rounded away.
func usagePair(raw string) (total, second *big.Int) {
	fields := strings.Fields(raw)
	if len(fields) != 2 {
		return nil, nil
	}
	for _, v := range fields {
		if len(v) > 20 || strings.Trim(v, "0123456789") != "" {
			return nil, nil
		}
	}
	total, _ = new(big.Int).SetString(fields[0], 10)
	second, _ = new(big.Int).SetString(fields[1], 10)
	return
}

func usageRatio(used, total *big.Int, scale int) float64 {
	numerator := new(big.Int).Mul(used, big.NewInt(int64(scale)))
	value, _ := new(big.Rat).SetFrac(numerator, total).Float64()
	return value
}

func usageStorage(raw string, available bool) *usageCapacity {
	total, n := usagePair(raw)
	if total == nil || total.Sign() == 0 || n.Cmp(total) > 0 {
		return nil
	}
	if available {
		n.Sub(total, n)
	}
	return &usageCapacity{usageRound(usageRatio(n, total, 100)), json.Number(n.String()), json.Number(total.String())}
}

func usageDelta(before, after string) (used, total *big.Int) {
	start, idle := usagePair(before)
	end, wait := usagePair(after)
	if start == nil || end == nil {
		return nil, nil
	}
	total = end.Sub(end, start)
	wait.Sub(wait, idle)
	if total.Sign() <= 0 || wait.Sign() < 0 || wait.Cmp(total) > 0 {
		return nil, nil
	}
	return wait.Sub(total, wait), total
}

var (
	usageModels = regexp.MustCompile(`\b(X100|A100|X60):([1-9][0-9]{0,3})\b`)
	usageK1     = regexp.MustCompile(`(?i)\bK1\b`)
)

func usageClusters(facts map[string]string, order []string, online int, aggregate float64) []usageModel {
	counts := map[string]int{}
	for _, match := range usageModels.FindAllStringSubmatch(facts["cpu_models"], -1) {
		counts[match[1]], _ = strconv.Atoi(match[2])
	}
	if len(counts) == 0 && online <= 8 && usageK1.MatchString(facts["model"]) {
		counts["X60"] = online
	}
	models := []usageModel{}
	if counts["X100"]+counts["A100"]+counts["X60"] != online {
		return models
	}

	// Missing or hot-unplugged cores invalidate their own cluster only.
	busy := map[string]float64{}
	seen := map[string]int{}
	for _, key := range order {
		name := facts[key]
		core, ok := strings.CutPrefix(key, "cpu_type_")
		if !ok || core == "" || strings.Trim(core, "0123456789") != "" || counts[name] == 0 {
			continue
		}
		used, total := usageDelta(facts["cpu_before_core_"+core], facts["cpu_after_core_"+core])
		if used != nil {
			busy[name] += usageRatio(used, total, 1)
			seen[name]++
		}
	}
	for _, name := range []string{"X100", "A100", "X60"} {
		count := counts[name]
		if count == 0 {
			continue
		}
		row := usageModel{Name: name, Count: count}
		if seen[name] == count || len(counts) == 1 {
			n := busy[name]
			if seen[name] != count {
				n = aggregate
			}
			used, percent := usageRound(n), usageRound(100*n/float64(count))
			row.Used, row.Percent = &used, &percent
		}
		models = append(models, row)
	}
	return models
}

func (sample *usageSample) cpu(facts map[string]string, order []string) {
	before, after := strings.Fields(facts["cpu_before"]), strings.Fields(facts["cpu_after"])
	if len(before) != len(after) || len(after) < 2 || len(after) > 3 {
		return
	}
	var online uint64
	if len(after) == 3 {
		for _, raw := range []string{before[2], after[2]} {
			if len(raw) > 20 || strings.Trim(raw, "0123456789") != "" {
				return
			}
		}
		if strings.TrimLeft(before[2], "0") != strings.TrimLeft(after[2], "0") {
			return
		}
		online, _ = strconv.ParseUint(after[2], 10, 64)
	}
	used, total := usageDelta(strings.Join(before[:2], " "), strings.Join(after[:2], " "))
	if used == nil {
		return
	}
	percent := usageRound(usageRatio(used, total, 100))
	sample.CPU = &percent
	if online > 0 && online <= 4096 {
		n := usageRatio(used, total, int(online))
		sample.Cores = &usageCores{usageRound(n), int(online), usageClusters(facts, order, int(online), n)}
	}
}

// Only explicitly selected numeric resource counters reach SQLite.
// Host public keys are kept separately in the sampler for the current boot.
func parseUsage(raw, source string, at float64) (*liveUsage, string) {
	facts := map[string]string{}
	var keys, order, links []string
	for line := range strings.SplitSeq(raw, "\n") {
		key, value, ok := strings.Cut(strings.TrimSuffix(line, "\r"), "=")
		if !ok {
			continue
		}
		if key == "lan" {
			if len(links) < 9 {
				links = append(links, value)
			}
			continue
		}
		if strings.HasPrefix(key, "host_key_") {
			if len(keys) < 64 && len(value) <= 16384 {
				keys = append(keys, value)
			}
			continue
		}
		if _, exists := facts[key]; !exists && strings.HasPrefix(key, "cpu_type_") {
			order = append(order, key)
		}
		facts[key] = value
	}
	sample := &liveUsage{
		usageSample: usageSample{At: at, Source: source, Memory: usageStorage(facts["mem"], true), Disk: usageStorage(facts["disk"], false)},
		observation: runtimeObservation{At: at, Source: source, boot: facts["boot_id"], Ethernet: ethernetLinks(links, facts["lan_count"])},
	}
	sample.cpu(facts, order)
	if sample.CPU == nil && sample.Memory == nil && sample.Disk == nil && len(sample.observation.Ethernet) == 0 {
		sample = nil
	}
	return sample, strings.Join(keys, "\n")
}
