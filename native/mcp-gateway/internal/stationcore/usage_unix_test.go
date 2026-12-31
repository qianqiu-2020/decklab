//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationapi"
	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationusb"
)

func TestUsageHistory(t *testing.T) {
	f := apiStation(t, false)
	s := f.s
	ctx := t.Context()
	v := view{f.a, f.a.board}
	sn := v.serial()
	live := map[string]view{sn: v}
	now := float64(time.Now().Unix()) - 1
	s.restoreUsage(ctx, live)
	for i, age := range []int{8 * usageDay, 6 * usageDay, 2 * usageDay, usageDay / 2, 300, 0, 0} {
		cpu := float64(i)
		s.recordUsage(ctx, sn, usageSample{At: now - float64(age), CPU: &cpu})
	}
	s.restoreUsage(ctx, nil)
	s.restoreUsage(ctx, live)
	recent := s.usageSnapshot(v, false)
	if recent["cpu"] != float64(6) || len(recent["trend"].([][]any)) != 2 || len(s.usageSnapshot(v, true)) != 0 {
		t.Fatal(recent)
	}
	base := "board-usage-history?key=" + url.QueryEscape(v.key())
	for window, n := range map[string]int{"hour": 2, "day": 3, "week": 5} {
		result := f.call(t, base+"&range="+window, nil, 200)
		if len(child(result, "usage")["trend"].([]any)) != n {
			t.Fatal(window, result)
		}
	}
	past := f.call(t, fmt.Sprintf("%s&range=week&end=%.0f", base, now-usageDay), nil, 200)
	if past["start"] != now-8*usageDay || len(child(past, "usage")["trend"].([]any)) != 2 {
		t.Fatal(past)
	}
	for suffix, status := range map[string]int{"&serial=OTHER": 404, "&range=invalid": 400, "&end=nan": 400, "&end=inf": 400, "&end=0": 400} {
		f.call(t, base+suffix, nil, status)
	}
	if status, _, _ := s.handle(request{ctx: ctx, path: "board-usage-history", connection: v.connection()}); status != 403 {
		t.Fatal(status)
	}
	api, attachment := f.adapter("web")
	result, e := api.Usage(ctx, attachment, stationapi.Object{"window": "week", "limit": json.Number("2"), "offset": json.Number("1")})
	if e != nil || result["total"] != 5 || result["next_offset"] != 3 || len(result["samples"].([]any)) != 2 {
		t.Fatal(result, e)
	}
	cutoff := now - usageWeek
	if _, e := s.registry.Usage(ctx, stationtask.UsageRequest{Action: "prune", Cutoff: &cutoff}); e != nil {
		t.Fatal(e)
	}
	if samples, e := s.usageList(ctx, sn, 0, now, 64); e != nil || len(samples) != 5 {
		t.Fatal(samples, e)
	}
	// History belongs to the board after its UART has gone away.
	if e := os.Remove(filepath.Join(s.config.Directory, f.a.port.Key)); e != nil {
		t.Fatal(e)
	}
	if e := s.Scan(ctx); e != nil {
		t.Fatal(e)
	}
	if archived := f.call(t, base, nil, 200); child(archived, "usage")["cpu"] != float64(6) {
		t.Fatal(archived)
	}
	s.registry.Fence()
	if failure := f.call(t, base, nil, 503); failure["code"] != "board-usage-unavailable" {
		t.Fatal(failure)
	}
}

func TestUsageBoardBatch(t *testing.T) {
	const n = 20
	opts := Options{Base: t.TempDir(), Directory: t.TempDir()}
	var ports []testPort
	devices := map[string]stationusb.Instance{}
	gen := stationusb.Instance{Node: 1, Address: 7, Vendor: 2, Product: 3}
	var listing strings.Builder
	for i := 1; i <= n; i++ {
		ports = append(ports, virtualPort(t, opts.Directory, fmt.Sprintf("demo-%d", i)))
		devices[fmt.Sprintf("1-%d", i)] = gen
		fmt.Fprintf(&listing, "demo%d device usb:1-%d transport_id:%d\n", i, i, i)
	}
	prepareStation(t, opts, ports...)
	calls, probes := 0, 0
	opts.ADB = &stationadb.Client{
		Generation: func(string) stationusb.Instance { return gen },
		Listing:    func(context.Context) (string, error) { calls++; return listing.String(), nil },
		Identify: func(context.Context, string) (stationadb.Device, error) {
			t.Error("unexpected second identity probe")
			return stationadb.Device{}, stationadb.ErrUnknown
		},
		Usage: func(_ context.Context, id string, serials []string) (stationadb.Device, string, error) {
			probes++
			if len(serials) != n {
				t.Error("wrong serial count")
			}
			d := stationadb.Device{Serial: "BOARD-" + id, BootID: sampleBoot}
			return d, "mem=100 " + id + "\nlan=eth0 0x1003 1 " + id + "\nlan_count=1\n", nil
		},
	}
	s := newTestStation(t, opts)
	ctx := t.Context()
	if e := s.Scan(ctx); e != nil {
		t.Fatal(e)
	}
	rows, _ := s.views()
	live := map[string]view{}
	for _, v := range rows {
		if v.live() {
			live[v.serial()] = v
		}
	}
	if len(live) != n {
		t.Fatal(len(live))
	}
	s.restoreUsage(ctx, live)
	s.collectUsage(ctx, rows, live, devices, nil)
	for range 3 {
		s.discoverADB(ctx, rows, devices)
		for i := 1; i <= n; i++ {
			v := live[fmt.Sprintf("BOARD-%d", i)]
			row := s.snapshot(v, false)
			s.applyUSB(v, row, usbPresence{})
			s.describeRuntime(v, row, usbPresence{})
			o, ok := row["runtime_observation"].(*runtimeObservation)
			if !ok || len(o.Ethernet) != 1 || o.Ethernet[0].Speed != i {
				t.Fatal("wrong board or port", i, o)
			}
			sample := s.usageSnapshot(v, false)
			if sample["source"] != "adb" || sample["memory"].(*usageCapacity).Percent != float64(100-i) {
				t.Fatal(i, sample)
			}
		}
	}
	if calls != 1 || probes != n {
		t.Fatal(calls, probes)
	}
	// A known reserved USB link stays out of the sample. Other boards
	// still share one discovery and the caller's snapshot stays intact.
	s.links = &linkManager{}
	f := &apiFixture{s: s, a: live["BOARD-1"].a}
	defer f.holdTestLink(t, f.a, "adb")()
	s.config.ADB.Usage = func(_ context.Context, id string, serials []string) (stationadb.Device, string, error) {
		probes++
		if id == "1" || len(serials) != n-1 || slices.Contains(serials, "BOARD-1") {
			t.Error("reserved device sampled", id, serials)
		}
		return stationadb.Device{Serial: "BOARD-" + id, BootID: sampleBoot}, "mem=100 30\n", nil
	}
	s.collectUsage(ctx, rows, live, devices, nil)
	if calls != 2 || probes != n*2-1 || len(devices) != n {
		t.Fatal("expected all unrelated samples", calls, probes, len(devices))
	}
}

func TestUsageSerialPacesIdleFrame(t *testing.T) {
	f := apiStation(t, false)
	head := f.a.stream.cursor()
	denied := fmt.Errorf("lease changed")
	var calls int
	c := console{ctx: t.Context(), a: f.a, idleAt: &head, capture: newWindow(4096), guard: func(context.Context) error {
		calls++
		switch calls {
		case 3:
			// The first burst has reached the shell. Its echo is not a
			// change to the idle prompt observed before the first write.
			f.a.stream.append([]byte("echo"))
		case 5:
			return denied
		}
		return nil
	}}
	frame := strings.Repeat("0123456789", 18) + "\r"
	if err := c.write(frame); err != denied {
		t.Fatalf("expected the third burst to stop at its guard, got %v", err)
	}
	f.expect(t, frame[:64])
	f.expect(t, "")

	// A new idle write must still reject the stale cursor before sending.
	if err := c.write(frame); err == nil {
		t.Fatal("wrote after the idle prompt changed")
	}
	f.expect(t, "")

	// If even transmission alone would exceed the budget, do not leave
	// part of the sample in the interactive shell.
	head = f.a.stream.cursor()
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	c.ctx = ctx
	if err := c.write(strings.Repeat(frame, 12)); err != context.DeadlineExceeded {
		t.Fatalf("expected a short budget to stop the sample, got %v", err)
	}
	f.expect(t, "")
}

func TestUsageYieldsAfterInteractiveInput(t *testing.T) {
	f := apiStation(t, false)
	v := view{f.a, f.a.board}
	f.a.write.Lock()
	f.a.newline = "\r"
	f.a.write.Unlock()
	f.call(t, "session-send", object{"serial": v.serial(), "connection_id": v.connection(), "client_id": "tab", "data": "\r"}, 200)
	f.expect(t, "\r")
	f.v.feed(t, "\r\nroot@fixture:~# ")
	awaitBytes(t, f.a, "\r\nroot@fixture:~# ")
	if !f.a.idleSerial(nil) {
		t.Fatal("expected a complete prompt")
	}
	if f.s.usageSerial(t.Context(), v).sample != nil {
		t.Fatal("recent interactive input was ignored")
	}
	f.expect(t, "")
}

func TestUsagePrivateFallback(t *testing.T) {
	f := apiStation(t, false)
	f.ip()
	s := f.s
	v := view{f.a, f.a.board}
	ctx := t.Context()
	seen := 0
	raw := "serial=BOARD-1\nboot_id=" + sampleBoot + "\nmem=4096 3072\nlan=eth0 0x3 0 -\nlan_count=1\n"
	s.config.OpenSSH = func(ctx context.Context, login stationadb.SSHOptions, public string) (stationadb.Channel, error) {
		seen++
		if login.Address != "192.0.2.12" || public != "ssh-ed25519 synthetic" {
			return nil, stationadb.ErrSSHHost
		}
		return remoteSample{run: func(script string, out io.Writer) error {
			if !strings.Contains(script, sampleBoot) || !strings.Contains(script, v.serial()) || strings.Contains(script, "host_key_") {
				return stationadb.ErrUnknown
			}
			_, e := io.WriteString(out, raw)
			return e
		}}, nil
	}
	if s.usageFallback(ctx, v, usagePin{}).sample != nil || seen != 0 {
		t.Fatal("no confirmed newline")
	}
	f.expect(t, "")
	f.a.write.Lock()
	f.a.newline = "\r"
	f.a.write.Unlock()
	f.v.feed(t, "root@fixture:~# ")
	awaitBytes(t, f.a, "root@fixture:~# ")
	done := make(chan usageReading, 1)
	go func() { done <- s.usageFallback(ctx, v, usagePin{}) }()
	wire := f.readWireTimeout(t, "", "unset __decklab_transfer __decklab_transfer_nl\r", 10*time.Second)
	marker := regexp.MustCompile(`([0-9a-f]{24})__`).FindStringSubmatch(wire)
	if len(marker) != 2 || !strings.Contains(wire, "SD_USAGE_") {
		t.Fatal("private idle command missing")
	}
	facts := raw + "host_key_1=ssh-ed25519 synthetic\n"
	reply := "SD_USAGE_" + strings.ReplaceAll(strings.TrimSpace(facts), "\n", "\r\nSD_USAGE_")
	f.v.feed(t, "\r\n__SD_B_"+marker[1]+"__\r\n"+reply+"\r\n__SD_E_"+marker[1]+"__\r\nroot@fixture:~# ")
	reading := <-done
	if seen != 1 || reading.sample == nil || reading.sample.Source != "ssh" || reading.sample.Memory.Percent != 25 || len(reading.sample.observation.Ethernet) != 1 || reading.sample.observation.Ethernet[0].State != "down" {
		t.Fatal(seen, reading.sample)
	}
	if got := s.usageFallback(ctx, v, reading.pin); got.sample == nil || got.sample.Source != "ssh" || seen != 2 {
		t.Fatal(got.sample, seen)
	}
	release := f.holdTestLink(t, f.a, "ssh")
	if s.usageSSH(ctx, v, reading.pin) != nil || seen != 2 {
		t.Fatal("background sampler used reserved SSH transport")
	}
	release()
	f.expect(t, "")
	for _, invalid := range []string{"serial=OTHER\nboot_id=" + sampleBoot + "\nmem=2 1\n", "serial=BOARD-1\nboot_id=11234567-0123-4567-8901-0123456789ab\nmem=2 1\n"} {
		raw = invalid
		if s.usageSSH(ctx, v, reading.pin) != nil {
			t.Fatal("stale SSH identity accepted")
		}
	}
	// A failed pinned login may use an idle private serial sample.
	go func() { done <- s.usageFallback(ctx, v, reading.pin) }()
	wire = f.readWireTimeout(t, "", "unset __decklab_transfer __decklab_transfer_nl\r", 10*time.Second)
	marker = regexp.MustCompile(`([0-9a-f]{24})__`).FindStringSubmatch(wire)
	if len(marker) != 2 {
		t.Fatal("private fallback frame missing")
	}
	f.v.feed(t, "\r\n__SD_B_"+marker[1]+"__\r\n"+reply+"\r\n__SD_E_"+marker[1]+"__\r\nroot@fixture:~# ")
	if fallback := <-done; fallback.sample == nil || fallback.sample.Source != "serial" || len(fallback.sample.observation.Ethernet) != 1 || fallback.sample.observation.Ethernet[0].State != "down" || seen != 5 {
		t.Fatal(fallback.sample, seen)
	}
	f.a.write.Lock()
	f.a.commands.lines("web", "fixture", "", "unfinished")
	f.a.write.Unlock()
	if s.usageSerial(ctx, v).sample != nil {
		t.Fatal("pending command not respected")
	}
	f.expect(t, "")
	f.a.write.Lock()
	f.a.commands.lines("web", "fixture", "", "\r")
	f.a.write.Unlock()
	reading.pin.connection = "retired"
	if s.usageSSH(ctx, v, reading.pin) != nil || seen != 5 {
		t.Fatal("retired connection reused")
	}
	f.serialArgs(t)
	if s.usageSerial(ctx, v).sample != nil {
		t.Fatal("active lease not respected")
	}
	f.expect(t, "")
}

func TestAutomaticCommandRequiresIdlePrompt(t *testing.T) {
	f := apiStation(t, false)
	a, ctx := f.a, t.Context()
	a.write.Lock()
	a.newline = "\r"
	a.write.Unlock()
	v := view{a, a.board}
	command := job{s: f.s, r: request{ctx: ctx, actor: "service"}, ctx: ctx, target: v, kind: "board-usage"}
	var tail string
	feed := func(data string) {
		tail += data
		f.v.feed(t, data)
		awaitBytes(t, a, tail)
	}
	blocked := func() {
		t.Helper()
		if _, err := command.idleCommand(":", func() error {
			t.Fatal("automatic command admitted without an idle prompt")
			return nil
		}); err == nil {
			t.Fatal("unexpected command result")
		}
		f.expect(t, "")
	}
	feed("progress # ")
	blocked()
	feed("\r\n# ")
	blocked()
	feed("\r\nroot@fixture:~# ")
	a.dispatch.Lock()
	a.display.inputPending = true
	a.dispatch.Unlock()
	blocked()
	feed("\r\n~ # ")
	called := false
	if _, err := command.idleCommand(":", func() error {
		called = true
		feed("uname")
		return nil
	}); err == nil || !called {
		t.Fatalf("prompt change not detected: admitted=%v err=%v", called, err)
	}
	f.expect(t, "")
}

func TestRuntimeDirectory(t *testing.T) {
	f := apiStation(t, false)
	s, ctx := f.s, t.Context()
	v := view{f.a, f.a.board}
	gen := stationusb.Instance{Node: 1, Address: 7, Vendor: 2, Product: 3}
	s.readUSB = func(context.Context) (*usbSnapshot, error) {
		return &usbSnapshot{adb: map[string]stationusb.Instance{"2-1": gen}}, nil
	}
	probes := 0
	raw := "mem=100 12\nlan=eth0 0x1003 0 -\nlan=enp1s0 0x1003 1 1000\nlan_count=2\n"
	s.config.ADB = &stationadb.Client{
		Generation: func(string) stationusb.Instance { return gen },
		Listing:    func(context.Context) (string, error) { return "demo device usb:2-1 transport_id:44\n", nil },
		Usage: func(context.Context, string, []string) (stationadb.Device, string, error) {
			probes++
			return stationadb.Device{Serial: v.serial(), BootID: sampleBoot}, raw, nil
		},
	}
	sample := func() {
		s.collectUsage(ctx, []view{v}, map[string]view{v.serial(): v}, map[string]stationusb.Instance{"2-1": gen}, nil)
	}
	directory := func() object { return f.call(t, "devices", nil, 200)["devices"].([]any)[0].(object) }
	absent := func() {
		t.Helper()
		if o := directory()["runtime_observation"]; o != nil {
			t.Fatal("stale runtime", o)
		}
	}
	absent()
	sample()
	for range 2 {
		row := directory()
		o := child(row, "runtime_observation")
		if o["source"] != "adb" || o["sampled_at"] != child(row, "system_usage")["sampled_at"] {
			t.Fatal(o)
		}
		links := o["ethernet"].([]any)
		if len(links) != 2 || links[0].(object)["state"] != "down" || links[1].(object)["speed_mbps"] != float64(1000) {
			t.Fatal(links)
		}
		encoded, _ := json.Marshal(row["system_usage"])
		if strings.Contains(string(encoded), "eth0") || len(o) != 3 {
			t.Fatal("unexpected live field in history or internal evidence exposed")
		}
	}
	if probes != 1 {
		t.Fatal("poll repeated the probe", probes)
	}
	f.expect(t, "")
	for _, mode := range [][2]bool{{false, false}, {true, true}, {false, true}} {
		if s.inventory(ctx, mode[0], mode[1])["devices"].([]object)[0]["runtime_observation"] != nil {
			t.Fatal("runtime escaped the owner directory", mode)
		}
	}
	s.degraded.Store(true)
	absent()
	s.degraded.Store(false)
	old := f.a.observation.Load()
	for _, update := range []func(*runtimeObservation){
		func(o *runtimeObservation) { o.At = epoch() + 30 },
		func(o *runtimeObservation) { o.At = epoch() - 91 },
		func(o *runtimeObservation) { o.serial = "OTHER" },
		func(o *runtimeObservation) { o.boot = "other-boot" },
		func(o *runtimeObservation) { o.generation.Address++ },
	} {
		copy := *old
		update(&copy)
		f.a.observation.Store(&copy)
		absent()
	}
	f.a.observation.Store(old)
	row := s.snapshot(v, false)
	p := usbPresence{Mode: "loader", Path: "1-2", Verified: true, Connected: true, Seen: epoch()}
	s.applyUSB(v, row, p)
	s.describeRuntime(v, row, p)
	if row["runtime_observation"] != nil {
		t.Fatal("old OS reported while downloading")
	}
	gen.Address++
	absent()
	raw = "mem=100 77\n"
	sample()
	if o := child(directory(), "runtime_observation"); o["source"] != "adb" || o["ethernet"] != nil {
		t.Fatal("old interface retained", o)
	}
	if e := os.Remove(filepath.Join(s.config.Directory, f.v.port.Key)); e != nil {
		t.Fatal(e)
	}
	virtualPort(t, s.config.Directory, f.v.port.Key)
	if e := s.Scan(ctx); e != nil {
		t.Fatal(e)
	}
	for _, device := range f.call(t, "devices", nil, 200)["devices"].([]any) {
		if device.(object)["runtime_observation"] != nil {
			t.Fatal("replacement inherited runtime")
		}
	}
}
