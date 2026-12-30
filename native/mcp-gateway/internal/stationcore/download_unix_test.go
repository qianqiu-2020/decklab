//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/stationusb"
)

func TestDownloadConsoleHandoff(t *testing.T) {
	f := apiStation(t, false)
	control, _ := f.resetFixture(t, "serial")
	args := object{"serial": "BOARD-1", "connection_id": f.a.id, "client_id": "other-tab"}
	owner := child(f.call(t, "input-claim", args, 200), "input_owner")
	if text(owner, "id") == "" {
		t.Fatal("expected serial owner")
	}
	const console = "input-owner?serial=BOARD-1&scope=serial"
	if child(f.call(t, console, nil, 200), "input_owner")["id"] != owner["id"] {
		t.Fatal("missing console owner")
	}
	prepare := object{"serial": "BOARD-1", "connection_id": f.a.id, "client_id": "flashing-tab",
		"request_id": randomID(), "kind": "hardware-enter-download", "resolve_flash_target": true}
	blocked := func() {
		t.Helper()
		result := f.call(t, "task-start", prepare, 423)
		if result["error"] != "board input is owned by another client" || result["task"] != nil {
			t.Fatalf("browser cannot identify the console conflict: %v", result["error"])
		}
		control.expect(t, "")
	}
	blocked()
	claim := object{"serial": "BOARD-1", "connection_id": f.a.id, "client_id": "flashing-tab",
		"takeover": true, "expected_owner": randomID()}
	f.call(t, "input-claim", claim, 409)
	blocked()
	claim["expected_owner"] = owner["id"]
	next := child(f.call(t, "input-claim", claim, 200), "input_owner")
	if next["client_id"] != "flashing-tab" || next["id"] == owner["id"] {
		t.Fatal("explicit takeover did not change controller")
	}
	control.expect(t, "")
}

func TestDownloadSerialScopeDoesNotClaimBoardLease(t *testing.T) {
	f := apiStation(t, false)
	args := object{"serial": "BOARD-1", "connection_id": f.a.id, "scope": "board", "client_id": "another-tab"}
	claim := f.call(t, "input-claim", args, 200)
	const path = "input-owner?serial=BOARD-1"
	if f.call(t, path, nil, 200)["input_owner"] == nil {
		t.Fatal("board lease was not visible")
	}
	if f.call(t, path+"&scope=serial", nil, 200)["input_owner"] != nil {
		t.Fatal("board lease presented as a transferable serial input owner")
	}
	args["execution_lease"] = claim["execution_lease"]
	f.call(t, "input-release", args, 200)
}

func TestBoardReleaseReadinessIsScopedToLeaseOwner(t *testing.T) {
	f := apiStation(t, false)
	args := object{"serial": "BOARD-1", "connection_id": f.a.id, "scope": "board", "client_id": "tab-a"}
	const path = "input-owner?serial=BOARD-1&scope=board"
	const original = path + "&client_id=tab-a&check_release=1"
	if f.call(t, original, nil, 200)["released_lease"] != nil {
		t.Fatal("missing owner mistaken for a confirmed release")
	}
	claim := f.call(t, "input-claim", args, 200)
	for query, want := range map[string]any{
		"&client_id=tab-a":                 nil,
		"&client_id=tab-a&check_release=1": true,
		"&client_id=tab-b&check_release=1": false,
	} {
		result := f.call(t, path+query, nil, 200)
		owner := child(result, "input_owner")
		if owner["release_ready"] != want || owner["token"] != nil || result["execution_lease"] != nil || result["released_lease"] != nil {
			t.Fatalf("unexpected public owner state for %q", query)
		}
	}
	args["execution_lease"] = claim["execution_lease"]
	f.call(t, "input-release", args, 200)
	result := f.call(t, original, nil, 200)
	released, proof := child(result, "released_lease"), child(claim, "execution_lease")
	if result["input_owner"] != nil || result["execution_lease"] != nil || len(released) != 3 ||
		released["serial"] != args["serial"] || released["id"] != proof["id"] || released["generation"] != proof["generation"] {
		t.Fatal("missing or overbroad release confirmation")
	}
	for _, query := range []string{path + "&client_id=tab-a", path + "&client_id=tab-b&check_release=1",
		"input-owner?serial=BOARD-1&scope=serial&client_id=tab-a&check_release=1"} {
		if f.call(t, query, nil, 200)["released_lease"] != nil {
			t.Fatalf("disclosed a release outside the original board client: %q", query)
		}
	}
}

func TestDownloadCompanionCheckNeedsOriginalDisconnect(t *testing.T) {
	f := apiStation(t, false)
	const port = "1-2.3"
	gen := stationusb.Instance{Node: 17, Address: 2}
	f.s.config.ADB = &stationadb.Client{Generation: func(string) stationusb.Instance { return gen }}
	// macOS rechecks the IORegistry snapshot instead of the ADB client.
	// Keep the same port occupied while its device generation changes.
	f.s.readUSB = func(context.Context) (*usbSnapshot, error) {
		return macSnapshot(&stationusb.MacTree{
			Nodes:     map[string]object{port: {}},
			Instances: map[string]stationusb.Instance{port: gen},
		}), nil
	}
	d := controlledDownload{ports: [][]int{{1, 2, 3}}, uartHint: "4.5.3",
		adb: &stationadb.Device{Port: port, Generation: gen}}
	j := &job{s: f.s, target: view{a: f.a}, ctx: t.Context()}
	check := func(expired, seen, uart bool, hint string) {
		t.Helper()
		q := d.candidateQuery(j, expired, seen)
		if q.AllowUART != uart || q.UARTEndpoint != hint {
			t.Fatalf("unexpected candidate scope: %+v", q)
		}
	}
	check(false, true, false, "")
	gen.Node++
	check(false, false, false, "")
	check(false, true, false, "4.5.3")
	check(true, true, true, "")
	j.admission.DownloadUSBOnly = true
	check(false, true, false, "")
	check(true, true, false, "")
}

func TestHardwareDownloadCapability(t *testing.T) {
	f := apiStation(t, false)
	path := "hardware?serial=BOARD-1&connection_id=" + f.a.id
	control, _ := f.resetFixture(t, "serial")
	if f.call(t, path, nil, 200)["controlled_download_supported"] == true {
		t.Fatal("offered USB verification without a flash executor")
	}
	f.s.config.Flash = func(context.Context, string, object, stationflash.EventSink) (object, error) {
		t.Error("reading board controls must not probe USB")
		return nil, nil
	}
	if f.call(t, path, nil, 200)["controlled_download_supported"] != true {
		t.Fatal("missing USB verification on the live board's download action")
	}
	f.resetFixture(t, "network") // This controller only exposes reset.
	if f.call(t, path, nil, 200)["controlled_download_supported"] == true {
		t.Fatal("offered USB verification without a download action")
	}
	control.expect(t, "")
}

func TestDownloadControllerConflict(t *testing.T) {
	for _, variant := range []string{"serial", "swap", "duplicate"} {
		t.Run(variant, func(t *testing.T) {
			f := apiStation(t, false)
			control, _ := f.resetFixture(t, variant)
			f.s.config.Flash = func(context.Context, string, object, stationflash.EventSink) (object, error) {
				t.Error("an availability check must not probe USB")
				return nil, nil
			}
			for _, path := range []string{"hardware", "flash-capabilities"} {
				data := f.call(t, path+"?serial=BOARD-1&connection_id="+f.a.id, nil, 200)
				if got := data["controlled_download_supported"]; got != (variant == "serial") {
					t.Errorf("%s: controlled download = %v", path, got)
				}
			}
			control.expect(t, "")
			f.expect(t, "")
		})
	}
}

func TestResolvedBoardDownload(t *testing.T) {
	for _, scenario := range []string{"echo", "bootrom-echo", "wrong", "swapped", "adb", "moved", "retry-enumeration", "duplicate", "usb-only", "unverified", "ram-reader", "ram-wrong", "driver", "driver-wrong"} {
		t.Run(scenario, func(t *testing.T) {
			f := apiStation(t, false)
			serialDriver := scenario == "driver" || scenario == "driver-wrong"
			var control *apiFixture
			var port testPort
			if serialDriver {
				port, _ = f.installSerialFixture(t, "board")
			} else {
				control, _ = f.resetFixture(t, "serial")
			}
			const board = "BOARD-1"
			args := object{"serial": board, "client_id": "tab-one", "request_id": randomID()}
			endpoint := "task-start"
			ram := scenario == "ram-reader" || scenario == "ram-wrong"
			only := scenario == "usb-only" || scenario == "unverified" || ram
			var issued, changed atomic.Bool
			var probes atomic.Int32
			c := (&simulatedCommand{}).client()
			if scenario != "adb" && scenario != "moved" {
				c.Listing = func(context.Context) (string, error) { return "", nil }
			} else {
				c.Listing = func(context.Context) (string, error) { return "board device usb:1-2.3 transport_id:7\n", nil }
				c.Generation = func(string) stationusb.Instance {
					id := stationusb.Instance{Node: 17, Address: 2}
					if changed.Load() {
						id.Node++
					}
					return id
				}
			}
			f.s.config.ADB = (*stationadb.Client)(c)
			if scenario == "bootrom-echo" {
				f.s.config.FlashFlags = func(context.Context) map[string]bool {
					return map[string]bool{"custom_fastboot_sequence": true, "eeprom_identity": true}
				}
			}
			f.s.config.Flash = func(ctx context.Context, op string, q object, _ stationflash.EventSink) (object, error) {
				if op != "discover" {
					t.Errorf("unexpected %s", op)
				}
				if !issued.Load() {
					if scenario == "moved" {
						changed.Store(true)
					}
					if scenario == "usb-only" {
						if q["probe"] == true {
							return singleUSB(testUSB(23, board)), nil
						}
						return singleUSB(testUSB(23, "")), nil
					}
					return object{"devices": []any{}}, nil
				}
				address := 42
				if scenario == "bootrom-echo" {
					device := bootUSB("k3")
					if q["probe"] == true {
						probes.Add(1)
						f.v.feed(t, "decklab-link-"+text(q, "link_token")+"\n")
						device["link_sent"] = true
					}
					return singleUSB(device), nil
				}
				if scenario == "swapped" && probes.Load() > 0 || scenario == "retry-enumeration" && probes.Load() > 0 {
					address = 43
				}
				if q["probe"] == false {
					if scenario == "duplicate" {
						extra := testUSB(44, "")
						child(extra, "device")["port_path"] = []int{2, 3}
						return object{"devices": []any{testUSB(42, ""), extra}}, nil
					}
					return singleUSB(testUSB(address, "")), nil
				}
				if probes.Add(1) == 1 && scenario == "retry-enumeration" {
					return object{"devices": []any{}}, nil
				}
				if scenario == "wrong" || scenario == "driver-wrong" {
					return singleUSB(testUSB(address, "OTHER-BOARD")), nil
				}
				device := testUSB(address, board)
				if !only && scenario != "adb" {
					f.v.feed(t, "decklab-link-"+text(q, "link_token")+"\n")
					device["link_sent"] = true
				}
				return singleUSB(device), nil
			}
			var sim *usbReaderFixture
			if ram {
				sim = &usbReaderFixture{family: "k3"}
				if scenario == "ram-wrong" {
					sim.scenario = "wrong"
				}
				sim.initial.Store(true)
				f.s.config.Loaders = loaderFixture(t)
				f.s.config.FlashFlags = fakeIdentityFlags
				f.s.config.Flash = sim.executor(t)
			}
			if only {
				endpoint = "usb-download-resolve"
				if mode := f.call(t, endpoint, args, 200)["mode"]; mode != "console" {
					t.Fatal(mode)
				}
				if scenario == "usb-only" || ram {
					target := f.discoverOne(t)
					f.call(t, "flash-target", usbParams(target), 200)
				}
				if e := os.Remove(filepath.Join(f.s.config.Directory, f.v.port.Key)); e != nil {
					t.Fatal(e)
				}
				if e := f.s.Scan(t.Context()); e != nil {
					t.Fatal(e)
				}
				if scenario == "unverified" {
					if code := f.call(t, endpoint, args, 409)["code"]; code != "usb-download-no-known-port" {
						t.Fatalf("wrong rejection: %v", code)
					}
					control.expect(t, "")
					return
				}
			} else {
				args["connection_id"], args["kind"], args["resolve_flash_target"] = f.a.id, "hardware-enter-download", true
				if serialDriver {
					info := f.call(t, "hardware?serial="+board+"&connection_id="+f.a.id, nil, 200)
					if info["controlled_download_supported"] != true || child(info, "providers")["enter-download"] != serialProvider {
						t.Fatal("missing driver download action", info)
					}
					args["wiring_revision"] = text(info["serial_drivers"].([]any)[0].(object), "revision")
				}
				if scenario == "bootrom-echo" {
					info := f.call(t, "hardware?serial="+board+"&connection_id="+f.a.id, nil, 200)
					args["wiring_revision"] = text(child(info, "wiring"), "revision")
					args["resolve_flash_target"] = info["controlled_download_supported"] == true
				}
			}
			job := child(f.call(t, endpoint, args, 202), "task")
			id := text(job, "id")
			if id == "" {
				t.Fatal("missing task")
			}
			if serialDriver {
				driverWire(t, port, "BOOT 3\r\n")
				issued.Store(true)
				port.feed(t, "OK BOOT 3\r\n")
			} else if scenario != "moved" {
				if got := control.readWire(t, id, "status\n"); got != "status\n" {
					t.Fatal(got)
				}
				control.v.feed(t, "b0=0 b1=0 b2=0 b3=0\r\n")
				if got := control.readWire(t, id, "fastboot 0\n"); got != "fastboot 0\n" {
					t.Fatal(got)
				}
				if ram {
					sim.initial.Store(false)
				}
				issued.Store(true)
				control.v.feed(t, "ok: fastboot 0\r\n")
			}
			receipt := f.waitJob(t, id)
			ok := scenario == "echo" || scenario == "bootrom-echo" || scenario == "driver" || scenario == "adb" || scenario == "retry-enumeration" || only && scenario != "ram-wrong"
			target := child(receipt, "result", "flash_target")
			if scenario == "driver" {
				result, route := child(receipt, "result"), child(receipt, "result", "control")
				if result["ok"] != true || result["action"] != "enter-download" || route["driver_action"] != "enter-download" ||
					route["provider"] != serialProvider || route["observation"] != "usb-identity-verified" || route["acknowledged"] != true {
					t.Fatalf("serial download receipt incomplete: %v", receipt)
				}
			}
			if ok {
				if receipt["state"] != "completed" || receipt["outcome"] != "observed" || target["serial"] != board ||
					text(target, "target_id") == "" || text(target, "target_generation") == "" || child(receipt, "result", "serial_evidence")["verified"] != (scenario != "bootrom-echo") {
					t.Fatalf("missing target: %v outcome %v, %v, %v", receipt["state"], receipt["outcome"], receipt["error"], receipt["result"])
				}
			} else if receipt["state"] != "failed" || target != nil {
				t.Fatalf("unexpected completion %v", receipt)
			}
			if scenario == "moved" && receipt["outcome"] != "not-issued" {
				t.Fatal("stale adb sent command")
			}
			if scenario == "bootrom-echo" {
				// The workspace opens after the power dialog has closed. Its
				// inventory round trip must preserve this exact BootROM attachment.
				reopened := f.discoverOne(t)
				if reopened["target_id"] != target["target_id"] || reopened["target_generation"] != target["target_generation"] ||
					reopened["serial"] != board || reopened["mode"] != "bootrom" || reopened["supported"] != true {
					t.Fatalf("lost verified BootROM on reopening: %+v", reopened)
				}
				path := "flash-capabilities?serial=" + board + "&target_id=" + text(target, "target_id") + "&target_generation=" + text(target, "target_generation")
				caps := f.call(t, path, nil, 200)
				if caps["mode"] != "bootrom" || caps["board_serial"] != board || caps["custom_fastboot_sequence"] != true || caps["supported"] != true {
					t.Fatalf("BootROM unattached after UART confirmation: %+v", caps)
				}
			}
			n := int32(1)
			switch scenario {
			case "ram-reader", "ram-wrong":
				n = 0
				if sim.reads.Load() != 1 || sim.loads.Load() != 1 {
					t.Fatalf("child loads %d reads %d, outcome %v", sim.loads.Load(), sim.reads.Load(), receipt["error"])
				}
			case "moved", "duplicate":
				n = 0
			case "retry-enumeration":
				n = 2
			}
			if probes.Load() != n {
				t.Errorf("probes %d != %d", probes.Load(), n)
			}
			if replay := child(f.call(t, endpoint, args, 202), "task"); replay["id"] != id {
				t.Fatal("duplicate dispatch")
			}
			if !serialDriver {
				control.expect(t, "")
			}
		})
	}
}
