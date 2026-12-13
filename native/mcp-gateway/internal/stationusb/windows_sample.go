package stationusb

import (
	"bytes"
	"encoding/binary"
	"maps"
	"math"
	"strconv"
	"strings"
	"unicode/utf16"

	"decklab/mcp-gateway/internal/stationuart"
)

type ucxDevice struct {
	controller uint64
	ports      string
}

type ucxSample struct {
	controllers map[uint64]string
	devices     map[uint64]ucxDevice
	removed     map[uint64]bool
	transfers   map[[2]uint64][2]uint64
}

func newUCXSample() *ucxSample {
	return &ucxSample{map[uint64]string{}, map[uint64]ucxDevice{}, map[uint64]bool{}, map[[2]uint64][2]uint64{}}
}

// Read UCX rundown and completion headers only. Device creation or removal
// invalidates the handle for this entire sample, even if a port is reused.
func (s *ucxSample) add(event uint16, version byte, d []byte) {
	le := binary.LittleEndian
	switch event {
	case 3:
		if version != 0 || len(d) < 38 {
			return
		}
		raw := d[36:]
		for range 3 {
			i := bytes.IndexByte(raw, 0)
			if i < 0 {
				return
			}
			raw = raw[i+1:]
		}
		path := make([]uint16, 0, len(raw)/2)
		for len(raw) >= 2 && le.Uint16(raw) != 0 {
			path = append(path, le.Uint16(raw))
			raw = raw[2:]
		}
		name, _, _ := strings.Cut(string(utf16.Decode(path)), "#{")
		name = strings.TrimPrefix(strings.TrimPrefix(name, "\\\\?\\"), "\\??\\")
		if name != "" {
			s.controllers[le.Uint64(d)] = strings.ToUpper(strings.ReplaceAll(name, "#", "\\"))
		}
	case 5:
		if version != 0 || len(d) < 56 {
			return
		}
		depth := le.Uint32(d[28:])
		if depth < 1 || depth > 6 {
			return
		}
		ports := make([]string, depth)
		for i := range ports {
			p := le.Uint32(d[32+4*i:])
			if p < 1 || p > 255 {
				return
			}
			ports[i] = strconv.Itoa(int(p))
		}
		s.devices[le.Uint64(d[16:])] = ucxDevice{le.Uint64(d), strings.Join(ports, ".")}
	case 14, 15:
		if len(d) >= 24 {
			s.removed[le.Uint64(d[16:])] = true
		}
	case 21, 24, 27, 31:
		header := 40
		if event == 31 {
			header = 42
		}
		if version > 1 || len(d) < header+40 || le.Uint32(d[header+4:]) != 0 {
			return
		}
		direction := le.Uint32(d[header+32:]) & 1
		n := uint64(le.Uint32(d[header+36:]))
		if event == 31 {
			// Isochronous transfers report completion separately for each packet.
			count := int(le.Uint16(d[40:]))
			start := header + 140
			if start+count*12 > len(d)-4 {
				return
			}
			n = 0
			for i := range count {
				packet := d[start+12*i:]
				if le.Uint32(packet[8:]) == 0 {
					n += uint64(le.Uint32(packet[4:]))
				}
			}
		}
		key := [2]uint64{le.Uint64(d), le.Uint64(d[8:])}
		total := s.transfers[key]
		total[direction] += n
		s.transfers[key] = total
	}
}

func (s *ucxSample) report(before, after stationuart.WindowsUSBInventory, seconds float64, lost uint64) node {
	devices := node{}
	result := node{"available": true, "devices": devices, "dropped": lost}
	if !maps.Equal(before.Controllers, after.Controllers) || seconds <= 0 {
		result["dropped"] = max(uint64(1), lost)
		return result
	}
	indexes := map[string]int{}
	for bus, id := range before.Controllers {
		if _, dup := indexes[id]; dup || id == "" {
			indexes[id] = 0
		} else {
			indexes[id] = bus
		}
	}
	initial := map[string]string{}
	for _, d := range before.Devices {
		if d.Instance != "" {
			initial[d.Path] = d.Instance
		}
	}
	for _, d := range after.Devices {
		if d.Instance != "" && initial[d.Path] == d.Instance {
			devices[d.Path] = node{"instance": d.Instance, "supported": false}
		}
	}
	seen := map[string]bool{}
	for device, info := range s.devices {
		bus := indexes[s.controllers[info.controller]]
		if bus == 0 || s.removed[device] {
			continue
		}
		path := strconv.Itoa(bus) + "-" + info.ports
		if devices[path] == nil {
			continue
		}
		if seen[path] {
			devices[path] = node{"instance": initial[path], "supported": false}
			continue
		}
		seen[path] = true
		counters := s.transfers[[2]uint64{info.controller, device}]
		rate := func(v uint64) int64 { return int64(math.RoundToEven(float64(v) / seconds)) }
		devices[path] = node{"instance": initial[path], "tx_bytes_per_second": rate(counters[0]), "rx_bytes_per_second": rate(counters[1])}
	}
	return result
}
