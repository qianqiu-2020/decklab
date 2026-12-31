//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"testing"

	"decklab/mcp-gateway/internal/stationtask"
)

func (f *apiFixture) expireLeaseRow(t *testing.T, query string, args ...any) {
	t.Helper()
	db, err := openFixtureRegistry(f.s)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	result, err := db.Exec(query, args...)
	if err != nil {
		t.Fatal(err)
	}
	if n, e := result.RowsAffected(); e != nil || n != 1 {
		t.Fatalf("changed %d fixture rows: %v", n, e)
	}
}

func TestAutoReturnBoardInput(t *testing.T) {
	for _, scenario := range []string{"idle", "keyboard-after-claim", "status-first", "busy", "task", "renewed", "fenced", "new-keyboard", "return-controller", "different-connection"} {
		t.Run(scenario, func(t *testing.T) {
			f := apiStation(t, false)
			const path = "input-owner?serial=BOARD-1"
			raw := object{"serial": "BOARD-1", "client_id": "a", "connection_id": f.a.id}
			if scenario == "return-controller" {
				f.call(t, "input-claim", object{"serial": "BOARD-1", "connection_id": f.a.id, "client_id": "first"}, 200)
				raw["takeover"] = true
			}
			var keyboard object
			if scenario != "keyboard-after-claim" {
				keyboard = child(f.call(t, "input-claim", raw, 200), "input_owner")
			}
			board := object{"scope": "board", "serial": "BOARD-1", "connection_id": f.a.id, "client_id": "a"}
			claim := f.call(t, "input-claim", board, 200)
			proof := child(claim, "execution_lease")
			if scenario == "keyboard-after-claim" {
				raw["execution_lease"] = proof
				keyboard = child(f.call(t, "input-claim", raw, 200), "input_owner")
			}
			if scenario == "new-keyboard" {
				raw["id"] = keyboard["id"]
				f.call(t, "input-release", raw, 200)
				delete(raw, "id")
				raw["execution_lease"] = proof
				keyboard = child(f.call(t, "input-claim", raw, 200), "input_owner")
			}
			if scenario == "renewed" {
				f.call(t, "input-renew", object{"serial": "BOARD-1", "client_id": "a", "scope": "board", "execution_lease": proof, "ttl": 600}, 200)
			} else {
				f.expireLeaseRow(t, "UPDATE board_input_owners SET expires=1")
			}
			switch scenario {
			case "status-first":
				if child(f.call(t, path, nil, 200), "input_owner")["state"] != "recovery" {
					t.Fatal("expired lease was still active")
				}
			case "busy":
				f.a.write.Lock()
			case "task":
				f.expireLeaseRow(t, "INSERT INTO flash_resource_holds VALUES('board:BOARD-1','pending','recovery',1)")
			case "fenced":
				f.expireLeaseRow(t, "UPDATE board_input_owners SET state='recovery'")
			case "different-connection":
				f.expireLeaseRow(t, "INSERT INTO events(serial,ts,actor,action,detail) VALUES('BOARD-1',1,'web','serial-attachment-retired',?)", f.a.id)
			}
			f.s.expireDueLeases(epoch() + 700)
			if scenario == "busy" {
				f.a.write.Unlock()
			}
			owner := func() *stationtask.LeaseOwner {
				r, err := f.s.registry.Lease(t.Context(), stationtask.LeaseRequest{Actor: "service", Serial: "BOARD-1", Action: "status"})
				if err != nil {
					t.Fatal(err)
				}
				return r.InputOwner
			}
			if scenario == "new-keyboard" || scenario == "return-controller" {
				if owner() != nil || f.a.input.owner()["id"] != keyboard["id"] {
					t.Fatal("ending the board claim must preserve an independent keyboard handoff")
				}
				return
			}
			if scenario != "idle" && scenario != "status-first" && scenario != "keyboard-after-claim" {
				if o := owner(); o == nil || o.ID != proof["id"] || f.a.input.owner()["id"] != keyboard["id"] {
					t.Fatal("unrelated or busy input released")
				}
				if scenario != "busy" && scenario != "task" {
					return
				}
				if scenario == "task" {
					f.expireLeaseRow(t, "DELETE FROM flash_resource_holds WHERE task_id='pending'")
				}
				f.s.expireDueLeases(epoch() + 710)
			}
			if owner() != nil || f.a.input.owner() != nil {
				t.Fatal("idle input was not returned")
			}
			f.call(t, "input-renew", object{"scope": "board", "serial": "BOARD-1", "client_id": "a", "execution_lease": proof}, 423)
			f.call(t, "session-send", object{"serial": "BOARD-1", "connection_id": f.a.id, "client_id": "a", "sid": "serial", "execution_lease": proof, "data": "never"}, 423)
			board["client_id"] = "b"
			next := child(f.call(t, "input-claim", board, 200), "input_owner")
			if next["generation"] == child(claim, "input_owner")["generation"] {
				t.Fatal("reused expired generation")
			}
			f.s.expireDueLeases(epoch() + 750)
			if o := owner(); o == nil || o.ID != next["id"] {
				t.Fatal("stale expiry returned new lease")
			}
			f.expect(t, "")
		})
	}
}

func TestAutoReturnOneCommandChannel(t *testing.T) {
	for _, ch := range []string{"ssh", "adb", "serial"} {
		t.Run(ch, func(t *testing.T) {
			f := apiStation(t, false)
			first := f.channelClaim(t, ch)
			other := "ssh"
			if ch == "adb" {
				other = "adb"
			}
			second := f.namedClaim(t, other, "parallel")
			f.expireLeaseRow(t, "UPDATE channel_input_owners SET expires=1 WHERE id=?", child(first, "execution_lease")["id"])
			f.call(t, "input-owner?serial=BOARD-1&scope=channel&channel="+ch+"&client_id=debug-"+ch, nil, 200)
			f.s.expireDueLeases(epoch() + 1e3)
			r, err := f.s.registry.Lease(t.Context(), stationtask.LeaseRequest{Actor: "service", Serial: "BOARD-1", Action: "status"})
			if err != nil || len(r.ChannelOwners) != 1 || len(r.ChannelOwners[other]) != 1 || r.ChannelOwners[other][0].ID != child(second, "execution_lease")["id"] {
				t.Fatal("wrong session returned", err, r.ChannelOwners)
			}
			f.call(t, "input-release", second, 200)
			f.channelClaim(t, ch)
			f.expect(t, "")
		})
	}
}
