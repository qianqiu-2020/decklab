//go:build decklab_registry_slice

package stationtitanx

import "testing"

func TestStatusKeepsBoardIdentitySeparateFromAvailableSlots(t *testing.T) {
	for _, mode := range []string{"personal", "lab"} {
		t.Run(mode, func(t *testing.T) {
			s, f, cfg := personalSetup(t)
			if mode == "lab" {
				s, f, cfg = initialized(t)
			} else if _, err := s.Request(t.Context(), object{"action": "titanx-initialize", "configuration": cfg}); err != nil {
				t.Fatal(err)
			}
			f.devices = append(f.devices,
				object{"key": "portA", "management_mode": "port", "serial": "STALE", "info": object{"identity_status": "confirmed"}},
				object{"key": "portB", "management_mode": "port", "serial": "", "info": object{"identity_status": "confirmed"}},
				object{"key": "unverified", "serial": "PENDING", "info": object{"identity_status": "provisional"}})
			f.devices[0]["label"] = "selected board"
			read := func() object {
				reply, err := s.Request(t.Context(), object{"action": "titanx-status"})
				if err != nil {
					t.Fatal(err)
				}
				all, ok := reply["boards"].([]object)
				if !ok || len(all) != 2 || all[0]["serial"] != "ONE" || all[0]["label"] != "selected board" || all[1]["serial"] != "TWO" {
					t.Fatal("missing, unverified, or overwritten board in overview")
				}
				return reply
			}
			reply := read()
			if remaining, ok := reply["available_boards"].([]object); !ok || len(remaining) != 1 || remaining[0]["serial"] != "TWO" {
				t.Fatal("configured board offered for enrollment")
			}
			f.reject = 503
			read()
		})
	}
}

func TestResumeRequiresConfirmedBoard(t *testing.T) {
	s, f, cfg := personalSetup(t)
	created, err := s.Request(t.Context(), object{"action": "titanx-initialize", "configuration": cfg})
	if err != nil {
		t.Fatal(err)
	}
	change := object{"action": "titanx-maintain", "operation": "pause", "revision": created["revision"], "slot": "1", "serial": "ONE"}
	paused, err := s.Request(t.Context(), change)
	if err != nil {
		t.Fatal(err)
	}
	change["operation"], change["revision"] = "resume", paused["revision"]
	f.devices[0]["management_mode"] = "port"
	if _, err = s.Request(t.Context(), change); err == nil {
		t.Fatal("port inherited a paused board's slot")
	}
	delete(f.devices[0], "management_mode")
	if _, err = s.Request(t.Context(), change); err != nil {
		t.Fatal(err)
	}
}
