//go:build decklab_registry_slice

package stationcore

import (
	"cmp"
	"context"
	"encoding/json"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"

	"decklab/mcp-gateway/internal/stationtask"
)

const (
	usageHour     = 3600
	usageDay      = 24 * usageHour
	usageWeek     = 7 * usageDay
	usageInterval = 60
	usageRecent   = 64
)

// Only the background sampler populates this cache. Device polling never
// issues a command, waits for a sample or loads the history from disk.
type usageSampler struct {
	mu     sync.RWMutex
	recent map[string][]usageSample
}

func (s *Station) usageList(ctx context.Context, serial string, start, end float64, limit int) ([]usageSample, error) {
	r, e := s.registry.Usage(ctx, stationtask.UsageRequest{Action: "list", Serial: serial, Start: start, End: end, Limit: limit})
	if e != nil {
		return nil, e
	}
	samples := make([]usageSample, 0, len(*r.Samples))
	for _, raw := range *r.Samples {
		var sample usageSample
		if e = json.Unmarshal(raw, &sample); e != nil {
			return nil, e
		}
		if sample.At >= start && sample.At <= end {
			samples = append(samples, sample)
		}
	}
	return samples, nil
}

func (s *Station) usageHistory(r request) (int, object, error) {
	if r.connection != "" {
		return 403, nil, problem(403, "Performance history requires board access")
	}
	v, e := r.target(s)
	if e != nil || v.serial() == "" || r.q.Has("serial") && r.q.Get("serial") != v.serial() {
		return 404, nil, problem(404, "no such board")
	}
	window := usageHour
	switch r.q.Get("range") {
	case "", "hour":
	case "day":
		window = usageDay
	case "week":
		window = usageWeek
	default:
		return 400, nil, problem(400, "invalid performance history range")
	}
	now := epoch()
	end := now
	if r.q.Has("end") {
		end, e = strconv.ParseFloat(strings.TrimSpace(r.q.Get("end")), 64)
		if e != nil || math.IsNaN(end) || end < now-usageWeek || end > now {
			return 400, nil, problem(400, "invalid performance history end time")
		}
	}
	start := end - float64(window)
	samples, e := s.usageList(r.ctx, v.serial(), max(start, now-usageWeek), end, window/usageInterval+usageRecent)
	if e != nil {
		return 503, object{"code": "board-usage-unavailable"}, problem(503, "性能历史暂不可读取")
	}
	return 200, object{"key": v.key(), "start": start, "end": end, "usage": usageSummary(samples)}, nil
}

func usageSummary(samples []usageSample) object {
	result := object{}
	if len(samples) == 0 {
		return result
	}
	last := samples[len(samples)-1]
	result["sampled_at"] = last.At
	if last.Source != "" {
		result["source"] = last.Source
	}
	if last.CPU != nil {
		result["cpu"] = *last.CPU
	}
	if last.Cores != nil {
		result["cpu_cores"] = last.Cores
	}
	if last.Memory != nil {
		result["memory"] = last.Memory
	}
	if last.Disk != nil {
		result["disk"] = last.Disk
	}
	trend := make([][]any, 0, len(samples))
	for _, sample := range samples {
		row := []any{sample.At, nil, nil, nil}
		if sample.CPU != nil {
			row[1] = *sample.CPU
		}
		if sample.Memory != nil {
			row[2] = sample.Memory.Percent
		}
		if sample.Disk != nil {
			row[3] = sample.Disk.Percent
		}
		if cores := sample.Cores; cores != nil && cores.Total > 0 {
			row[1] = usageRound(100 * cores.Used / float64(cores.Total))
			clusters := object{}
			for _, model := range cores.Models {
				if model.Percent != nil {
					clusters[model.Name] = *model.Percent
				}
			}
			if len(clusters) != 0 {
				row = append(row, clusters)
			}
		}
		trend = append(trend, row)
	}
	result["trend"] = trend
	return result
}

func (s *Station) usageSnapshot(v view, restricted bool) object {
	if restricted || !v.live() || v.serial() == "" {
		return object{}
	}
	now := epoch()
	u := &s.usage
	u.mu.RLock()
	samples := u.recent[v.serial()]
	recent := make([]usageSample, 0, len(samples))
	for _, sample := range samples {
		if sample.At >= now-usageHour && sample.At <= now {
			recent = append(recent, sample)
		}
	}
	u.mu.RUnlock()
	return usageSummary(recent)
}

func (s *Station) restoreUsage(ctx context.Context, live map[string]view) {
	u := &s.usage
	now := epoch()
	u.mu.Lock()
	if u.recent == nil {
		u.recent = map[string][]usageSample{}
	}
	for sn := range u.recent {
		if _, ok := live[sn]; !ok {
			delete(u.recent, sn)
		}
	}
	u.mu.Unlock()
	for sn := range live {
		u.mu.RLock()
		_, loaded := u.recent[sn]
		u.mu.RUnlock()
		if loaded {
			continue
		}
		if samples, e := s.usageList(ctx, sn, now-usageHour, now, usageRecent); e == nil {
			u.mu.Lock()
			u.recent[sn] = samples
			u.mu.Unlock()
		}
	}
}

func (s *Station) recordUsage(ctx context.Context, sn string, sample usageSample) {
	if raw, e := json.Marshal(sample); e == nil {
		// A failed persistence attempt must not erase a live observation.
		_, _ = s.registry.Usage(ctx, stationtask.UsageRequest{Action: "record", Serial: sn, Sample: raw})
	}
	u := &s.usage
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.recent == nil {
		u.recent = map[string][]usageSample{}
	}
	records := u.recent[sn]
	i, exists := slices.BinarySearchFunc(records, sample.At, func(item usageSample, at float64) int {
		return cmp.Compare(item.At, at)
	})
	if exists {
		records[i] = sample
	} else {
		records = slices.Insert(records, i, sample)
	}
	if len(records) > usageRecent {
		records = records[len(records)-usageRecent:]
	}
	u.recent[sn] = records
}
