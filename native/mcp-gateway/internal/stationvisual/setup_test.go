//go:build decklab_registry_slice

package stationvisual

import (
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationcases"
)

func TestSetupWorkerLink(t *testing.T) {
	board := testBoard()
	board["model"] = "SpacemiT K1-X MUSE-Pi-Pro board"
	rev := strings.Repeat("a", 64)
	request := Object{"stage": "team-setup", "revision": rev, "desktop_transport": "usb"}
	item := Object{"device_code": "sample:1", "required_system": "debian", "projects_explicit": true, "projects": []Object{{"code": "K3"}}}
	link := stationcases.SetupBinding{Plan: strings.Repeat("b", 24), Step: 2, Key: str(board, "key"), Serial: str(board, "serial"), Connection: str(board, "connection_id"), Device: "sample:1", Profile: "GUI-01"}
	// Even with a typed plan request, an older worker's absent index must stop.
	for _, l := range []*stationcases.SetupBinding{nil, &link} {
		if e := checkSetupLink(l, board, request, item, Object{"revision": rev}); e == nil {
			t.Fatal("accepted cross-project request without approval")
		}
	}
	item["projects"] = []Object{{"code": "K1"}}
	if e := checkSetupLink(nil, board, request, item, nil); e != nil {
		t.Fatal("lost native path", e)
	}
	if e := checkSetupLink(&link, board, request, item, nil); e == nil {
		t.Fatal("accepted a project change after review")
	}
	run := Object{"stage": "team-setup", "board": board, "chip": "K1", "project": "K3", "plan_task_id": link.Plan, "plan_step": 2, "device_code": link.Device, "release_check": link.Profile}
	caller := Caller{Setup: &link}
	if !samePlanLink(run, caller) || samePlanLink(run, Caller{}) {
		t.Fatal("lost plan scope on duplicate")
	}
	for _, edit := range []func(*stationcases.SetupBinding){
		func(v *stationcases.SetupBinding) { v.Serial = "other" }, func(v *stationcases.SetupBinding) { v.Connection = "changed" },
		func(v *stationcases.SetupBinding) { v.Key = "other" }, func(v *stationcases.SetupBinding) { v.Device = "other" },
		func(v *stationcases.SetupBinding) { v.Plan = strings.Repeat("c", 24) }, func(v *stationcases.SetupBinding) { v.Step++ },
		func(v *stationcases.SetupBinding) { v.Profile = "GUI-03" }, func(v *stationcases.SetupBinding) { v.Boot = "changed" },
	} {
		copy := link
		edit(&copy)
		if samePlanLink(run, Caller{Setup: &copy}) {
			t.Fatal("accepted unrelated setup request")
		}
	}
	if samePlanLink(run, Caller{Setup: &link, Sequence: &stationcases.LoginSequence{}}) {
		t.Fatal("mixed login and setup")
	}
}
