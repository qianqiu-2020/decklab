//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationshell"
)

// Keep the diagnostic fixed. Only the named states below enter the task
// receipt, never free-form lines from the board journal.
const adbDiagnostic = `(
unit=$(systemctl show --no-pager -p LoadState -p ActiveState -p SubState adbd.service 2>/dev/null)
if printf '%s\n' "$unit" | grep -qx 'SubState=running' || pidof adbd >/dev/null 2>&1; then
    echo adbd=running
    printf 'boot_id='; cat /proc/sys/kernel/random/boot_id 2>/dev/null
    journalctl -b -u adbd.service -n 50 --no-pager -o cat 2>/dev/null | awk '
        /FUNCTIONFS_ENABLE|UsbFfs: online/ { state="enabled" }
        /UsbFfs: (connection terminated|offline)|FUNCTIONFS_(DISABLE|UNBIND)/ { state="closed" }
        END { if (state != "") print "usb_event=" state }
    '
elif printf '%s\n' "$unit" | grep -qx 'LoadState=loaded' &&
     printf '%s\n' "$unit" | grep -Eq '^ActiveState=(failed|inactive)$'; then
    echo adbd=not-running
fi
set -- /sys/class/udc/*/state
if [ "$#" -eq 1 ] && [ -r "$1" ]; then
    case "$(cat "$1" 2>/dev/null)" in
        'not attached') echo gadget=detached ;;
        configured) echo gadget=configured ;;
    esac
fi
)`

func (t *terminalJob) checkRecovery(j *job) error {
	r, v := j.r, j.target
	if !r.owner || !taskID.MatchString(t.previous) {
		return problem(403, "无效的 ADB 恢复请求")
	}
	m, e := j.s.readJob(r, t.previous)
	if e != nil {
		return e
	}
	var original struct {
		ID          string
		Kind, State string
		Targets     []struct {
			Serial     string
			Connection string `json:"connection_id"`
		}
		Progress struct {
			Stages []struct{ Phase, Endpoint string }
		}
	}
	raw, e := json.Marshal(m["task"])
	if e != nil || json.Unmarshal(raw, &original) != nil || original.ID != t.previous || original.Kind != "adb-connect" || original.State != "failed" || len(original.Targets) != 1 || original.Targets[0].Serial != v.serial() || original.Targets[0].Connection != v.connection() {
		return problem(409, "原 ADB 诊断与当前板卡连接不匹配")
	}
	for _, step := range original.Progress.Stages {
		if step.Phase == "adb-usb-transport-closed" && stationadb.ValidBoot(step.Endpoint) {
			t.boot = step.Endpoint
			return nil
		}
	}
	return problem(409, "原任务没有可用于恢复的 ADB 断连证据")
}
func (j *job) idleCommand(command string, before func() error) (string, error) {
	a := j.target.a
	busy := problem(409, "串口暂时无法自动取证")
	sample := j.kind == "board-usage" || j.kind == "desktop-identify"
	if sample {
		finish := a.consoleTurns.tryMaintenance()
		if finish == nil {
			return "", busy
		}
		defer finish()
	}
	if !a.write.TryLock() {
		return "", busy
	}
	defer a.write.Unlock()
	desktop := j.kind == "desktop-identify"
	if a.input.owner() != nil || !desktop && a.newline == "" || !a.idleLinuxPrompt(nil) {
		return "", busy
	}
	if owner, e := j.s.ownership(j.ctx, j.target, false); e != nil || owner != nil {
		return "", busy
	}
	p, e := j.s.readProfile(j.ctx, j.target)
	if e != nil || p.probe != "linux" {
		return "", busy
	}
	// A diagnostic and a background sample both require a complete idle
	// Linux prompt. Firmware and application output may end in '#' too.
	head := a.stream.cursor()
	if !a.idleLinuxPrompt(nil) {
		return "", busy
	}
	c, e := j.console()
	if e != nil {
		return "", e
	}
	if sample {
		if e := c.checkPendingTurn(false); e != nil {
			return "", busy
		}
	}
	if before != nil {
		if e = before(); e != nil {
			return "", e
		}
	}
	if desktop && a.newline == "" {
		// Borrow the observed ending only for this foreground request.
		// It must not enable unattended health checks, logins or jobs.
		a.dispatch.Lock()
		c.idleEnding = a.display.submission.ending
		a.dispatch.Unlock()
		if c.idleEnding == "" {
			return "", errDesktopSerialEnding
		}
	}
	if a.stream.cursor() != head || !a.idleLinuxPrompt(nil) {
		return "", busy
	}
	c.idleAt = &head
	return c.run(command, 5*time.Second, sample, nil, nil)
}
func (j *job) diagnoseADB() error {
	if e := j.stage("checking-adbd-over-serial"); e != nil {
		return e
	}
	output, err := j.idleCommand(adbDiagnostic, nil)
	states := map[string]bool{}
	boot := ""
	if err == nil {
		for line := range strings.SplitSeq(strings.ReplaceAll(output, "\r", ""), "\n") {
			states[line] = true
			if id, ok := strings.CutPrefix(line, "boot_id="); ok && stationadb.ValidBoot(id) {
				boot = id
			}
		}
	}
	last := "adb-serial-evidence-unavailable"
	switch {
	case states["adbd=not-running"]:
		last = "adbd-not-running"
	case states["adbd=running"]:
		last = "adbd-running"
		if e := j.stage(last); e != nil {
			return e
		}
		if states["gadget=detached"] {
			last = "adb-gadget-detached"
		} else {
			if states["gadget=configured"] {
				if e := j.stage("adb-gadget-configured"); e != nil {
					return e
				}
			}
			if states["usb_event=closed"] && !states["usb_event=enabled"] {
				if e := j.terminalStage("adb-usb-transport-closed", boot); e != nil {
					return e
				}
			}
			return stationadb.ErrOffline
		}
	}
	if e := j.stage(last); e != nil {
		return e
	}
	return stationadb.ErrOffline
}
func (t *terminalJob) recoverADB(j *job) (stationadb.Device, error) {
	var none stationadb.Device
	// Restarting the daemon affects every ADB stream. The connection task
	// hold prevents new reservations while this check and the restart run.
	status, err := j.s.owners(j.ctx, j.target)
	if err != nil {
		return none, err
	}
	if len(status.ChannelOwners) != 0 {
		return none, problem(423, "a command channel is reserved or requires recovery")
	}
	if desktop := j.s.desktops.get(j.target.serial()); desktop != nil && desktop.usesADB.Load() {
		return none, problem(423, "远程桌面正在使用 ADB，暂不能重启 ADB 服务")
	}
	for _, h := range j.target.a.shells.all() {
		if h.kind == "adb" && h.alive() {
			return none, problem(423, "已有 ADB 终端，请先核实并关闭原会话")
		}
	}
	// Require live proof of both the previous board and previous boot inside
	// the command shell. A missing acknowledgment cannot authorize a retry.
	d := stationadb.Device{Serial: j.target.serial(), BootID: t.boot}
	if known := j.target.a.verifiedADB.Load(); known != nil && known.Serial == d.Serial && known.BootID == d.BootID {
		d = *known
	}
	script := "(\n" + d.IdentityScript() + `[ "$serial" = ` + stationshell.Quote(d.Serial) + ` ] && [ "$(cat /proc/sys/kernel/random/boot_id)" = ` + stationshell.Quote(t.boot) + ` ] && [ "$(id -u)" = 0 ] && systemctl is-active --quiet adbd.service || { echo recovery=not-issued; exit; }
systemctl --no-block restart adbd.service && echo recovery=acknowledged
)`
	issued := false
	output, e := j.idleCommand(script, func() error {
		if err := j.stage("restarting-adbd-over-serial"); err != nil {
			return err
		}
		issued = true
		delete(t.fail, "cleanup_confirmed")
		return nil
	})
	if !issued {
		return none, e
	}
	output = "\n" + strings.ReplaceAll(output, "\r", "") + "\n"
	if e == nil && strings.Contains(output, "\nrecovery=not-issued\n") {
		t.fail = object{"code": "adb-recovery-not-issued", "cleanup_confirmed": true}
		return none, stationadb.ErrChanged
	}
	phase := "adbd-restart-unconfirmed"
	if e == nil && strings.Contains(output, "\nrecovery=acknowledged\n") {
		phase = "adbd-restart-acknowledged"
		t.fail["cleanup_confirmed"] = true
	}
	if e = j.stage(phase); e != nil {
		return none, e
	}
	if e = j.stage("waiting-adb-recovery"); e != nil {
		return none, e
	}
	ctx, cancel := context.WithTimeout(j.ctx, 15*time.Second)
	defer cancel()
	for {
		if e = j.terminalCheck(); e != nil {
			return none, e
		}
		fresh, e := j.s.findADB(ctx, j.target, false, nil)
		if e == nil {
			if fresh.BootID != t.boot {
				return none, stationadb.ErrChanged
			}
			return fresh, nil
		}
		if !errors.Is(e, stationadb.ErrOffline) {
			return none, e
		}
		select {
		case <-ctx.Done():
			return none, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}
