package flashplan

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCardWire(t *testing.T) {
	dir := os.Getenv("DECKLAB_CARD_WIRE_OUTPUT")
	if dir == "" {
		t.Skip("optional fixture output from the workstation")
	}
	for _, scenario := range []string{"k1", "usb", "sd", "cli-usb", "cli-sd", "raw"} {
		t.Run(scenario, func(t *testing.T) {
			var dev *scratchCard
			var sample RemovableRequest
			for _, operation := range []string{"media-inventory", "media-plan", "media-execute"} {
				b, err := os.ReadFile(filepath.Join(dir, scenario+"-"+operation+".json"))
				if err != nil {
					t.Fatal(err)
				}
				dec := json.NewDecoder(bytes.NewReader(b))
				dec.DisallowUnknownFields()
				var req RemovableRequest
				if err = dec.Decode(&req); err != nil {
					t.Fatal(err)
				}
				if err = ValidateRequest(req.Request); err != nil {
					t.Fatal(err)
				}
				if operation == "media-inventory" {
					slot := "sd"
					if strings.Contains(scenario, "usb") {
						slot = "usb2"
					}
					chip := req.Profile.ChipFamily
					path := makeTar(t, cardSample(chip), true)
					if scenario == "raw" {
						path = rawCardFixture(t, chip)
					}
					sample, dev = cardFixture(t, chip, path, slot, 8<<30)
				} else {
					if req.Artifact == nil || req.Workspace == "" || req.TargetStorage != sample.TargetStorage || req.MediaID == "" {
						t.Fatal("missing binding", operation)
					}
					req.Artifact, req.Workspace, req.MediaID = sample.Artifact, sample.Workspace, sample.MediaID
					if operation == "media-execute" {
						if req.CardPlan == nil || req.CardPlan.Verify != sample.CardPlan.Verify || req.CardPlan.Mode != sample.CardPlan.Mode || req.CardPlan.Disk.Storage != sample.CardPlan.Disk.Storage {
							t.Fatal("wrong receipt")
						}
						req.CardPlan = sample.CardPlan
					}
				}
				res, e := RunRemovable(operation, req, dev, nil)
				if e != nil {
					t.Fatal(operation, e)
				}
				if operation == "media-plan" {
					sample.CardPlan = res["plan"].(*cardPlan)
				}
				if operation == "media-execute" {
					if req.Verify == "none" {
						if dev.hashes != 0 || res["verify_result"] != "not-requested" || res["verified_bytes"] != int64(0) {
							t.Fatal("unexpected readback")
						}
					} else if dev.hashes == 0 || res["verify_result"] != "verified" {
						t.Fatal("incomplete")
					}
				}
			}
		})
	}
}
