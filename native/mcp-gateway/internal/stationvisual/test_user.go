//go:build decklab_registry_slice

package stationvisual

import (
	"context"
	"strings"
)

// No login attempt is a discovery probe. In particular a manually installed
// system with a user of the same name is not evidence of a test installation.
const testImageState = `set -eu
export LC_ALL=C
if ! grep -qx 'ID=debian' /etc/os-release || ! test -x /usr/bin/gnome-shell; then
  echo unsupported-desktop
  exit 0
fi
cat /proc/sys/kernel/random/boot_id
busctl --system get-property org.freedesktop.Accounts /org/freedesktop/Accounts org.freedesktop.Accounts HasNoUsers`

// Explicitly linked plans already verified their setup receipt at admission.
// For a standalone case, recover that same receipt by the live boot ID, or
// start the ordinary initial-user operation once on a blank image.
func (w *execution) prepareTestUser(ctx context.Context) error {
	f := w.fixture("test_setup")
	output, err := f.command(ctx, testImageState, "verify-test-image")
	if err != nil {
		w.safe = !f.unknown
		return err
	}
	if strings.TrimSpace(output) == "unsupported-desktop" {
		return problem(409, "自动建号和登录目前仅支持 Debian GNOME 首次设置。工位未创建用户或尝试登录")
	}
	fields := strings.Fields(output)
	b := w.backend
	if len(fields) != 3 || !bootPattern.MatchString(fields[0]) || fields[1] != "b" ||
		(fields[2] != "true" && fields[2] != "false") || b.usb.boot != "" && b.usb.boot != fields[0] {
		return problem(409, "未核实本次启动和首次设置状态，未尝试登录")
	}
	boot, empty := fields[0], fields[2] == "true"
	b.usb.boot = boot
	serial := str(w.board, "serial")
	var id string
	if w.origin != nil && w.origin.setup != "" {
		id = w.origin.setup
	} else {
		id, err = w.service.InitialRun(serial, boot)
		if err != nil {
			return err
		}
	}
	if id == "" {
		if !empty || has(w.record, "previous_run_id") {
			return problem(409, "这台系统已有用户或缺少原建号记录。自动登录只用于工位从首次设置创建的测试用户")
		}
		id = uid()
		f.record["run_id"] = id
		if err = f.checkpoint(); err != nil {
			return err
		}
		if err = w.setupBeforeLogin(ctx, id, boot); err != nil {
			return err
		}
	} else if empty {
		return problem(409, "本次启动已有建号请求，请核对原运行，未再次提交")
	}
	f.record["run_id"] = id
	s := w.service
	s.mu.Lock()
	origin, err := s.initialOriginLocked(w.board, id, testRevision(serial))
	s.mu.Unlock()
	if err != nil || origin.boot != boot {
		return problem(409, "未核实本板的首用户建号和退出结果，请查看原运行")
	}
	if w.origin != nil && w.origin.boot != "" {
		if origin.boot != w.origin.boot || origin.uid != w.origin.uid {
			return problem(409, "建号和上一步的用户或启动不一致")
		}
	} else {
		w.origin = origin
	}
	return f.checkpoint()
}

// Keep a separate first-user receipt even if the following case fails.
// The probe's lease is handed to setup. Only a verified release permits the
// login to claim its own lease. Neither close nor release is retried on loss.
func (w *execution) setupBeforeLogin(ctx context.Context, id, boot string) error {
	b := w.backend
	p := Object{"run_id": id, "stage": "initial-user", "revision": w.record["revision"],
		"desktop_transport": "usb", "connection_id": w.board["connection_id"], "boot_id": boot,
		"login_account_revision": w.account["revision"]}
	caller := Caller{Principal: str(w.record, "principal"), CaseMaintainer: true, parent: str(w.record, "run_id")}
	reg, _, err := w.service.beginWithTeam(p, caller, w.board, nil)
	if err != nil || reg == nil {
		return problem(409, "首次设置未能启动，请核对建号记录")
	}
	childBackend := *b
	childBackend.Revoke = nil
	child := &execution{registration: reg, backend: &childBackend, safe: true}
	child.record["lease"] = publicProof(b.proof)
	b.proof = nil
	delete(w.record, "lease")
	w.safe = false
	func() {
		defer child.cleanup()
		if err := child.createInitialUser(ctx); err != nil {
			child.record["error"] = SafeError(err).Message
		}
	}()
	w.safe = child.record["lease_released"] == true
	if !w.safe || obj(child.record, "initial_user")["login_ready"] != true {
		return problem(409, "首次设置未完成，请检查原建号记录。未继续登录")
	}
	w.safe = false
	if err := b.lease(ctx, "claim"); err != nil {
		w.safe = rejected(err)
		return err
	}
	w.safe = true
	w.record["lease"] = publicProof(b.proof)
	return nil
}
