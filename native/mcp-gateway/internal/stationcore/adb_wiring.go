//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"maps"
	"sync"
	"time"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationusb"
)

type adbWiringScan struct {
	key     string
	expires time.Time
	client  *stationadb.Client
}
type adbWiringScans struct {
	mu    sync.Mutex
	scans []adbWiringScan
}

func (w *adbWiringScans) add(client *stationadb.Client) string {
	var id [16]byte
	rand.Read(id[:])
	key := hex.EncodeToString(id[:])
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.scans) >= 16 {
		w.scans = w.scans[1:]
	}
	w.scans = append(w.scans, adbWiringScan{key, time.Now().Add(5 * time.Minute), client})
	return key
}
func (w *adbWiringScans) get(key string) *stationadb.Client {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, scan := range w.scans {
		if scan.key == key && time.Now().Before(scan.expires) {
			return scan.client
		}
	}
	return nil
}

func (s *Station) checkADBBoard(ctx context.Context, v view) error {
	serial := v.serial()
	if serial == "" || !v.live() || !s.current(v) {
		return problem(409, "板卡尚未在线或身份有冲突")
	}
	row, e := s.registry.Directory(ctx, stationtask.DirectoryRequest{Action: "lookup", Serial: &serial})
	if e != nil {
		return e
	}
	if row.Record == nil || row.Record.Board == nil || row.Record.DetectedAt != nil {
		return problem(409, "板卡尚未在线或身份有冲突")
	}
	return nil
}
func (s *Station) caseHardware(r request, v view, out object) (object, error) {
	q := r.q
	if q.Get("adb_binding") == "1" || q.Get("adb_discovery") == "start" {
		if q.Get("serial") == "" || q.Get("connection_id") == "" {
			return nil, problem(400, "USB 接线查询需要确认板号和当前连接")
		}
		if e := s.checkADBBoard(r.ctx, v); e != nil {
			return nil, e
		}
		client := s.config.ADB
		if !client.Ready() {
			return nil, problem(503, "控制机缺少 adb")
		}
		if q.Get("adb_discovery") == "start" {
			scan, e := client.WiringScan(r.ctx)
			if e != nil {
				return nil, problem(503, "控制机暂时无法读取 USB 调试连接")
			}
			return object{"adb_scan": s.adbScans.add(scan)}, nil
		}
		var d stationadb.Device
		var e error
		if q.Has("adb_scan") {
			scan := s.adbScans.get(q.Get("adb_scan"))
			if scan == nil {
				return nil, problem(409, "ADB 发现轮次已结束")
			}
			release, err := s.borrowTransport(r.ctx, v, "adb")
			if err != nil {
				return nil, err
			}
			defer release()
			d, e = scan.Find(r.ctx, stationadb.Search{Serial: v.serial(), Registered: s.adbPort(v.serial()), Remembered: v.b.adbPath})
		} else {
			d, e = s.findADB(r.ctx, v, false, nil)
		}
		if e != nil {
			return nil, adbLookupFailure(e)
		}
		if e = s.checkADBBoard(r.ctx, v); e != nil {
			return nil, e
		}
		if d.Serial != v.serial() || stationusb.ValidPath(d.Port) && !d.Generation.Known() || !client.Verify(d) {
			return nil, problem(409, "USB 连接已变化，请重新检测")
		}
		return object{"adb_binding": object{"serial": d.Serial, "connection_id": v.connection(), "usb_port": d.Port, "boot_id": d.BootID}}, nil
	}
	if r.actor == "web" {
		if registered := s.caseWiring(v.serial()); registered != nil {
			out["test_cases"], out["test_cases_configured"] = registered["cases"], true
			if !s.config.ADB.Ready() {
				out["test_cases"] = []string{}
			}
		}
		if q.Get("test_cases") == "1" {
			maps.Copy(out, s.caseAvailability(r.ctx, v))
		}
	}
	if !s.current(v) {
		return nil, staleWiring()
	}
	return out, nil
}
