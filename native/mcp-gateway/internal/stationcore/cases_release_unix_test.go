//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationapi"
	"decklab/mcp-gateway/internal/stationcases"
	"decklab/mcp-gateway/internal/stationusb"
)

func installReleaseFixture(t *testing.T, f *apiFixture, model, code, digest string) {
	t.Helper()
	f.s.mu.Lock()
	f.a.board.info["model"] = model
	f.s.mu.Unlock()
	pin := func(id, code, target string) *stationcases.ReleaseReference {
		return &stationcases.ReleaseReference{ID: id, Code: code, SHA: strings.Repeat("a", 64), Target: target}
	}
	memory := pin("21", "EXAMPLE_MEMORY_0001", "board")
	idx := stationcases.ReleaseIndex{ID: "debian-release", Version: 1, Checks: []stationcases.ReleaseCheck{
		{ID: "SYS-08", Title: "Processor", Mode: "titanx", Both: pin("20", "EXAMPLE_CPU_0001", "board")},
		{ID: "SYS-09", Title: "Memory", Mode: "titanx", Both: memory},
		{ID: "SYS-11", Title: "Boot", Mode: "titanx", Both: pin("22", "EXAMPLE_BOOT_0001", "board")},
		{ID: "RBT-01", Title: "Restart", Mode: "reboot", K1: pin("23", "EXAMPLE_EMMC_0001", "pc"), K3: pin("24", "EXAMPLE_UFS_0001", "pc")},
		{ID: "PWR-02", Title: "Suspend", Mode: "reboot", Both: pin("25", "EXAMPLE_WAKE_0001", "pc")},
		{ID: "GUI-01", Title: "Setup", Mode: "setup"},
	}}
	for _, row := range idx.Checks {
		for _, p := range []*stationcases.ReleaseReference{row.Both, row.K1, row.K3} {
			if p != nil && p.Code == code {
				p.SHA = digest
			}
		}
	}
	data, e := json.Marshal(object{"release_plan": idx, "gui_checks": []object{
		{"id": "GUI-01", "session": "setup", "desktop": "observe", "title": "Setup", "steps": "Check screen", "assertion": "Welcome page"},
	}})
	if e != nil || os.WriteFile(filepath.Join(f.s.config.Base, "visual-cases.json"), data, 0600) != nil {
		t.Fatal("fixture")
	}
}

const (
	emmcFixture = "MMC /sys/devices/platform/example/mmc_host/mmc0/mmc0:0001/block/mmcblk0"
	ufsFixture  = "0 /sys/devices/platform/example.ufshc/host0/target0:0:0/0:0:0:0/block/sda"
)

func TestRootMedium(t *testing.T) {
	for line, want := range map[string]string{
		emmcFixture: "emmc", ufsFixture: "ufs", strings.Replace(ufsFixture, "example.ufshc", "ufs@abc", 1): "ufs",
		strings.Replace(emmcFixture, "MMC", "SD", 1): "", strings.Replace(ufsFixture, "example.ufshc", "usb", 1): "",
		strings.Replace(ufsFixture, "sda", "sda1", 1): "", "/dev/sda": "", "MMC /dev/mmcblk0": "", "": "",
	} {
		if got := rootMedium(line); got != want {
			t.Error(line, got, want)
		}
	}
}

func TestRootMediumProbe(t *testing.T) {
	// Run the fixed shell fragment against a synthetic device tree. None
	// of the test's file reads may resolve to the workstation's root.
	const probe = `
findmnt() { test "$*" = "-nr -o MAJ:MIN --target /" && echo 179:2; }
readlink() { test "$*" = "-f /sys/dev/block/179:2" && printf '%s\n' "$PWD/root/part"; }
` + readRootMedium
	for _, fixture := range []struct {
		partition, removable, kind string
		ok                         bool
	}{
		{"2", "0", "MMC", true}, {"3", "0", "0", true},
		{"", "0", "MMC", false}, {"2", "1", "MMC", false}, {"2", "0", "", false},
	} {
		dir := t.TempDir()
		for name, val := range map[string]string{"part/partition": fixture.partition, "removable": fixture.removable, "device/type": fixture.kind} {
			path := filepath.Join(dir, "root", name)
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if val != "" {
				if err := os.WriteFile(path, []byte(val+"\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
		}
		cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", probe)
		cmd.Dir = dir
		out, err := cmd.Output()
		if (err == nil) != fixture.ok || fixture.ok && string(out) != fixture.kind+" "+dir+"/root\n" || !fixture.ok && cmd.ProcessState.ExitCode() != 125 {
			t.Errorf("%+v: %q %v", fixture, out, err)
		}
	}
}

func TestReleasePersonalPlanRoundTrip(t *testing.T) {
	// Same isolated TLS setup as the temporary upload test. The mock returns
	// a synthetic 500-round aggregate; no PC or board script is executed.
	if !isolatedPlan(t, "150s") {
		return
	}
	for _, chip := range []string{"K1", "K3"} {
		for _, mode := range []string{"reboot", "suspend", "unreviewed", "review-changed", "wrong-medium", "changed-medium", "slot", "wrong-project", "wrong-device", "changed-board", "changed-boot", "changed-usb"} {
			t.Run(chip+"/"+mode, func(t *testing.T) { testReleasePC(t, chip, mode) })
		}
	}
}

func testReleasePC(t *testing.T, chip, mode string) {
	ctx := t.Context()
	model := "spacemit k1-x MUSE-Pi-Pro board"
	disk, medium, check := emmcFixture, "emmc", "RBT-01"
	const script = "# @case.target pc\necho example"
	cfg := &planSimulation{mode: mode, chip: chip, rounds: 500, project: chip, pc: true, release: true, id: 23, code: "EXAMPLE_EMMC_0001", source: script, digest: fmt.Sprintf("%x", sha256.Sum256([]byte(script)))}
	if chip == "K3" {
		model, disk, medium, cfg.id, cfg.code = "SpacemiT K3 Pico-ITX", ufsFixture, "ufs", 24, "EXAMPLE_UFS_0001"
	}
	if mode == "suspend" {
		cfg.id, cfg.code, cfg.project, check, medium = 25, "EXAMPLE_WAKE_0001", "K3", "PWR-02", ""
	}
	if mode == "wrong-medium" {
		disk = map[string]string{"K1": ufsFixture, "K3": emmcFixture}[chip]
	}
	// The catalogue still reports effective=true. Release templates also
	// require review of the pinned script at preview and before dispatch.
	if mode == "unreviewed" || mode == "review-changed" {
		cfg.caseRead = func(name string, reply object) {
			if name == "getCase" && (mode == "unreviewed" || cfg.creates.Load() > 0) {
				child(reply, "caseInfo")["reviewStatus"] = 0
			}
		}
	}
	f := apiStation(t, false)
	f.mockADBTools(t)
	installReleaseFixture(t, f, model, cfg.code, cfg.digest)
	api := cfg.connect(t, f)
	a := stationapi.Attachment{Serial: f.a.serial(), Connection: f.a.id, Key: f.a.key()}
	f.fileClient(t, "adb")
	b := &uploadBoard{os: "debian", model: model, medium: disk, changeDisk: mode == "changed-medium"}
	f.s.config.ADB.Prepare = func(context.Context, stationadb.Device) (stationadb.Channel, error) { return b, nil }
	identify := f.s.config.ADB.Identify
	if mode == "changed-usb" {
		gen := f.s.config.ADB.Generation
		f.s.config.ADB.Generation = func(port string) stationusb.Instance {
			g := gen(port)
			if cfg.creates.Load() > 0 {
				g.Node++
			}
			return g
		}
	}
	f.s.config.ADB.Identify = func(ctx context.Context, port string) (stationadb.Device, error) {
		d, err := identify(ctx, port)
		d.Model = model
		if cfg.creates.Load() > 0 {
			if mode == "changed-board" {
				d.Model = map[string]string{"K1": "SpacemiT K3 Pico-ITX", "K3": "spacemit k1-x MUSE-Pi-Pro board"}[chip]
			}
			if mode == "changed-boot" {
				d.BootID = "11234567-0123-4567-8901-0123456789ab"
			}
		}
		return d, err
	}
	step := stationapi.CaseStep{Kind: "titanx", CaseID: fmt.Sprint(cfg.id), CaseCode: cfg.code, ScriptSHA: cfg.digest, Project: cfg.project, Rounds: cfg.rounds}
	if chip == "K1" && mode == "suspend" {
		for _, request := range []string{"example-direct", "case-000000000000000000000001-2"} {
			// Neither direct submission nor an invented parent ID grants
			// the native plan's project exception.
			_, err := api.Case(ctx, a, "run_team_test_case", object{"connection_id": a.Connection, "request_id": request,
				"case_id": json.Number(step.CaseID), "case_code": cfg.code, "project": cfg.project, "script_sha256": cfg.digest, "rounds": json.Number("500")})
			if err == nil || cfg.creates.Load() != 0 || cfg.starts.Load() != 0 {
				t.Fatal("direct request borrowed a project", request, err)
			}
		}
	}
	plan := stationapi.CasePlan{Name: "Example", Steps: []stationapi.CaseStep{{Kind: "check", Systems: []string{"debian"}, Channels: []string{"adb"}}, step}}
	args := object{"plan": plan, "connection_id": a.Connection, "action": "preview"}
	preview, err := api.Case(ctx, a, "run_test_plan", args)
	if mode == "unreviewed" {
		if err == nil || cfg.creates.Load() != 0 || cfg.starts.Load() != 0 || b.env.Load() != 0 {
			t.Fatal("effective but unreviewed release script accepted", err)
		}
		return
	}
	if err != nil || cfg.creates.Load() != 0 || b.env.Load() != 0 {
		t.Fatal("preview", err)
	}
	const request = "sample-personal-plan"
	args["action"], args["review"], args["request_id"] = "start", preview["review"], request
	start, err := api.Case(ctx, a, "run_test_plan", args)
	if err != nil {
		t.Fatal(err)
	}
	parent := waitPlanTask(t, api, a, request)
	rows, _ := child(parent, "result")["report"].([]any)
	if len(rows) != 2 || parent["id"] != start["task_id"] {
		t.Fatal(parent["state"], parent["error"])
	}
	r := rows[1].(object)
	if r["chip"] != chip || r["project"] != cfg.project || r["release_check"] != check || text(r, "required_medium") != medium {
		t.Fatalf("wrong dispatch evidence %v", r)
	}
	if mode == "wrong-medium" {
		if cfg.creates.Load() != 0 || cfg.starts.Load() != 0 || b.env.Load() != 1 || r["platform_created"] != false || parent["state"] != "failed" {
			t.Fatal("unverified root", r)
		}
		return
	}
	env := child(r, "environment")
	if cfg.creates.Load() != 1 || env["chip"] != chip || env["boot_id"] != sampleBoot || text(env, "medium") != medium || env["debian"] != true || fmt.Sprint(r["platform_task_id"]) != "91" {
		t.Fatal("missing platform evidence", parent["error"], r)
	}
	if mode != "reboot" && mode != "suspend" {
		if cfg.starts.Load() != 0 || parent["state"] == "completed" || r["completed_rounds"] != nil || r["platform_created"] == false {
			t.Fatal("stale after creation", r)
		}
		return
	}
	if parent["state"] != "completed" || cfg.starts.Load() != 1 || b.env.Load() != 2 || fmt.Sprint(r["completed_rounds"]) != "500" {
		t.Fatal("release run", parent["error"], r)
	}
	// A lost response is resolved with the same original request.
	again, err := api.GetTask(ctx, a, object{"request_id": request, "compact": false})
	if err != nil || child(again, "task")["id"] != parent["id"] || cfg.starts.Load() != 1 || cfg.creates.Load() != 1 {
		t.Fatal("did not read original plan")
	}
}
