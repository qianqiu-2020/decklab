//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"decklab/mcp-gateway/internal/stationdesktop"
	"decklab/mcp-gateway/internal/stationtask"
)

func (f *apiFixture) checkLinkGuard(t *testing.T, wantBusy bool, conflicts ...string) {
	t.Helper()
	lease := stationtask.LinkLease{Serial: f.a.serial(), ConnectionID: f.a.id, Conflicts: conflicts}
	release, err := f.s.guardLinkAcquisition(t.Context(), lease)
	if release != nil {
		release()
	}
	var status *stationtask.QueueFailure
	if wantBusy {
		if !errors.As(err, &status) || status.Status != 423 || release != nil {
			t.Fatalf("expected busy for %v, got %v", conflicts, err)
		}
	} else if err != nil || release == nil {
		t.Fatalf("expected available for %v, got %v", conflicts, err)
	}
}

func (f *apiFixture) holdTestLink(t *testing.T, a *attachment, conflicts ...string) func() {
	t.Helper()
	v := view{a: a, b: a.board}
	lease := stationtask.LinkLease{
		ID: randomID(), Actor: "web", ClientID: "probe", Serial: v.controlKey(), ConnectionID: a.id,
		Channel: "debug", Resource: "probe-1", Generation: "gen1", Mode: "exclusive",
		BoardPolicy: "independent", Conflicts: conflicts, Expires: epoch() + 300,
	}
	unlock, err := f.s.guardLinkAcquisition(t.Context(), lease)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if err := f.s.registry.AcquireLink(t.Context(), lease); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if err := f.s.registry.ReleaseLink(t.Context(), lease.ID); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLinkGuardLiveInput(t *testing.T) {
	f := desktopFixture(t)
	q := object{"serial": f.a.serial(), "connection_id": f.a.id, "client_id": "tab"}
	claim := f.call(t, "input-claim", q, 200)
	f.checkLinkGuard(t, true, "serial")
	f.checkLinkGuard(t, false, "desktop", "adb", "ssh")
	q["id"] = text(child(claim, "input_owner"), "id")
	f.call(t, "input-release", q, 200)

	r := request{ctx: t.Context(), actor: "web", client: "desk"}
	v := view{a: f.a, b: f.a.board}
	d := &desktopSession{s: f.s, ctx: t.Context(), worker: &stationdesktop.Worker{}, serial: f.a.serial(), connection: f.a.id, actor: r.actor, client: r.client}
	defer d.release()
	release := f.holdTestLink(t, f.a, "desktop")
	if err := d.check(r, v); err != nil {
		t.Fatal("view-only desktop denied", err)
	}
	var status *stationtask.QueueFailure
	if err := d.authorize(r, v, true); !errors.As(err, &status) || status.Status != 423 || f.a.desktopInput.Load() != nil {
		t.Fatal("desktop input was not fenced", err)
	}
	f.call(t, "send", object{"serial": v.serial(), "connection_id": v.connection(), "client_id": "tab", "data": "serial"}, 200)
	f.expect(t, "serial")
	release()
	if err := d.authorize(r, v, true); err != nil {
		t.Fatal(err)
	}
	f.checkLinkGuard(t, true, "serial", "desktop")
	f.checkLinkGuard(t, false, "serial", "adb", "ssh")
	d.release()
	f.checkLinkGuard(t, false, "desktop")
}

func TestLinkGuardPTY(t *testing.T) {
	for _, kind := range []string{"adb", "ssh"} {
		t.Run(kind, func(t *testing.T) {
			f := apiStation(t, false)
			f.ip()
			f.interactive()
			sid := f.openShell(t, f.openArgs(kind))
			other := map[string]string{"adb": "ssh", "ssh": "adb"}[kind]
			f.checkLinkGuard(t, true, "desktop", kind)
			f.checkLinkGuard(t, false, other, "desktop", "serial")
			q := object{"serial": f.a.serial(), "connection_id": f.a.id, "sid": sid, "client_id": "first", "control_revision": 1}
			f.call(t, "session-release", q, 200)
			f.checkLinkGuard(t, false, kind)
			q["control_revision"] = 2
			release := f.holdTestLink(t, f.a, kind)
			f.call(t, "session?serial=BOARD-1&sid="+sid+"&wait=0&screen=1&client_id=first", nil, 200)
			f.call(t, "session-takeover", q, 423)
			q["data"] = "never"
			f.call(t, "session-send", q, 423)
			for _, allowed := range []string{other, "desktop"} {
				if err := f.s.remoteAccess(t.Context(), request{actor: "web", client: "peer"}, view{a: f.a, b: f.a.board}, allowed); err != nil {
					t.Fatal("unrelated channel unavailable", allowed, err)
				}
			}
			release()
			f.call(t, "session-takeover", q, 200)
			f.checkLinkGuard(t, true, kind)
			f.call(t, "session-close", q, 200)
			f.checkLinkGuard(t, false, kind)
		})
	}
}

func TestLinkGuardAdmissionWindow(t *testing.T) {
	f := apiStation(t, false)
	lease := stationtask.LinkLease{Serial: f.a.serial(), ConnectionID: f.a.id, Conflicts: []string{"serial", "desktop", "ssh"}}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := f.s.guardLinkAcquisition(ctx, lease); !errors.Is(err, context.Canceled) {
		t.Fatal("ignored cancellation", err)
	}
	unlock, err := f.s.guardLinkAcquisition(t.Context(), lease)
	if err != nil {
		t.Fatal(err)
	}
	func() {
		defer unlock()
		f.call(t, "input-claim", object{"serial": f.a.serial(), "connection_id": f.a.id, "client_id": "tab"}, 423)
		if f.a.desktopClaim.TryLock() {
			f.a.desktopClaim.Unlock()
			t.Fatal("desktop claim could race link admission")
		}
		f.checkLinkGuard(t, true, "ssh")
		f.checkLinkGuard(t, false, "adb")
	}()
	f.checkLinkGuard(t, false, "serial", "desktop")
}

func TestLinkGuardManagedPort(t *testing.T) {
	opts, v := prepareAPIStation(t, false, 0)
	port := virtualPort(t, opts.Directory, "COM17")
	f := openAPIStation(t, opts, v)
	a := f.changeMode(t, f.s.ports["COM17"], "port")
	q := object{"key": a.key(), "connection_id": a.id, "client_id": "tab", "data": "test"}
	reader := &apiFixture{v: port}
	release := f.holdTestLink(t, a, "control")
	f.call(t, "send", q, 200)
	reader.expect(t, "test")
	f.call(t, "switch-mode", modeChange(a, "board"), 423)
	release()
	release = f.holdTestLink(t, a, "serial")
	f.call(t, "send", q, 423)
	f.call(t, "switch-mode", modeChange(a, "board"), 423)
	f.call(t, "send", object{"serial": f.a.serial(), "connection_id": f.a.id, "client_id": "tab", "data": "unrelated"}, 200)
	f.expect(t, "unrelated")

	// A new connection to the same managed port must not inherit a live
	// handle. The old driver can still own the physical path until close.
	if err := os.Remove(filepath.Join(opts.Directory, "COM17")); err != nil {
		t.Fatal(err)
	}
	if err := f.s.Scan(t.Context()); err != nil {
		t.Fatal(err)
	}
	reader.v = virtualPort(t, opts.Directory, "COM17")
	if err := f.s.Scan(t.Context()); err != nil {
		t.Fatal(err)
	}
	replugged := f.s.ports["COM17"]
	if replugged == nil || replugged.id == a.id || replugged.portID != a.portID {
		t.Fatal("test port did not reconnect")
	}
	lease := stationtask.LinkLease{Serial: portControlKey(a.portID), ConnectionID: a.id, Conflicts: []string{"serial"}}
	var status *stationtask.QueueFailure
	if _, err := f.s.guardLinkAcquisition(t.Context(), lease); !errors.As(err, &status) || status.Status != 409 {
		t.Fatal("accepted a stale port connection", err)
	}
	q["connection_id"] = replugged.id
	f.call(t, "send", q, 423)
	release()
	f.call(t, "send", q, 200)
	reader.expect(t, "test")
}

func TestLinkGuardTransfer(t *testing.T) {
	f := apiStation(t, false)
	f.fileClient(t, "adb")
	a := f.stageFile(t, []byte("payload"))
	q := object{"kind": "file-upload", "connection_id": f.a.id, "serial": f.a.serial(), "client_id": "tab", "channel": "adb", "path": filepath.Join(t.TempDir(), "file"), "artifact_id": a["id"], "request_id": randomID()}
	release := f.holdTestLink(t, f.a, "adb")
	f.call(t, "task-start", q, 423)
	release()
	release = f.holdTestLink(t, f.a, "ssh")
	defer release()
	f.fileResult(t, f.submitFile(t, q))
}

func TestLinkGuardDesktopTransport(t *testing.T) {
	f, channel, base := desktopUSBFixture(t, "login")
	m := autoDesktopRequest(t, f, base)
	release := f.holdTestLink(t, f.a, "adb")
	f.call(t, "desktop/quick-open", m, 423)
	if channel.probes.Load() != 0 || channel.count.Load() != 0 {
		t.Fatal("desktop probed a reserved ADB transport")
	}
	f.expect(t, "") // A busy ADB transport cannot authorize a serial fallback.
	release()
	session := child(f.call(t, "desktop/quick-open", m, 200), "session")
	f.checkLinkGuard(t, true, "adb")
	f.checkLinkGuard(t, false, "serial", "ssh")
	f.call(t, "desktop/close", object{"serial": f.a.serial(), "client_id": "panel", "sid": session["id"]}, 200)
	f.checkLinkGuard(t, false, "adb")
}

func TestLinkGuardSSHProbe(t *testing.T) {
	f := apiStation(t, false)
	f.ip()
	ch := &simulatedCommand{}
	f.s.config.ADB = ch.client()
	proof := f.channelClaim(t, "ssh")
	release := f.holdTestLink(t, f.a, "adb")
	f.call(t, "task-start", channelCommand(proof), 423)
	if ch.probes.Load() != 0 {
		t.Fatal("SSH command probed a reserved ADB transport")
	}
	f.expect(t, "")
	release()
	v := view{a: f.a, b: f.a.board}
	device, err := f.s.findADB(t.Context(), v, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	// The probe completed, but the link became busy before execution.
	release = f.holdTestLink(t, f.a, "adb")
	defer release()
	cmd := remoteCommand{device: device, transport: "ssh"}
	_, err = cmd.open(&job{s: f.s, ctx: t.Context(), target: v})
	var conflict *stationtask.QueueFailure
	if !errors.As(err, &conflict) || conflict.Status != 423 || ch.probes.Load() != 1 {
		t.Fatal("SSH execution did not recheck its host-key transport", err)
	}
}

func TestLinkGuardDirectTransfer(t *testing.T) {
	f := apiStation(t, false)
	count := f.transferPeer(t)
	q := object{"serial": f.a.serial(), "connection_id": f.a.id, "client_id": "tab", "path": filepath.Join(t.TempDir(), "upload"), "direction": "upload", "size": 1}
	release := f.holdTestLink(t, f.a, "serial")
	f.call(t, "file-transfer/start", q, 423)
	if count.Load() != 0 {
		t.Fatal("rejected transfer reached the serial device")
	}
	release()
	q["id"] = f.call(t, "file-transfer/start", q, 200)["id"]
	f.checkLinkGuard(t, true, "serial")
	f.checkLinkGuard(t, false, "desktop", "adb", "ssh")
	f.call(t, "file-transfer/abort", q, 200)
	f.checkLinkGuard(t, false, "serial")
}
