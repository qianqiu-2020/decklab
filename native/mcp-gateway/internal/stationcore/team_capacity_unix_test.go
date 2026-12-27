//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationcases"
	"decklab/mcp-gateway/internal/stationtask"
)

// Keep the real collector, team admission, board leases, command admission
// and receipts. Replace only the remote plan wait and hardware.
func TestTeamMonitorsLeaveRoomForBoardCommands(t *testing.T) {
	for _, parents := range []int{2, 4} {
		t.Run(fmt.Sprintf("%d monitors", parents), func(t *testing.T) {
			opts := Options{Base: t.TempDir(), Directory: t.TempDir()}
			ports := []testPort{virtualPort(t, opts.Directory, "demo")}
			for i := 2; i <= 5; i++ {
				ports = append(ports, virtualPort(t, opts.Directory, fmt.Sprintf("board-%d", i)))
			}
			prepareStation(t, opts, ports...)
			f := openAPIStation(t, opts, ports[0])
			site, err := stationcases.NewPersonal("https://example.test", "example-mcp")
			if err != nil {
				t.Fatal(err)
			}
			attachments := make([]*attachment, len(ports))
			for i, p := range ports {
				attachments[i] = f.s.ports[p.port.Key]
				if attachments[i] == nil || attachments[i].serial() != fmt.Sprintf("BOARD-%d", i+1) {
					t.Fatal("fixture identity", i)
				}
			}
			hold := make(chan struct{})
			defer close(hold)
			monitor := func(i int) error {
				a := attachments[i]
				j := &job{s: f.s, kind: "board-test", r: request{ctx: t.Context(), actor: "web", owner: true, data: object{"source": "titanx", "case": json.Number("19")}}}
				j.admission.Actor, j.admission.Serial, j.admission.ConnectionID, j.admission.RequestID = "web", a.serial(), a.id, randomID()
				if _, err := j.teamCase(); err != nil {
					return err
				}
				c := &teamCase{platform: site, plan: stationcases.Plan{CaseID: 19, Code: fmt.Sprintf("pc-example:%d", i+1), Rounds: 500}}
				j.accept = c.accept
				j.run = func(j *job) error {
					if err := j.team(stationtask.TeamRun{Action: "claim"}); err != nil {
						return err
					}
					select {
					case <-hold:
					case <-j.ctx.Done():
					}
					return j.team(stationtask.TeamRun{Action: "finish", Cancelled: true, Error: "fixture ended"})
				}
				_, err := j.launch()
				return err
			}
			for i := range parents {
				if err := monitor(i); err != nil {
					t.Fatal(err)
				}
			}
			if parents == 4 {
				var busy *stationtask.QueueFailure
				if err := monitor(4); !errors.As(err, &busy) || busy.Status != 429 {
					t.Fatal("fifth monitor", err)
				}
			}
			// Boards 1 and 2 are still waiting for serial responses. Board 3
			// must be able to read its version through the debug bridge.
			reader := &recipeCommand{pause: make(chan struct{}, 1), started: make(chan struct{})}
			defer close(reader.pause)
			adb := new(simulatedCommand).client()
			adb.Identify = func(context.Context, string) (stationadb.Device, error) {
				return stationadb.Device{Serial: "BOARD-3", BootID: sampleBoot}, nil
			}
			adb.Prepare = func(context.Context, stationadb.Device) (stationadb.Channel, error) { return reader, nil }
			f.s.config.ADB = adb
			var ids []string
			var requests []object
			for i, a := range attachments {
				args := object{"scope": "board", "serial": a.serial(), "connection_id": a.id, "client_id": "first"}
				lease := f.call(t, "input-claim", args, 200)["execution_lease"]
				delete(args, "scope")
				args["kind"], args["request_id"], args["command"], args["timeout"], args["execution_lease"] = "serial-command", randomID(), "cat /etc/os-release", 10, lease
				if i == 2 {
					args["kind"] = "adb-command"
				}
				if i == 4 {
					f.call(t, "task-start", args, 429)
					f.call(t, "task?request_id="+text(args, "request_id"), nil, 404)
					break
				}
				id := text(child(f.call(t, "task-start", args, 202), "task"), "id")
				ids = append(ids, id)
				requests = append(requests, args)
				if i == 2 {
					select {
					case <-reader.started:
					case <-time.After(3 * time.Second):
						t.Fatal("missing third-board read", f.call(t, "task?id="+id, nil, 200))
					}
				} else {
					port := *f
					port.v = ports[i]
					port.readWire(t, id, "\r")
				}
			}
			// A lost response still resolves by its original ID at capacity.
			if got := child(f.call(t, "task-start", requests[2], 202), "task"); got["id"] != ids[2] {
				t.Fatal("request replay", got)
			}
			reader.pause <- struct{}{}
			if got := f.waitJob(t, ids[2]); got["state"] != "completed" || reader.count.Load() != 1 {
				t.Fatal("third-board read", got)
			}
			for _, i := range []int{0, 1, 3} {
				port := *f
				port.v = ports[i]
				port.v.feed(t, "\r\nroot@fixture:~# ")
				wire := port.readWire(t, ids[i], "}\r")
				frame := regexp.MustCompile("__SD_B_' '([0-9a-f]{24})__").FindStringSubmatch(wire)
				rc := regexp.MustCompile("__DECKLAB_SERIAL_RC_' '([0-9a-f]{24})__").FindStringSubmatch(wire)
				if len(frame) != 2 || len(rc) != 2 {
					t.Fatal("missing frame")
				}
				port.v.feed(t, "__SD_B_"+frame[1]+"__\r\nsample\r\n__DECKLAB_SERIAL_RC_"+rc[1]+"__:0\r\n\r\n__SD_E_"+frame[1]+"__\r\n# ")
				if got := port.waitJob(t, ids[i]); got["state"] != "completed" {
					t.Fatal("serial receipt", i, got)
				}
			}
		})
	}
}
