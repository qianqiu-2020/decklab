//go:build decklab_registry_slice

package stationcore

import (
	"cmp"
	"decklab/mcp-gateway/internal/stationtask"
)

func (s *Station) history(r request, v view) (object, error) {
	q := r.q.Get
	if q("capture") == "1" {
		result := object{"capture_events": []object{}}
		if v.b != nil && r.connection == "" {
			saved, e := s.registry.Terminal(r.ctx, stationtask.TerminalRequest{Action: "capture", Serial: v.serial()})
			if e != nil {
				return nil, e
			}
			if saved.Capture != nil {
				items := *saved.Capture
				result["capture_events"] = items[:min(len(items), 24)]
			}
		}
		return result, nil
	}
	if r.connection != "" {
		return nil, problem(403, "board history requires an identified board")
	}
	kind := q("session_kind")
	off, x := number(cmp.Or(q("session_offset"), q("offset")), 0, 0, 1<<31-1)
	events, y := number(q("event_offset"), 0, 0, 1<<31-1)
	limit, z := number(q("limit"), 50, 1, 50)
	if x != nil || y != nil || z != nil || kind != "" && kind != "ssh" && kind != "adb" {
		return nil, problem(400, "invalid history parameters")
	}
	out := object{"sessions": []object{}, "events": []object{}, "session_total": 0, "event_total": 0, "session_offset": off, "event_offset": events, "next_offset": off}
	if v.serial() != "" {
		data, e := s.registry.Terminal(r.ctx, stationtask.TerminalRequest{Action: "history", Serial: v.serial(), Kind: kind, SessionOffset: off, EventOffset: events, Limit: int(limit)})
		if e != nil {
			return nil, e
		}
		page := data.History
		out["sessions"], out["events"] = page.Sessions, page.Events
		out["session_total"], out["event_total"], out["next_offset"] = page.SessionTotal, page.EventTotal, off+int64(len(page.Sessions))
	}
	return out, nil
}
