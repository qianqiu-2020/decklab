//go:build decklab_registry_slice

package stationvisual

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Exercise the exact shell fragment on a disposable loginctl. A disappearing
// greeter must not hide a user on a later row or mix two snapshots.
func TestLoginSessionSnapshot(t *testing.T) {
	if len(fmt.Sprintf(loginState, strings.Repeat("a", 64))+loginSessions) > 2048 {
		t.Fatal("login state command exceeds board limit")
	}
	const mock = `#!/bin/sh
set -eu
n=$(cat count)
case "$1" in
 list-sessions)
  n=$((n+1)); echo "$n" > count
  case "$MODE" in
   list-failed) test "$n" != 2 || exit 1;;
   unstable) echo "c$n greeter";;
   empty) exit 0;;
  esac
  echo 'c1 greeter'
  if test "$n" = 1 || test "$MODE" = permanent; then echo 'c23 transient'; fi
  echo '29 demo'
  if test "$MODE" = other && test "$n" -gt 1; then echo '30 other'; fi
  ;;
 show-session)
  case "$2" in
   c23)
    case "$MODE" in
     partial) echo 'Id=c23'; echo "Failed to parse bus message: Invalid request descriptor" >&2; exit 1;;
     complete) ;;
     *) echo "No session c23 known" >&2; exit 1;;
    esac;;
   29|30)
    if test "$MODE" = wrong; then echo Id=changed; exit 0; fi
    echo Id="$2"; echo Class=user; echo User=1001
    if test "$2" = 29; then echo Name=demo; else echo Name=other; fi
    echo LockedHint=yes; echo Remote=yes; echo Active=yes; echo Type=wayland; exit 0;;
  esac
  echo Id="$2"; echo Class=greeter; echo Name=gdm; echo User=120; echo Type=wayland
  ;;
 *) exit 2;;
esac
`
	for _, test := range []struct {
		mode  string
		reads int
		ok    bool
	}{
		{"retired", 3, true}, {"partial", 3, true}, {"complete", 3, true}, {"other", 3, true},
		{"empty", 2, true}, {"permanent", 2, false}, {"unstable", 4, false}, {"wrong", 3, false}, {"list-failed", 2, false},
	} {
		t.Run(test.mode, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "loginctl"), []byte(mock), 0700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "count")
			if err := os.WriteFile(path, []byte("0"), 0600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, "/bin/sh", "-c", "set -eu\n"+loginSessions)
			cmd.Dir = dir
			cmd.Env = []string{"PATH=" + dir + ":/usr/bin:/bin", "MODE=" + test.mode, "LC_ALL=C"}
			data, err := cmd.Output()
			if (err == nil) != test.ok || err != nil && len(data) > 0 {
				t.Fatalf("output %q err=%v", data, err)
			}
			if n, e := os.ReadFile(path); e != nil || string(n) != fmt.Sprintln(test.reads) {
				t.Fatalf("reads %s err=%v", n, e)
			}
			if !test.ok {
				return
			}
			boot, uid, states, err := parseState(sequenceBoot + "\n1001\n" + `{"data":[["/org/freedesktop/Accounts/User1001"]]}` + "\n" + string(data))
			if err != nil {
				t.Fatal(err)
			}
			l := &loginRun{user: "demo", origin: &loginOrigin{boot: sequenceBoot, uid: "1001", session: "29"}}
			err = l.checkOrigin(boot, uid, states)
			if (err == nil) != (test.mode != "other") {
				t.Fatalf("identity check %v", err)
			}
			if test.mode == "empty" {
				if len(states) != 0 {
					t.Fatal(states)
				}
			} else if test.mode != "other" {
				if len(states) != 2 || states[0]["Id"] != "c1" || states[1]["Id"] != "29" {
					t.Fatalf("mixed observations %v", states)
				}
				if id, err := states.loginTarget("demo", true); err != nil || id != "29" {
					t.Fatal(id, err)
				}
			}
		})
	}
}

// A desktop portal job can outlive a successful login. Only the observed
// session state, logout inhibitors and a starting settings client matter.
func TestLogoutReady(t *testing.T) {
	const mock = `
systemctl() {
  case "$2" in
    is-active) test "$RUNNING" = yes;;
    list-jobs) echo "$JOBS";;
    *) exit 41;;
  esac
}
busctl() {
  test "$1" = --user && test "$2" = --auto-start=no || exit 42
  case "$*" in
    *NameHasOwner*) echo "b $OWNER";;
    *EnableAnimations*) test "$RESPONDS" = yes && echo "b false";;
    *IsInhibited*) echo "b $INHIBITED";;
    *IsSessionRunning*) echo "b true";;
    *) exit 43;;
  esac
}
`
	for _, tc := range []struct{ name, jobs, running, owner, responds, inhibited, want string }{
		{"starting portals", "7 xdg-desktop-portal.service start running\n8 xdg-desktop-portal-gnome.service start waiting", "yes", "true", "yes", "false", "b true"},
		{"inhibited while starting", "2 xdg-desktop-portal.service start running", "yes", "true", "yes", "true", "inhibited"},
		{"starting settings", "6 org.gnome.SettingsDaemon.XSettings.service start running", "yes", "false", "no", "false", ""},
		{"no response", "", "yes", "true", "no", "false", ""},
		{"absent", "", "yes", "false", "no", "false", "b true"},
		{"not running", "", "no", "true", "yes", "false", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", mock+logoutReady)
			cmd.Env = []string{"PATH=/nonexistent", "JOBS=" + tc.jobs, "RUNNING=" + tc.running, "OWNER=" + tc.owner, "RESPONDS=" + tc.responds, "INHIBITED=" + tc.inhibited}
			out, err := cmd.CombinedOutput()
			if err != nil || strings.TrimSpace(string(out)) != tc.want {
				t.Fatalf("ready=%q error=%v, want %q", out, err, tc.want)
			}
		})
	}
}
