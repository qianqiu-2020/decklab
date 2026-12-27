//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"regexp"
	"sync/atomic"
	"time"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationdesktop"
)

var initialID = regexp.MustCompile("^[a-f0-9]{32}$")

type initialDesktop struct {
	run        string
	device     stationadb.Device
	wizard     stationdesktop.InitialWizard
	submitting atomic.Bool
	idle       bool
}

func (d *desktopSession) initialStep(r request, v view) (int, object, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	op := d.initialUser
	phase := text(r.data, "phase")
	bad := problem(409, "首次设置身份、页面或设备状态不符，已停止")
	if op == nil || r.initialRun != op.run || !initialID.MatchString(op.run) || r.data["run_id"] != op.run ||
		!r.only("phase", "sid", "run_id", "boot_id", "username", "secret") || r.data["boot_id"] != op.device.BootID ||
		!d.autoUSB || d.stage != "initial" || d.usbBoot == "" || d.systemLogin || d.transport() != "usb" || op.device.Serial != d.serial ||
		d.usbBoot != op.device.BootID || d.config["provider"] != "rdp" || d.config["engine"] != "freerdp" ||
		text(d.config, "certificate_sha256") == "" || !v.live() || v.a == nil || !d.s.config.ADB.Ready() {
		return 409, nil, bad
	}
	_, name := r.data["username"]
	_, secret := r.data["secret"]
	if name != (phase == "prepare") || secret != (phase == "submit") || !v.a.write.TryLock() {
		return 409, nil, bad
	}
	defer v.a.write.Unlock()
	if err := d.authorize(r, v, true); err != nil {
		return 403, nil, err
	}
	ctx, cancel := context.WithTimeout(r.ctx, 65*time.Second)
	defer cancel()
	stop := context.AfterFunc(d.ctx, cancel)
	defer stop()
	r.ctx = ctx
	adb, err := d.s.searchADB(ctx, v, stationadb.Search{GuardPort: true})
	if err != nil || !op.device.SameBoot(adb) || adb.Transport == "" || adb.Transport != op.device.Transport {
		return 409, nil, bad
	}
	ch, err := d.s.config.ADB.Prepare(ctx, adb)
	if err != nil {
		return 409, nil, bad
	}
	defer ch.Close()
	leaving := false
	check := func() error {
		if phase != "observe" && !leaving {
			select {
			case <-d.worker.Done():
				return bad
			default:
			}
		}
		if ctx.Err() != nil || d.authorize(r, v, false) != nil || !d.s.config.ADB.Ready() || !d.s.config.ADB.Verify(adb) ||
			stationdesktop.CheckReservation(ctx, d.config) != nil {
			return bad
		}
		return nil
	}
	// Use the pinned RDP worker only while confirming a visible welcome page
	// and selecting the existing time zone. No preview, clipboard, agent
	// turn, desktop input job or screenshot is created on the password page.
	call := func(cmd object) error {
		if phase != "prepare" || check() != nil {
			return bad
		}
		_, e := d.worker.Call(ctx, cmd)
		return e
	}
	screen := stationdesktop.InitialScreen{
		Check: check,
		Leaving: func() error {
			if phase != "finish" || check() != nil {
				return bad
			}
			leaving = true
			return nil
		},
		Picture: func() (stationdesktop.Mode, error) {
			if phase != "prepare" || check() != nil {
				return stationdesktop.Mode{}, bad
			}
			for attempt := 0; attempt < 8; attempt++ {
				pixels, _, err := d.shot(ctx)
				if err != nil || check() != nil {
					return stationdesktop.Mode{}, bad
				}
				if mode, err := stationdesktop.CheckInitialWindow(pixels); err == nil {
					return mode, nil
				}
				select {
				case <-ctx.Done():
					return stationdesktop.Mode{}, bad
				case <-time.After(250 * time.Millisecond):
				}
			}
			return stationdesktop.Mode{}, bad
		},
		Click: func(x, y int) error { return call(object{"action": "click", "button": "left", "x": x, "y": y}) },
	}
	if check() != nil || stationdesktop.Activity(ctx, d.config, "running") != nil {
		return 409, nil, bad
	}
	if phase == "submit" {
		op.submitting.Store(true)
	}
	if phase != "observe" {
		op.idle = false
	}
	result, err := op.wizard.Step(ctx, ch, adb, screen, phase, text(r.data, "username"), text(r.data, "secret"))
	delete(r.data, "secret")
	if err != nil || check() != nil || stationdesktop.Activity(ctx, d.config, "idle") != nil {
		_ = stationdesktop.Activity(context.Background(), d.config, "unknown")
		return 502, nil, problem(502, "首次设置操作结果未确认，请按原运行编号查看")
	}
	if phase != "observe" {
		op.idle = true
	}
	return 200, object{"run_id": op.run, "boot_id": d.usbBoot, "phase": phase, "status": result.Status,
		"uid": result.UID, "account_confirmed": result.Account, "administrator_confirmed": result.Admin,
		"wizard_closed": result.Closed, "session_state": result.Session, "operation_idle": op.idle}, nil
}
