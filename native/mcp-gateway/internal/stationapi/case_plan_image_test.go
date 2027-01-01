package stationapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationcases"
)

func TestMCPPostFlashPreviewRequiresMatchingBoard(t *testing.T) {
	for _, chip := range []string{"K1", "K3"} {
		a := releaseBoardFixture(chip)
		flash := CaseStep{Kind: "flash", Artifact: strings.Repeat("a", 24), Storage: "mmc:2", SkipEC: true, Verify: "required"}
		check := debianGate()
		check.AfterFlash = true
		plan := CasePlan{Name: "Debian", Steps: []CaseStep{flash, check}}
		for _, echo := range []string{chip, "", "unknown", map[string]string{"K1": "K3", "K3": "K1"}[chip], "missing-gate"} {
			s := PlanSession(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gate := Object{"kind": "check", "after_flash": true, "chip": echo}
				if echo == "missing-gate" {
					gate["chip"] = chip
					delete(gate, "after_flash")
				}
				json.NewEncoder(w).Encode(Object{"key": a.Key, "serial": a.Serial, "connection_id": a.Connection,
					"writes_disk": true, "review": "preview", "steps": []Object{
						{"kind": "flash", "skip_ec": true, "verify": flash.Verify, "target_storage": flash.Storage, "image": Object{"id": flash.Artifact}}, gate}})
			}), true, "test")
			// A local client might have only the selected identity. Never
			// treat a known degraded or incomplete snapshot as absent.
			local := Attachment{Key: a.Key, Serial: a.Serial, Connection: a.Connection}
			degraded, incomplete := local, local
			degraded.registryDegraded = true
			incomplete.Row = Object{}
			for _, tt := range []struct {
				name  string
				board Attachment
				want  bool
			}{
				{"selected", a, echo == chip},
				{"local", local, echo == "K1" || echo == "K3"},
				{"degraded", degraded, false},
				{"incomplete", incomplete, false},
			} {
				_, err := s.Case(context.Background(), tt.board, "run_test_plan", Object{"plan": plan, "connection_id": a.Connection})
				if (err == nil) != tt.want {
					t.Fatalf("%s board %s, preview %q: %v", tt.name, chip, echo, err)
				}
			}
		}
	}
}

func TestPlanImageLiveReadback(t *testing.T) {
	const good = "ID=debian\r\nVERSION_ID=13\r\nBUILD_ID=2026.01\r\nIMAGE_VERSION=1.0.0\r\nKERNEL=6.12.1+generic\r\n"
	image := &stationcases.PlanImage{TaskID: strings.Repeat("2", 24), Name: "fixture.tar.gz", SHA256: strings.Repeat("a", 64),
		Kernel: "6.12.1+generic", VersionID: "13", ImageVersion: "1.0.0", BuildID: "2026.01"}
	r := planRun{review: PlanReview{image: image}, row: Object{}}
	if id, e := r.checkImageVersion(r.review.image, good); e != nil || id != "debian" || r.row["image_version_matched"] != true {
		t.Fatal(e, r.row)
	}
	for _, v := range []string{"debian", "kernel", "13", "1.0.0", "2026.01", "6.12.1+generic"} {
		r.row = Object{}
		bad := strings.Replace(good, v, "other", 1)
		if v == "kernel" {
			bad = good + "ID=debian\n"
		}
		if _, e := r.checkImageVersion(r.review.image, bad); e == nil || r.row["image_version_matched"] != nil {
			t.Fatal("accepted wrong or ambiguous output", bad)
		}
	}
	changed := *image
	changed.TaskID = strings.Repeat("4", 24)
	r.session = &Session{actor: "web", PlanImage: func(context.Context, Attachment) (*stationcases.PlanImage, error) { return &changed, nil }}
	r.ctx = t.Context()
	r.board = releaseBoardFixture("K1")
	gate := debianGate()
	gate.ImageTaskID = image.TaskID
	if _, e := r.confirmImage(gate); e != errPlanImageChanged {
		t.Fatal("stale receipt reached ADB")
	}
}

func TestPlanImageReply(t *testing.T) {
	task := strings.Repeat("1", 24)
	image := Object{"task_id": task, "sha256": strings.Repeat("2", 64), "name": "demo.zip", "firmware_sha256": strings.Repeat("3", 64), "case_id": recipeShell, "case_revision": json.Number("1")}
	i, e := DecodePlanImage(image)
	if e != nil {
		t.Fatal(e)
	}
	check := debianGate()
	check.ImageTaskID = task
	plan := CasePlan{Steps: []CaseStep{check, *i.VerifyStep()}}
	coverage := Object{"image": image, "verify_case": true}
	for _, setting := range []bool{false, true} {
		opt := releaseOptions{autoImage: setting}
		p := plan
		if opt.bindTemplateImage(&p, coverage) != setting || plan.Steps[0].ImageTaskID != task {
			t.Fatal("automatic pin or original plan changed")
		}
	}
	opt := releaseOptions{autoImage: true}
	if opt.bindTemplateImage(&plan, Object{"verify_case": false}) {
		t.Fatal("server omitted capability reply")
	}
	plan.Steps = plan.Steps[:1]
	if opt.bindTemplateImage(&plan, coverage) {
		t.Fatal("missing verifier")
	}
	plan.Steps = append(plan.Steps, *i.VerifyStep())
	plan.Steps[1].Revision++
	if opt.bindTemplateImage(&plan, coverage) {
		t.Fatal("unconfirmed script revision")
	}
	image["url"] = "https://example.test/a.tar.gz"
	if _, err := DecodePlanImage(image); err == nil {
		t.Fatal("unexpected receipt field")
	}
}

func TestPlanImageMountedRoot(t *testing.T) {
	const (
		ufs  = "/sys/devices/platform/example.ufshc/host0/target0:0:0/0:0:0:0/block/sda"
		usb  = "/sys/devices/platform/example/usb1/1-1/host1/target1:0:0/1:0:0:0/block/sdb"
		nvme = "/sys/devices/platform/example/nvme/nvme0/nvme0n1"
		mmc  = "/sys/devices/platform/example/mmc_host/mmc0/mmc0:0001/block/mmcblk0"
	)
	for _, test := range []struct {
		target string
		path   string
		ok     bool
	}{
		{"scsi:0", ufs, true}, {"mmc:2", mmc, true}, {"nvme:1", nvme, true}, {"usb:0", usb, true},
		{"scsi:0", nvme, false}, {"nvme:0", ufs, false}, {"mmc:2", ufs, false},
		{"scsi:0", usb, false}, {"usb:1", ufs, false}, {"mmc:2", mmc + "p2", false},
		{"nvme:0", "/sys/devices/virtual/block/dm-0", false}, {"nvme:0", "", false},
	} {
		r := planRun{review: PlanReview{image: &stationcases.PlanImage{SystemDisk: test.target}}, row: Object{}}
		if !strings.Contains(imageProbe(r.review.image), "findmnt") {
			t.Fatal("image without version metadata did not request the mounted root")
		}
		id, err := r.checkImageVersion(r.review.image, "ID=debian\nKERNEL=6.12\nROOT_DISK="+test.path+"\n")
		if test.ok != (err == nil && id == "debian") || (r.row["image_disk_matched"] == true) != test.ok || r.row["image_version_matched"] != nil {
			t.Errorf("target %s path %s: %v / %v", test.target, test.path, err, r.row)
		}
	}
}

func TestPostFlashCheckUsesTheActualChildOnly(t *testing.T) {
	image := stationcases.PlanImage{TaskID: strings.Repeat("3", 24), Name: "sample.img", SystemDisk: "scsi:0", SHA256: strings.Repeat("1", 64), FirmwareSHA256: strings.Repeat("2", 64)}
	last := Object{"kind": "flash", "state": "completed", "write_result": "completed", "target_storage": image.SystemDisk, "image": Object{"sha256": image.SHA256}, "firmware": Object{"sha256": image.FirmwareSHA256},
		"attempts": []Object{{"channel": "flash-preview", "task_id": strings.Repeat("0", 24)}, {"channel": "flash", "task_id": image.TaskID, "status": "completed"}}}
	s := &Session{actor: "web", PlanImage: func(context.Context, Attachment) (*stationcases.PlanImage, error) { return &image, nil }}
	gate := debianGate()
	gate.AfterFlash = true
	r := planRun{ctx: t.Context(), session: s, board: releaseBoardFixture("K3"), row: Object{}}
	r.report = []Object{last, r.row}
	if got, err := r.confirmImage(gate); err != nil || got != &image || r.row["image"] != got || r.review.image != nil {
		t.Fatal(got, err)
	}
	for _, field := range []*string{&image.TaskID, &image.SystemDisk, &image.SHA256, &image.FirmwareSHA256} {
		r.row = Object{}
		original := *field
		*field = strings.Repeat("a", len(original))
		if field == &image.SystemDisk {
			*field = "scsi:1"
		}
		if _, err := r.confirmImage(gate); err == nil || r.row["image"] != nil {
			t.Fatal("accepted changed child", image)
		}
		*field = original
	}
	delete(last, "attempts")
	if _, err := r.confirmImage(gate); err == nil {
		t.Fatal("no actual child")
	}
}

func TestPostFlashReviewChecksSealedInputsBeforeWriting(t *testing.T) {
	os := Object{"id": strings.Repeat("a", 24), "sha256": strings.Repeat("1", 64)}
	fw := Object{"id": strings.Repeat("b", 24), "sha256": strings.Repeat("2", 64)}
	review := Object{"image": os}
	plan := Object{"artifact": os}
	if !matchesImageInputs(review, plan) {
		t.Fatal("system-only")
	}
	review["firmware"] = fw
	if matchesImageInputs(review, plan) {
		t.Fatal("missing firmware")
	}
	system := Object{"label": "OS", "id": os["id"], "sha256": os["sha256"]}
	nor := Object{"label": "Firmware", "id": fw["id"], "sha256": fw["sha256"]}
	plan["image_type"] = "bundle"
	plan["components"] = []any{nor, system}
	if !matchesImageInputs(review, plan) {
		t.Fatal("paired")
	}
	for _, item := range []Object{nor, system} {
		for _, key := range []string{"label", "id", "sha256"} {
			v := item[key]
			item[key] = "changed"
			if matchesImageInputs(review, plan) {
				t.Fatal(key)
			}
			item[key] = v
		}
	}
	delete(review, "firmware")
	if matchesImageInputs(review, plan) {
		t.Fatal("unreviewed firmware")
	}
}
