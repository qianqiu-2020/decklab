package stationlease

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestMaintenanceAdmissionKeepsHoldsAndExactUSBGeneration(t *testing.T) {
	req := maintenanceRequest{Operation: "admit",
		Resources: []maintenanceResource{{Name: "board:fixture", Active: true}, {Name: "flash-target:original", Held: true}},
		Target: &maintenanceTarget{Present: true, Serial: "fixture", ExpectedSerial: "fixture",
			Generation: "current", ExpectedGeneration: "original"},
	}
	check := func(want maintenanceDecision) {
		t.Helper()
		plan, err := planMaintenance(req)
		if err != nil || !reflect.DeepEqual(plan, want) {
			t.Fatalf("maintenance decision = %+v, %v; want %+v", plan, err, want)
		}
	}
	check(maintenanceDecision{Code: "held", Resource: "flash-target:original"})
	req.Resources[1].Held = false
	check(maintenanceDecision{Code: "local-activity", Resource: "board:fixture"})
	req.Resources[0].Active = false
	check(maintenanceDecision{Code: "stale-target"})
	req.Target.ExpectedGeneration = req.Target.Generation
	req.Target.ExpectedSerial = "other"
	check(maintenanceDecision{Code: "stale-target"})
	req.Target.ExpectedSerial = req.Target.Serial
	req.Target.Present = false
	check(maintenanceDecision{Code: "stale-target"})
	req.Target.Present = true
	check(maintenanceDecision{Code: "allow", Resources: []string{"board:fixture", "flash-target:original"}})
}

func TestExclusiveAndLeaseIdleDecisionsFollowExistingPrecedence(t *testing.T) {
	req := maintenanceRequest{Operation: "exclusive",
		Resources: []maintenanceResource{{Name: "board:fixture", Active: true, Held: true, Exclusive: true}}}
	check := func(code string) {
		t.Helper()
		plan, err := planMaintenance(req)
		if err != nil || plan.Code != code {
			t.Fatalf("maintenance decision = %+v, %v; want %q", plan, err, code)
		}
	}
	check("held")
	req.Resources[0].Held = false
	check("exclusive-active")
	req.Resources[0].Exclusive = false
	check("local-activity")
	req.Operation, req.BackgroundTask = "lease-idle", true
	check("local-activity")
	req.Resources[0].Active = false
	check("background-task")
	req.BackgroundTask = false
	check("allow")
	if _, err := EvaluateMaintenance(json.RawMessage(
		`{"operation":"admit","resources":[{"name":"board:fixture"},{"name":"board:fixture"}]}`)); err == nil {
		t.Fatal("duplicate resource scope was accepted")
	}
}
