//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationusb"
)

type desktopRecoveryChannel struct {
	*simulatedCommand
	stage              string
	missingPin         bool
	diagnoses, workers atomic.Int32
}

func (c *desktopRecoveryChannel) Run(_ context.Context, command string, in io.Reader, out, _ io.Writer) (int, error) {
	script, err := io.ReadAll(in)
	if err != nil || command != "sh -s" || !bytes.Contains(script, []byte(sampleBoot)) || !bytes.Contains(script, []byte("BOARD-1")) {
		return 1, err
	}
	c.count.Add(1)
	if c.stage == "restricted" {
		return 0, json.NewEncoder(out).Encode(object{"desktop_access_limited": "gnome-grdctl", "uid": "2000", "system": "debian"})
	}
	result := object{"stage": c.stage, "headless": true}
	if bytes.Contains(script, []byte("python3 -I - --stage-only")) {
		c.diagnoses.Add(1)
	} else if (c.stage == "login" || c.stage == "initial") && bytes.Contains(script, []byte("python3 -I - --usb-rdp")) {
		result["port"], result["username"], result["password"] = 3389, "rdp", "synthetic-value"
		if !c.missingPin {
			result["pin"] = strings.Repeat("a", 64)
		}
	}
	return 0, json.NewEncoder(out).Encode(result)
}

// The fake worker accepts either verified USB transport. Network RDP fails
// locally without contacting its configured destination.
func desktopUSBFixture(t *testing.T, stage string) (*apiFixture, *desktopRecoveryChannel, object) {
	t.Helper()
	f := desktopFixture(t)
	f.ip()
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	if err := os.WriteFile(filepath.Join(dir, "adb"), []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	f.s.desktops.adbPath = func() string { return filepath.Join(dir, "adb") }
	const script = `#!/bin/sh
IFS= read -r request || exit 1
case "$request" in
  *'"usb_vnc_argv"'*|*'"usb_rdp_endpoint":"8"'*)
    printf '%s\n' '{"type":"reply","id":1,"ok":true,"capabilities":{}}'
    while IFS= read -r line; do :; done ;;
  *'"secret_url"'*)
    printf '%s\n' '{"type":"reply","id":1,"ok":false,"error_details":{"provider":"rdp","stage":"connect","code":"desktop-connection-refused"}}' ;;
esac
`
	worker := filepath.Join(dir, "worker")
	if err := os.WriteFile(worker, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	c := &desktopRecoveryChannel{simulatedCommand: new(simulatedCommand), stage: stage}
	f.s.config.ADB = c.client()
	f.s.config.ADB.Prepare = func(context.Context, stationadb.Device) (stationadb.Channel, error) { return c, nil }
	f.s.config.DesktopWorkerResolver = func() string { c.workers.Add(1); return worker }
	base := object{"serial": f.a.serial(), "connection_id": f.a.id, "client_id": "panel"}
	return f, c, base
}

func desktopRecoveryFixture(t *testing.T, stage, provider string, port int, allow bool) (*apiFixture, *desktopRecoveryChannel, object) {
	t.Helper()
	f, c, base := desktopUSBFixture(t, stage)
	setup := child(f.call(t, "desktop/sessions?serial="+f.a.serial(), nil, 200), "setup")
	config := maps.Clone(base)
	config["revision"], config["provider"], config["transport"], config["allow_agent"] = setup["revision"], provider, "usb", allow
	if port != 0 {
		config["transport"], config["host"], config["port"] = "network", "192.0.2.12", port
		config["username"], config["password"] = "rdp", "synthetic-value"
		if port == 3389 {
			config["host"] = "old.example.test"
		}
	}
	saved := child(f.call(t, "desktop/configure", config, 200), "setup")
	if saved["usb_recovery"] != true || saved["quick_connect"] != (port != 3389) {
		t.Fatal("USB recovery availability incorrectly follows the saved network address")
	}
	t.Cleanup(func() {
		got := child(f.call(t, "desktop/sessions?serial="+f.a.serial(), nil, 200), "setup")
		if saved["revision"] != got["revision"] || !maps.Equal(child(saved, "connection"), child(got, "connection")) || child(got, "connection")["allow_agent"] != allow {
			t.Error("opening a desktop changed the saved connection or agent permission")
		}
		if f.s.desktops.get(f.a.serial()) != nil || c.count.Load() != c.closed.Load() {
			t.Error("desktop session or ADB channel leaked")
		}
	})
	return f, c, base
}

func TestDesktopRecoveryUSBProtocol(t *testing.T) {
	for _, tc := range []struct {
		name, route, saved, stage, provider, kind string
		agent                                     bool
	}{
		{"quick-lxqt", "quick-open", "rdp", "lxqt-initial", "vnc", "virtual", false},
		{"web-gnome", "open", "vnc", "login", "rdp", "unknown", false},
		{"agent-lxqt", "open", "rdp", "lxqt-initial", "vnc", "virtual", true},
		{"agent-gnome", "open", "vnc", "login", "rdp", "unknown", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, c, base := desktopRecoveryFixture(t, tc.stage, tc.saved, 0, tc.agent)
			if tc.agent {
				base["actor"], base["key"] = "fixture-agent", f.a.key()
				delete(base, "client_id")
			} else if tc.route == "quick-open" {
				lease := maps.Clone(base)
				lease["scope"] = "board"
				lease["execution_lease"] = f.call(t, "input-claim", lease, 200)["execution_lease"]
				base["execution_lease"] = lease["execution_lease"]
				defer f.call(t, "input-release", lease, 200)
			}
			route := "desktop/" + tc.route
			session := child(f.call(t, route, base, 200), "session")
			if session["provider"] != tc.provider || session["transport"] != "usb" || session["display_kind"] != tc.kind ||
				session["login_stage"] != tc.stage || session["connection_id"] != f.a.id || session["auto_usb"] != nil {
				t.Fatal("saved USB connection did not follow the current image on the first attempt")
			}
			list := f.call(t, "desktop/sessions?serial="+f.a.serial(), nil, 200)
			rows := list["sessions"].([]any)
			if len(rows) != 1 || rows[0].(object)["id"] != session["id"] || list["provider"] != tc.provider ||
				list["display_kind"] != tc.kind || rows[0].(object)["provider"] != tc.provider || child(list, "setup", "connection")["provider"] != tc.saved {
				t.Fatal("desktop summary confused the active session with the saved USB binding")
			}
			d := f.s.desktops.get(f.a.serial())
			if d == nil || !d.usesADB.Load() {
				t.Fatal("USB desktop did not retain its ADB dependency")
			}
			d.mu.Lock()
			config := maps.Clone(d.config)
			d.mu.Unlock()
			if config["allow_agent"] != tc.agent || config["certificate_policy"] != nil ||
				tc.provider == "vnc" && config["secret_url"] != nil ||
				tc.provider == "rdp" && (config["usb_rdp_endpoint"] != "8" || config["certificate_sha256"] != strings.Repeat("a", 64)) {
				t.Fatal("USB protocol selection changed authorization or used an unverified endpoint")
			}
			f.call(t, "desktop/quick-open", object{"serial": f.a.serial(), "connection_id": f.a.id, "client_id": "another-panel"}, 423)
			if again := child(f.call(t, route, base, 200), "session"); again["id"] != session["id"] || c.count.Load() != 1 || c.workers.Load() != 1 {
				t.Fatal("reopening duplicated the USB session")
			}
			base["sid"] = session["id"]
			f.call(t, "desktop/close", base, 200)
		})
	}
}

func TestDesktopRecoveryUSBGuards(t *testing.T) {
	f, c, base := desktopRecoveryFixture(t, "lxqt-initial", "rdp", 0, false)
	agent := object{"actor": "fixture-agent", "key": f.a.key(), "serial": f.a.serial(), "connection_id": f.a.id}
	f.call(t, "desktop/open", agent, 404)
	preview := request{actor: "fixture-agent", maintainLabel: true, ctx: t.Context(), path: "desktop/preview",
		q: url.Values{"serial": {f.a.serial()}, "connection_id": {f.a.id}}}
	if status, _, _ := f.s.desktopRoute(preview); status != 404 {
		t.Fatal("disabled desktop still allowed agent preview")
	}
	if c.probes.Load() != 0 {
		t.Fatal("agent without desktop access probed the board")
	}
	base["system_login"] = true
	rejected := f.call(t, "desktop/quick-open", base, 409)
	if rejected["login_stage"] != "lxqt-initial" || c.count.Load() != 1 || c.workers.Load() != 0 {
		t.Fatal("explicit system login switched to the LXQt wizard")
	}
	delete(base, "system_login")
	f.s.config.ADB.Identify = func(context.Context, string) (stationadb.Device, error) {
		return stationadb.Device{Serial: f.a.serial()}, nil
	}
	rejected = f.call(t, "desktop/open", base, 409)
	if rejected["code"] != "desktop-usb-unavailable" || c.count.Load() != 1 || c.workers.Load() != 0 {
		t.Fatal("USB desktop opened without confirming the current boot")
	}
}

func TestDesktopRecoveryUnverifiedGNOME(t *testing.T) {
	for _, stage := range []string{"login", "initial"} {
		t.Run(stage, func(t *testing.T) {
			f, c, base := desktopRecoveryFixture(t, stage, "vnc", 0, true)
			c.missingPin = true
			for i, route := range []string{"desktop/open", "desktop/quick-open"} {
				rejected := f.call(t, route, base, 409)
				if rejected["login_stage"] != stage || rejected["code"] != "desktop-usb-unavailable" ||
					c.count.Load() != int32(i+1) || c.workers.Load() != 0 {
					t.Fatal("unverified USB desktop did not stop at the recovery choice")
				}
				f.expect(t, "")
			}
			rejected := f.call(t, "desktop/quick-open", autoDesktopRequest(t, f, base), 409)
			if rejected["code"] != "desktop-auto-unavailable" || c.count.Load() != 3 || c.workers.Load() != 0 {
				t.Fatal("unverified USB entry triggered a second transport or login")
			}
			f.expect(t, "")
		})
	}
}

func TestDesktopRecoveryNetworkOverride(t *testing.T) {
	f, c, base := desktopRecoveryFixture(t, "lxqt-initial", "rdp", 3390, false)
	err := f.call(t, "desktop/quick-open", base, 502)
	if child(err, "details")["endpoint"] != "192.0.2.12:3390" || err["login_stage"] != "lxqt-initial" {
		t.Fatal("ordinary connection ignored the explicit RDP port")
	}
	base["auto_usb"] = true
	session := child(f.call(t, "desktop/quick-open", base, 200), "session")
	if session["provider"] != "vnc" || session["transport"] != "usb" || session["auto_usb"] != true ||
		session["login_stage"] != "lxqt-initial" || c.count.Load() != 2 {
		t.Fatal("expected a temporary USB WayVNC session after the network failure")
	}
	list := f.call(t, "desktop/sessions?serial="+f.a.serial(), nil, 200)
	if list["provider"] != "vnc" || child(list, "setup", "connection")["port"] != float64(3390) {
		t.Fatal("temporary USB session hid the saved network configuration")
	}
	f.call(t, "desktop/close", object{"serial": f.a.serial(), "client_id": base["client_id"], "sid": session["id"]}, 200)
}

func TestDesktopRecoveryMissingDesktop(t *testing.T) {
	f, c, base := desktopRecoveryFixture(t, "lxqt-not-installed", "rdp", 3389, false)
	withoutID := maps.Clone(base)
	delete(withoutID, "connection_id")
	plain := f.call(t, "desktop/open", withoutID, 502)
	if text(plain, "login_stage") != "" || c.probes.Load() != 0 {
		t.Fatal("diagnosed a board without its current attachment")
	}
	diagnosed := f.call(t, "desktop/open", base, 502)
	details := child(diagnosed, "details")
	if diagnosed["code"] != "desktop-connection-refused" || diagnosed["login_stage"] != "lxqt-not-installed" ||
		!maps.Equal(details, child(plain, "details")) || details["endpoint"] != "old.example.test:3389" ||
		details["stage"] != "connect" || c.diagnoses.Load() != 1 {
		t.Fatal("read-only diagnosis replaced the original network failure")
	}
	raw, _ := json.Marshal(diagnosed)
	if bytes.Contains(raw, []byte("synthetic-value")) {
		t.Fatal("network credential escaped into the diagnosis")
	}
	base["auto_usb"] = true
	err := f.call(t, "desktop/quick-open", base, 409)
	if err["code"] != "desktop-not-installed" || err["login_stage"] != "lxqt-not-installed" || c.count.Load() != 2 || c.workers.Load() != 2 {
		t.Fatal("USB recovery retried a saved network endpoint on a system without a desktop")
	}
}

func TestDesktopRecoveryAgentDiagnosis(t *testing.T) {
	for _, allow := range []bool{false, true} {
		f, c, base := desktopRecoveryFixture(t, "lxqt-not-installed", "rdp", 3389, allow)
		base["actor"], base["key"] = "fixture-agent", f.a.key()
		delete(base, "client_id")
		for _, maintainer := range []bool{false, true} {
			raw, _ := json.Marshal(base)
			req, err := http.NewRequest(http.MethodPost, f.server.URL+"/api/desktop/open", bytes.NewReader(raw))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			if maintainer {
				req.Header.Set("X-DeckLab-Desktop-Maintainer", "1")
			}
			resp, err := f.client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			var result object
			err = json.NewDecoder(resp.Body).Decode(&result)
			resp.Body.Close()
			if err != nil {
				t.Fatal(err)
			}
			if !allow {
				if resp.StatusCode != 404 || c.probes.Load() != 0 || c.workers.Load() != 0 {
					t.Fatal("diagnosis did not honor the board's desktop permission")
				}
				continue
			}
			if resp.StatusCode != 502 || result["code"] != "desktop-connection-refused" ||
				(result["login_stage"] == "lxqt-not-installed") != maintainer ||
				(c.diagnoses.Load() == 1) != maintainer || c.count.Load() != c.diagnoses.Load() {
				t.Fatal("diagnosis must be read-only and limited to maintainers", resp.StatusCode, result["code"], result["login_stage"])
			}
		}
	}
}

func TestDesktopRecoveryAttachmentChanged(t *testing.T) {
	f, c, base := desktopRecoveryFixture(t, "lxqt-initial", "rdp", 3389, false)
	base["auto_usb"] = true
	// Simulate replacing the USB device after the login probe returns.
	generation := f.s.config.ADB.Generation
	f.s.config.ADB.Generation = func(port string) stationusb.Instance {
		id := generation(port)
		if c.count.Load() > 0 {
			id.Node++
		}
		return id
	}
	changed := f.call(t, "desktop/quick-open", base, 409)
	if changed["login_stage"] != nil || c.count.Load() != 1 || c.workers.Load() != 0 {
		t.Fatal("login result survived a change of USB device")
	}
	f.s.config.ADB.Listing = func(context.Context) (string, error) { return "", nil }
	disconnected := f.call(t, "desktop/quick-open", base, 409)
	if disconnected["code"] != "desktop-usb-unavailable" || c.workers.Load() != 0 {
		t.Fatal("missing USB device incorrectly fell back to the saved network connection")
	}
}

func TestDesktopRecoveryAccess(t *testing.T) {
	f, c, base := desktopRecoveryFixture(t, "lxqt-initial", "rdp", 0, true)
	base["auto_usb"] = true
	f.call(t, "desktop/open", base, 400)
	invalid := maps.Clone(base)
	delete(invalid, "connection_id")
	f.call(t, "desktop/quick-open", invalid, 409)
	invalid["connection_id"] = randomID()
	f.call(t, "desktop/quick-open", invalid, 404)
	raw, _ := json.Marshal(base)
	resp, err := f.client.Post(f.server.URL+"/api/desktop/quick-open", "application/json", bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatal("non-owner attempted USB recovery", resp.StatusCode)
	}
	f.call(t, "input-claim", object{"scope": "board", "serial": f.a.serial(), "connection_id": f.a.id, "client_id": "other"}, 200)
	f.call(t, "desktop/quick-open", base, 423)
	if c.probes.Load() != 0 || c.workers.Load() != 0 {
		t.Fatal("unauthorized recovery reached ADB or the worker")
	}
}

func TestDesktopAgentWithoutSavedEndpoint(t *testing.T) {
	for _, tc := range []struct{ stage, provider string }{{"login", "rdp"}, {"lxqt-initial", "vnc"}} {
		t.Run(tc.stage, func(t *testing.T) {
			f, c, base := desktopUSBFixture(t, tc.stage)
			sn := f.a.serial()
			agent := object{"actor": "fixture-agent", "serial": sn, "key": f.a.key()}
			actor := request{actor: "fixture-agent", maintainLabel: true, ctx: t.Context()}
			v, err := f.s.selectView(f.a.key(), sn, f.a.id)
			if err != nil {
				t.Fatal(err)
			}
			if err := f.s.checkTeamDesktop(sn); err != nil {
				t.Fatal(err)
			}
			status, err := f.s.desktopList(actor, v, nil, "")
			if err != nil || status["supported"] != true || status["quick_connect"] != true || status["transport"] != "usb" || status["setup"] != nil {
				t.Fatal("implicit USB status", status, err)
			}
			f.call(t, "desktop/open", agent, 409)
			if c.count.Load() != 0 || c.workers.Load() != 0 {
				t.Fatal("listing, planning or an unpinned open probed the device")
			}
			agent["connection_id"] = base["connection_id"]
			first := child(f.call(t, "desktop/open", agent, 200), "session")
			if first["provider"] != tc.provider || first["transport"] != "usb" || first["connection_id"] != f.a.id {
				t.Fatal("unexpected implicit transport", first)
			}
			status, err = f.s.desktopList(actor, v, nil, "")
			if err != nil || len(status["sessions"].([]object)) != 1 || status["provider"] != tc.provider {
				t.Fatal("could not recover original session", err)
			}
			if again := child(f.call(t, "desktop/open", agent, 200), "session"); again["id"] != first["id"] || c.workers.Load() != 1 || c.count.Load() != 1 {
				t.Fatal("lost reply opened a second worker")
			}
			if err := f.s.checkTeamDesktop(sn); err == nil {
				t.Fatal("team case ignored an active session")
			}
			agent["sid"] = first["id"]
			f.call(t, "desktop/close", agent, 200)
			if saved, _, err := f.s.desktopConfig(sn); err != nil || saved != nil || f.s.desktops.get(sn) != nil || c.closed.Load() != c.count.Load() {
				t.Fatal("a default USB connection persisted or leaked a session")
			}
		})
	}
}
