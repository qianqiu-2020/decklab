package stationcases

import (
	"errors"
	"regexp"
)

var initialBoot = regexp.MustCompile(`^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

// InitialUserRequest is deliberately narrower than a visual case. In
// particular neither a caller-supplied identity nor a lease can be reused.
func InitialUserRequest(d object, api bool) bool {
	if d["stage"] != "initial-user" || d["desktop_transport"] != "usb" ||
		!initialBoot.MatchString(str(d["boot_id"])) || !releaseRunID.MatchString(str(d["run_id"])) ||
		str(d["login_account_revision"]) == "" || str(d["revision"]) == "" || str(d["connection_id"]) == "" {
		return false
	}
	for k := range d {
		switch k {
		case "stage", "desktop_transport", "boot_id", "run_id", "revision", "login_account_revision", "connection_id":
		case "actor":
			// stationapi adds this transport field after authenticating. It
			// never establishes ownership, which the Web and runner enforce.
			if api || d[k] != "web" {
				return false
			}
		case "device":
			if !api {
				return false
			}
		case "key", "serial":
			if api {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func VerifiedInitialExit(exit object) bool {
	return exit["empty_confirmed"] == true && (exit["state"] == "logged_out" || exit["state"] == "already_empty")
}

// ValidateInitialUser binds exactly one continuous login/desktop sequence.
// Independent version checks outside that sequence remain ordinary checks.
func (p StepPlan) ValidateInitialUser() error {
	var id string
	for _, step := range p.Steps {
		if step.InitialUserRunID != "" {
			id = step.InitialUserRunID
			break
		}
	}
	if id == "" {
		return nil
	}
	started, ended := false, false
	for _, step := range p.Steps {
		if step.Kind != "visual" {
			if step.InitialUserRunID != "" || step.Kind == "flash" || step.Kind == "mixed" {
				return errors.New("建号后请在同一启动内单独运行登录或桌面组")
			}
			ended = started
			continue
		}
		if ended || !releaseRunID.MatchString(id) || step.InitialUserRunID != id || step.DesktopTransport != "usb" || !LoginStage(step.Stage) {
			return errors.New("同组图形步骤须连续使用同一次建号和 USB 登录")
		}
		started = true
	}
	return nil
}
