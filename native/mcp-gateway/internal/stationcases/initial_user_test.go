package stationcases

import (
	"maps"
	"strings"
	"testing"
)

func TestInitialUserRequest(t *testing.T) {
	r := object{"stage": "initial-user", "desktop_transport": "usb", "run_id": strings.Repeat("a", 32),
		"boot_id": "02345678-1234-1234-1234-123456789abc", "revision": "catalogue", "login_account_revision": "account",
		"connection_id": "current"}
	for _, api := range []bool{true, false} {
		base := maps.Clone(r)
		if api {
			base["device"] = "example-board"
		} else {
			base["serial"], base["actor"] = "example-board", "web"
		}
		if !InitialUserRequest(base, api) {
			t.Fatal("valid explicit selection rejected", api)
		}
		for k := range r {
			req := maps.Clone(base)
			delete(req, k)
			if InitialUserRequest(req, api) {
				t.Errorf("accepted without %s", k)
			}
		}
		for k, v := range (object{"boot_id": "unknown", "run_id": strings.Repeat("A", 32), "actor": "owner",
			"desktop_transport": "lan", "lease": nil, "username": "demo", "allow_mcp": true, "case_id": "GUI-01",
			"initial_user_run_id": strings.Repeat("b", 32)}) {
			req := maps.Clone(base)
			req[k] = v
			if InitialUserRequest(req, api) {
				t.Errorf("accepted unexpected %s", k)
			}
		}
	}
}

func TestInitialUserPlan(t *testing.T) {
	run := strings.Repeat("a", 32)
	sha := strings.Repeat("b", 64)
	base := object{"kind": "visual", "stage": "team-login", "case_id": "TX-101", "visual_sha256": sha,
		"desktop_transport": "usb", "catalogue_revision": sha, "initial_user_run_id": run}
	with := func(k string, v any) object {
		s := maps.Clone(base)
		s[k] = v
		return s
	}
	unbound := maps.Clone(base)
	delete(unbound, "initial_user_run_id")
	check := object{"kind": "check", "systems": []string{"debian"}}
	local := object{"kind": "visual", "stage": "login-desktop", "case_id": "GUI-10", "desktop_transport": "usb", "catalogue_revision": sha, "initial_user_run_id": run}
	parse := func(steps ...object) error {
		_, err := ParseStepPlan(object{"name": "验证", "steps": steps})
		return err
	}
	for _, steps := range [][]object{{base}, {unbound}, {local}, {check, base, with("stage", "team-login-desktop"), check}} {
		if err := parse(steps...); err != nil {
			t.Fatal(err)
		}
	}
	for _, v := range []any{"", strings.Repeat("A", 32), nil, 1, []any{run}, strings.Repeat("a", 33)} {
		if parse(with("initial_user_run_id", v)) == nil {
			t.Errorf("invalid explicit run %v accepted", v)
		}
	}
	for name, steps := range map[string][]object{
		"mixed IDs":     {base, with("initial_user_run_id", strings.Repeat("c", 32))},
		"unbound first": {unbound, base}, "unbound last": {base, unbound},
		"interrupted": {base, check, base}, "install": {base, {"kind": "flash", "artifact": "image"}},
		"create": {with("stage", "initial-user")}, "setup": {with("stage", "team-setup")},
		"transport": {with("desktop_transport", "")}, "check": {{"kind": "check", "systems": []string{"debian"}, "initial_user_run_id": run}},
	} {
		if parse(steps...) == nil {
			t.Errorf("%s accepted", name)
		}
	}
}
