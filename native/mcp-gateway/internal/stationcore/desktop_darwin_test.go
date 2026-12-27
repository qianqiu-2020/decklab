//go:build decklab_registry_slice

package stationcore

import "testing"

func TestDesktopMissingMacBundle(t *testing.T) {
	f, adb, base := desktopUSBFixture(t, "login")
	// Simulate a serial-only bundle, independently of the test process's
	// adjacent worker or any software the developer has installed.
	f.s.config.DesktopWorkerResolver = nil
	f.s.config.DesktopWorker = ""
	f.s.config.BundleRoot = t.TempDir()
	f.s.mu.Lock()
	delete(f.a.board.info, "ips")
	f.s.mu.Unlock()
	list := f.call(t, "desktop/sessions?serial="+f.a.serial(), nil, 200)
	setup := child(list, "setup")
	if list["code"] != "desktop-component-missing" || list["supported"] != false || setup["quick_connect"] != false ||
		setup["auto_detect"] != false || setup["usb_recovery"] != false {
		t.Fatal("incomplete bundle offered a desktop")
	}
	base["auto_detect"], base["revision"] = true, setup["revision"]
	if got := f.call(t, "desktop/quick-open", base, 409); got["code"] != "desktop-component-missing" {
		t.Fatal("missing worker did not stop automatic desktop discovery", got["code"])
	}
	if got := f.call(t, "desktop/discover", object{"serial": f.a.serial()}, 409); got["code"] != "desktop-component-missing" {
		t.Fatal("missing worker allowed network discovery", got["code"])
	}
	if err := f.s.checkTeamDesktop(f.a.serial()); err == nil || err.Error() != "此工位尚未安装桌面组件" {
		t.Fatal("missing worker did not block a new team run", err)
	}
	item := object{"execution_mode": "ai_visual", "runnable": true, "desktop_access": "allowed", "desktop_usb_available": true}
	f.s.checkTeamComponent(item)
	if item["desktop_access"] != "allowed" || item["runnable"] != false || item["desktop_usb_available"] != false || item["desktop_available"] != false {
		t.Fatal("desktop availability conflated with permission", item)
	}
	script := object{"execution_mode": "script", "runnable": true}
	f.s.checkTeamComponent(script)
	if script["runnable"] != true || script["desktop_available"] != nil {
		t.Fatal("missing worker affected a script", script)
	}
	if adb.probes.Load() != 0 || f.s.desktops.get(f.a.serial()) != nil {
		t.Fatal("missing worker created an ADB or desktop session")
	}
	f.expect(t, "")
}

func TestTeamDesktopMacBundleWithSavedConnection(t *testing.T) {
	f, c, _ := desktopRecoveryFixture(t, "login", "rdp", 3389, true)
	f.s.desktops.adbPath = func() string { return "" }
	if err := f.s.checkTeamDesktop(f.a.serial()); err != nil {
		t.Fatal("a saved desktop connection must not require ADB", err)
	}
	f.s.config.DesktopWorkerResolver = nil
	f.s.config.DesktopWorker = ""
	f.s.config.BundleRoot = t.TempDir()
	if err := f.s.checkTeamDesktop(f.a.serial()); err == nil || err.Error() != "此工位尚未安装桌面组件" || c.workers.Load() != 0 {
		t.Fatal("saved settings cannot replace the desktop worker", err)
	}
}
