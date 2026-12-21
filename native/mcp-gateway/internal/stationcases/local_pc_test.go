package stationcases

import (
	"context"
	"errors"
	"strings"
	"testing"
)

const pcHeader = "#!/bin/sh\n# @case.target pc\n"

func TestLocalPC(t *testing.T) {
	script := pcHeader + `set -eu
before=$(case-cli exec --channel uart --timeout 15s -- 'uname -r')
after=$(case-cli exec --channel=adb -- 'uname -r')
[ "$before" = "$after" ] || exit 1
if test -n "$before"; then
  case-cli exec --channel ssh -- 'echo done'
fi
printf '##CASE_RESULT## {"run_id":"%s","result":"PASS"}\n' "$CASE_RUN_ID"
`
	p, e := CompilePC(script)
	if e != nil || p.Calls() != 3 || strings.Join(p.Channels, ",") != "serial,adb,ssh" || len(p.Digest) != 64 {
		t.Fatal(p, e)
	}
	for _, mode := range []string{"pass", "different", "unknown", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			calls := 0
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			stopped := errors.New("unknown receipt")
			exit, e := p.Run(ctx, "demo", func(c PCCommand) (string, error) {
				calls++
				if calls == 1 && (c.Command != "uname -r" || c.Channel != "serial" || c.Timeout != 15) {
					t.Fatal(c)
				}
				if mode == "unknown" {
					return "", stopped
				}
				if mode == "cancel" {
					cancel()
				}
				if mode == "different" && calls == 2 {
					return "other", nil
				}
				return "kernel\n", nil
			})
			if (mode == "pass" && (exit != 0 || e != nil || calls != 3)) || (mode == "different" && (exit != 1 || calls != 2 || e == nil)) ||
				(mode == "unknown" && (!errors.Is(e, stopped) || calls != 1)) || (mode == "cancel" && (calls != 1 || e == nil)) {
				t.Fatal(exit, e, calls)
			}
		})
	}
}
func TestLocalPCBeforeDispatch(t *testing.T) {
	const first = "case-cli exec --channel adb -- 'echo hello'\n"
	for _, bad := range []string{"cat file", "echo ok >file", "eval true", "case-cli exec --channel adb -- \"$cmd\"", "echo $(cat file)",
		"echo $((5+4))", "echo * | echo", "true &", "while true; do :; done", "set +f", "printf '%999999d' 1",
		"sh -c true", "case-cli exec --channel radio -- test", "case-cli exec --channel adb --timeout 300s -- true",
		"test -f file", "[ -d folder ]", "[ -n word", "test \"$operator\" value", "echo $HOME", "x=$x$x", "case-cli exec --channel auto -- true", strings.Repeat(first, 16)} {
		if _, e := CompilePC(pcHeader + first + bad); e == nil {
			t.Fatalf("accepted %.60q", bad)
		}
	}
	if _, e := CompilePC("echo no target"); e == nil {
		t.Fatal("unmarked board script")
	}
}
func TestLocalPCResult(t *testing.T) {
	for _, script := range []string{`echo '##CASE_RESULT## {"run_id":"else","result":"PASS"}'`,
		`echo '##CASE_RESULT## {"run_id":"demo","result":"FAIL"}'`, `echo '##CASE_RESULT##'`,
		`echo '##CASE_RESULT## {"run_id":"demo","result":"PASS","result":"PASS"}'`} {
		p, e := CompilePC(pcHeader + script)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = p.Run(t.Context(), "demo", nil); e == nil {
			t.Fatal("wrong marker accepted")
		}
	}
}
