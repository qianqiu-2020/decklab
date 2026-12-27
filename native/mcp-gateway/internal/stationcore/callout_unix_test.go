//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/stationuart"
	"decklab/mcp-gateway/internal/stationusb"
)

func TestMacCalloutInstances(t *testing.T) {
	const dev, slot = "/dev/cu.usbserial-A", "1-2.3"
	tree := &stationusb.MacTree{
		SerialPorts: map[string]string{dev: slot, "/dev/tty.usbserial-A": slot, "/dev/cu.usbserial-B": slot, "/dev/cu.debug-console": slot},
		CalloutIDs:  map[string]uint64{dev: 180, "/dev/tty.usbserial-A": 181, "/dev/cu.debug-console": 182},
		Instances:   map[string]stationusb.Instance{slot: {Node: 171, Address: 7}},
	}
	got := macCallouts(tree)
	if got[dev] != "180:171:7" || len(got) != 1 {
		t.Fatal(got)
	}
	delete(tree.Instances, slot)
	if len(macCallouts(tree)) != 0 {
		t.Fatal("accepted an unbound client")
	}
}

func TestMacControllerObservation(t *testing.T) {
	const dev = "/dev/cu.usbmodem-example"
	tree, err := stationusb.MacTopology(strings.NewReader(`<plist><array><dict>
		<key>locationID</key><integer>0</integer><key>IORegistryEntryChildren</key><array>
		<dict><key>locationID</key><integer>0</integer>
		<key>PortNum</key><integer>1</integer>
		<key>idVendor</key><integer>12346</integer>
		<key>idProduct</key><integer>4097</integer>
		<key>USB Serial Number</key><string>Fixture</string>
		<key>IORegistryEntryID</key><integer>171</integer>
		<key>USB Address</key><integer>7</integer>
		<key>IORegistryEntryChildren</key><array><dict>
		<key>IOCalloutDevice</key><string>` + dev + `</string>
		<key>IORegistryEntryID</key><integer>180</integer>
		</dict></array></dict></array></dict></array></plist>`))
	if err != nil {
		t.Fatal(err)
	}
	got := macObservations(tree)
	key := fingerprint("303a:1001:fixture")
	if len(got) != 1 || got[dev] != (observedCallout{instance: fixtureCallout, usbPath: "1-1", controllerID: key, controller: true}) {
		t.Fatal("controller number and callout did not follow the same USB device")
	}
}

func TestMacBridgeCallouts(t *testing.T) {
	// A multi-channel adapter has one path but distinct interfaces and
	// client registrations. Neither ordering nor the BSD suffix is proof.
	client := func(suffix, number, id string) string {
		return `<dict><key>bInterfaceClass</key><integer>255</integer>
			<key>bInterfaceNumber</key><integer>` + number + `</integer>
			<key>IORegistryEntryChildren</key><array><dict>
			<key>IOCalloutDevice</key><string>/dev/cu.usbserial-` + suffix + `</string>
			<key>IORegistryEntryID</key><integer>` + id + `</integer>
			</dict></array></dict>`
	}
	tree, err := stationusb.MacTopology(strings.NewReader(`<plist><array><dict>
		<key>locationID</key><integer>0</integer><key>IORegistryEntryChildren</key><array>
		<dict><key>locationID</key><integer>0</integer>
		<key>PortNum</key><integer>1</integer>
		<key>idVendor</key><integer>1027</integer><key>idProduct</key><integer>24592</integer>
		<key>IORegistryEntryID</key><integer>171</integer>
		<key>USB Address</key><integer>7</integer>
		<key>IORegistryEntryChildren</key><array>` + client("A", "1", "181") + client("B", "0", "180") +
		`</array></dict></array></dict></array></plist>`))
	if err != nil {
		t.Fatal(err)
	}
	const a, b = "/dev/cu.usbserial-A", "/dev/cu.usbserial-B"
	got := macObservations(tree)
	if len(got) != 2 || tree.SerialPorts[a] != "1-1" || tree.SerialPorts[b] != "1-1" ||
		got[a] != (observedCallout{instance: "181:171:7", usbPath: "1-1", usbInterface: "1"}) ||
		got[b] != (observedCallout{instance: fixtureCallout, usbPath: "1-1", usbInterface: "0"}) {
		t.Fatal("mixed callout interfaces", got)
	}
}

func TestMacRapidReconnect(t *testing.T) {
	for _, kind := range []string{"quick", "replaced-during-check", "same-interface", "other-interface", "other-port", "late", "switched", "controller", "controller-no-serial", "switched-controller"} {
		t.Run(kind, func(t *testing.T) {
			opts, p, s := calloutFixture(t)
			a := s.ports[p.port.Key]
			switched := kind == "switched" || kind == "switched-controller"
			if switched {
				if _, err := s.prepareSwitch(request{ctx: t.Context(), actor: "web", owner: true, data: object{
					"key": a.key(), "connection_id": a.id, "serial": a.serial(), "client_id": "mine",
				}}); err != nil {
					t.Fatal(err)
				}
				a = s.ports[p.port.Key]
			}
			a.halt()
			<-a.done
			if err := os.Remove(filepath.Join(opts.Directory, p.port.Key)); err != nil {
				t.Fatal(err)
			}
			other := virtualPort(t, opts.Directory, p.port.Key)
			evidence := observedCallout{instance: "181:172:9"}
			switch kind {
			case "same-interface":
				evidence.usbPath, evidence.usbInterface = "1-1", "0"
			case "other-port":
				evidence.usbPath, evidence.usbInterface = "1-2", "0"
			case "other-interface":
				evidence.usbInterface = "1"
			}
			if kind == "controller" || kind == "switched-controller" {
				evidence.controller, evidence.controllerID = true, stationuart.ControllerIdentity("Fixture")
			} else if kind == "controller-no-serial" {
				evidence.controller = true
			}
			reads := 0
			s.callouts = func(context.Context, []stationuart.Port) map[string]observedCallout {
				reads++
				if kind == "replaced-during-check" && reads > 1 {
					evidence.instance = "182:173:10"
				}
				return map[string]observedCallout{other.port.Device: evidence}
			}
			a.readFailedAt = time.Now().Add(-250 * time.Millisecond)
			if kind == "late" {
				a.readFailedAt = time.Now().Add(-briefInterruption - time.Millisecond)
			}
			err := s.Scan(t.Context())
			if kind == "replaced-during-check" {
				if err == nil || reads < 2 || s.ports[p.port.Key] != nil || s.detached[p.port.Key].confirmed != nil {
					t.Fatal("replacement during inspection inherited the original board")
				}
				if err := s.Scan(t.Context()); err != nil {
					t.Fatal(err)
				}
				if current := s.ports[p.port.Key]; current != nil && current.serial() != "" {
					t.Fatal("used first observation twice")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			b := s.ports[p.port.Key]
			if b == nil || b.id == a.id || b.callout == a.callout {
				t.Fatal("did not replace the old reader")
			}
			if kind == "quick" || kind == "same-interface" {
				if b.serial() != "BOARD-1" || b.brief.elapsedMS < 250 || b.brief.elapsedMS > 2000 {
					t.Fatal("brief reconnect lost known board")
				}
			} else if b.serial() != "" {
				t.Fatal("unexpected board restoration")
			}
			if (b.controller != nil) != (evidence.controller && !switched) {
				t.Fatal("wrong controller classification or explicit switch lost")
			}
			if b.controller != nil {
				if b.controllerReady() || b.controller.identity != evidence.controllerID || b.brief.elapsedMS != 0 {
					t.Fatal("controller inherited a board or was trusted without a help response")
				}
				other.feed(t, help)
				awaitBytes(t, b, help)
				if !b.controllerReady() {
					t.Fatal("controller help was ignored")
				}
				return
			}
			other.feed(t, "new reader\r\n")
			awaitBytes(t, b, "new reader\r\n")
		})
	}
}

const fixtureCallout = "180:171:7"

func openCalloutStation(t *testing.T, opts Options, p testPort, instance string) *Station {
	t.Helper()
	s := newTestStation(t, opts)
	s.callouts = func(ctx context.Context, ports []stationuart.Port) map[string]observedCallout {
		if len(ports) != 1 || ports[0] != p.port {
			t.Fatalf("unexpected port inventory: %v", ports)
		}
		return map[string]observedCallout{p.port.Device: {instance: instance, usbPath: "1-1", usbInterface: "0"}}
	}
	return s
}

func prepareCallout(t *testing.T) (Options, testPort) {
	t.Helper()
	opts := Options{Base: t.TempDir(), Directory: t.TempDir(), Checkpoint: filepath.Join(t.TempDir(), "observed")}
	p := virtualPort(t, opts.Directory, "serial-A")
	records := prepareStation(t, opts, p)
	records[0].Callout = fixtureCallout
	if err := saveHandoff(filepath.Join(opts.Base, "collector-handoff.json"), records); err != nil {
		t.Fatal(err)
	}
	return opts, p
}

func calloutFixture(t *testing.T) (Options, testPort, *Station) {
	t.Helper()
	opts, p := prepareCallout(t)
	s := openCalloutStation(t, opts, p, fixtureCallout)
	if err := s.Scan(t.Context()); err != nil {
		t.Fatal(err)
	}
	if a := s.ports[p.port.Key]; a == nil || a.serial() != "BOARD-1" {
		t.Fatal("failed to restore saved registration")
	}
	return opts, p, s
}

func TestMacCollectorAbruptExit(t *testing.T) {
	type fixture struct {
		Base, Directory, Checkpoint string
		Port                        stationuart.Port
	}
	const childExit = 22
	if os.Getenv("DECKLAB_TEST_PTY_EXIT") == "1" {
		var f fixture
		if err := json.NewDecoder(os.Stdin).Decode(&f); err != nil {
			t.Fatal(err)
		}
		opts := Options{Base: f.Base, Directory: f.Directory, Checkpoint: f.Checkpoint}
		s := openCalloutStation(t, opts, testPort{port: f.Port}, fixtureCallout)
		if err := s.Scan(t.Context()); err != nil {
			t.Fatal(err)
		}
		if a := s.ports[f.Port.Key]; a == nil || a.serial() != "BOARD-1" {
			t.Fatal("initial reader missing")
		}
		os.Exit(childExit) // do not run Close, handoff, cleanup or SQLite shutdown
	}
	opts, p := prepareCallout(t)
	data, err := json.Marshal(fixture{opts.Base, opts.Directory, opts.Checkpoint, p.port})
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), exe, "-test.run=^TestMacCollectorAbruptExit$")
	cmd.Env = append(os.Environ(), "DECKLAB_TEST_PTY_EXIT=1")
	cmd.Stdin = bytes.NewReader(data)
	out, err := cmd.CombinedOutput()
	var exited *exec.ExitError
	if !errors.As(err, &exited) || exited.ExitCode() != childExit {
		t.Fatalf("reader failed: %v %s", err, out)
	}
	s := openCalloutStation(t, opts, p, fixtureCallout)
	if s.prior.path != opts.Checkpoint {
		t.Fatal("expected only a fresh crash observation")
	}
	if err := s.Scan(t.Context()); err != nil {
		t.Fatal(err)
	}
	a := s.ports[p.port.Key]
	if a == nil || a.serial() != "BOARD-1" {
		t.Fatal("lost reader after collector exit")
	}
	p.feed(t, "new process\r\n")
	awaitBytes(t, a, "new process\r\n")
}

func TestMacCollectorRestart(t *testing.T) {
	for _, kind := range []string{"normal", "crash", "new-client", "new-adapter", "missing", "replaced-at-open", "switched"} {
		t.Run(kind, func(t *testing.T) {
			opts, p, s := calloutFixture(t)
			a := s.ports[p.port.Key]
			p.feed(t, "last screen\r\n")
			awaitBytes(t, a, "last screen\r\n")
			before, err := os.Stat(opts.Checkpoint)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Scan(t.Context()); err != nil {
				t.Fatal(err)
			}
			after, err := os.Stat(opts.Checkpoint)
			if err != nil || !os.SameFile(before, after) {
				t.Fatal("rewrote unchanged disk observation", err)
			}
			var r restartRecord
			raw, err := stationowner.ReadPrivate(opts.Checkpoint, 4096)
			if err != nil || json.Unmarshal(raw, &r) != nil || len(r.Connections) != 1 {
				t.Fatal("missing private observation", err)
			}
			c := r.Connections[0]
			if c.Callout != fixtureCallout || c.Previous != a.id || c.Screen != nil || c.Banner != nil || c.Geometry != nil {
				t.Fatal("unexpected crash observation")
			}
			if kind == "switched" {
				_, err := s.prepareSwitch(request{ctx: t.Context(), actor: "web", owner: true, data: object{"key": a.key(), "connection_id": a.id, "serial": a.serial(), "client_id": "mine"}})
				if err != nil {
					t.Fatal(err)
				}
			}
			if err := s.close(kind == "normal" || kind == "new-client"); err != nil {
				t.Fatal(err)
			}
			id := fixtureCallout
			switch kind {
			case "new-client":
				id = "181:171:7"
			case "new-adapter":
				id = "180:172:7"
			case "missing":
				id = ""
			}
			next := openCalloutStation(t, opts, p, id)
			if kind == "replaced-at-open" {
				read := next.callouts
				next.callouts = func(ctx context.Context, ports []stationuart.Port) map[string]observedCallout {
					next.callouts = func(context.Context, []stationuart.Port) map[string]observedCallout { return nil }
					return read(ctx, ports)
				}
				if err := next.Scan(t.Context()); err == nil || len(next.ports) != 0 {
					t.Fatal("accepted replacement during open")
				}
			}
			if err := next.Scan(t.Context()); err != nil {
				t.Fatal(err)
			}
			b := next.ports[p.port.Key]
			if b == nil || b.id == a.id {
				t.Fatal("expected an independent reader")
			}
			want := ""
			if kind == "normal" || kind == "crash" {
				want = "BOARD-1"
			}
			if b.serial() != want {
				t.Fatalf("restored %q, want %q", b.serial(), want)
			}
			p.feed(t, "restarted\r\n")
			awaitBytes(t, b, "restarted\r\n")
		})
	}
}

func TestMacCustomSlotArrival(t *testing.T) {
	dir := t.TempDir()
	p := virtualPort(t, dir, "slot")
	start := time.Now()
	d := detachedPort{lost: start}
	seen := start.Add(1990 * time.Millisecond)
	d.arrival = macArrival(dir, p.port, observedCallout{}, seen)
	now := seen.Add(120 * time.Millisecond)
	if gap := d.briefReconnect(now).elapsedMS; gap != 1990 {
		t.Fatalf("first observation lost: %d", gap)
	}
	path := filepath.Join(dir, p.port.Key)
	link := path + ".new"
	if err := os.Symlink(p.port.Device, link); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(link, path); err != nil {
		t.Fatal(err)
	}
	if d.briefReconnect(now).elapsedMS != 0 {
		t.Fatal("a second attachment borrowed the first arrival time")
	}
	p.port.Device = "/dev/cu.fixture"
	if !macArrival(dir, p.port, observedCallout{}, seen).at.IsZero() {
		t.Fatal("a link cannot replace a hardware registration")
	}
}
