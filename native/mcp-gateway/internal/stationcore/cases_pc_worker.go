//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"sync"
	"time"

	"decklab/mcp-gateway/internal/stationcases"
	"decklab/mcp-gateway/internal/stationtitanx"
)

// A local capability report is evidence of a running worker, not permission
// to run anything. Never persist it or recover it after a collector restart.
type pcBinding struct {
	actor, revision, device, key, connection string
}

type pcReport struct {
	boards  map[string]pcBinding // serial -> current attachment
	expires time.Time
}

func (r pcReport) confirms(serial string, b pcBinding) bool {
	return b.actor != "" && r.boards[serial] == b && time.Now().Before(r.expires)
}

func (s *Station) reportPCWorker(r request) error {
	denied := problem(403, "此操作仅供本机 TitanX 执行器使用")
	if !caseAgent.MatchString(r.actor) || r.owner || r.connection != "" || len(r.q) != 0 {
		return denied
	}
	bad := problem(400, "上位机执行信息不完整")
	for k := range r.data {
		switch k {
		case "actor", "node_id", "capability", "devices":
		default:
			return bad
		}
	}
	worker := stationtitanx.Station{Workbench: s.config.workbench}
	profile := worker.WorkerProfile(r.ctx, s.grants, r.actor)
	if profile == nil || profile.Node != r.data["node_id"] {
		return denied
	}
	devices, ok := r.data["devices"].([]any)
	if !ok || len(devices) > len(profile.Devices) || r.data["capability"] != "pc-shell-compat-v1" {
		return bad
	}
	boards := make(map[string]pcBinding, len(devices))
	for _, raw := range devices {
		row, _ := raw.(object)
		serial, device := text(row, "serial"), text(row, "device_code")
		key, connection := text(row, "key"), text(row, "connection_id")
		if len(row) != 4 || serial == "" || device == "" || key == "" || connection == "" || boards[serial].actor != "" {
			return bad
		}
		v, err := s.selectView(key, serial, connection)
		if profile.Devices[serial] != device || err != nil || v.byPort() || !v.live() {
			return problem(409, "当前工位配置或板卡槽位已变化")
		}
		boards[serial] = pcBinding{actor: r.actor, revision: profile.Revision, device: device, key: key, connection: connection}
	}
	// A full report replaces all prior slots. Allow one missed 30 s tick.
	s.pcCases.mu.Lock()
	s.pcCases.worker = pcReport{boards: boards, expires: time.Now().Add(75 * time.Second)}
	s.pcCases.mu.Unlock()
	return nil
}

func (s *Station) currentPCWorker(ctx context.Context, site *stationcases.Platform, serial, device string) (pcBinding, bool) {
	s.pcCases.mu.Lock()
	report := s.pcCases.worker
	s.pcCases.mu.Unlock()
	b := report.boards[serial]
	if b.device != device || !report.confirms(serial, b) {
		return pcBinding{}, false
	}
	// Match the active account as well as the site. A site fingerprint
	// alone is shared by every account on the same service.
	m, err := site.LocalPersonalMapping(s.config.workbench, serial)
	if err != nil || m == nil || m.Code != device {
		return pcBinding{}, false
	}
	worker := stationtitanx.Station{Workbench: s.config.workbench}
	profile := worker.WorkerProfile(ctx, s.grants, b.actor)
	if profile == nil || profile.Revision != b.revision || profile.Origin != site.Fingerprint() || profile.Devices[serial] != device {
		return pcBinding{}, false
	}
	v, err := s.selectView(b.key, serial, b.connection)
	if err != nil || !v.live() || v.byPort() {
		return pcBinding{}, false
	}
	// An empty report can arrive while the grant lookup is in flight.
	s.pcCases.mu.Lock()
	defer s.pcCases.mu.Unlock()
	return b, s.pcCases.worker.confirms(serial, b)
}

// Each authoring request and each plan has its own platform client. Pin the
// first local confirmation so later checks cannot follow a replaced board.
func (s *Station) casePlatform(pin *pcBinding) (*stationcases.Platform, error) {
	p, err := s.config.workbench.Configured()
	if err == nil && p != nil {
		p.LocalReleaseIndex = sync.OnceValues(func() (*stationcases.ReleaseIndex, error) {
			return stationcases.InstalledReleaseIndex(s.config.Base, s.config.BundleRoot)
		})
		p.LocalBoardPresent = func(serial string) bool {
			v, err := s.selectView("", serial, "")
			return err == nil && !v.byPort() && v.live() && s.current(v)
		}
		p.LocalPCShell = func(ctx context.Context, serial, device string) bool {
			b, ok := s.currentPCWorker(ctx, p, serial, device)
			if !ok || pin == nil {
				return ok
			}
			if pin.actor == "" {
				*pin = b
			}
			return *pin == b
		}
	}
	return p, err
}
