package stationapi

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"

	"decklab/mcp-gateway/internal/stationcases"
	"decklab/mcp-gateway/internal/stationflash"
)

type CasePlan stationcases.StepPlan
type CaseStep = stationcases.PlanStep

func ParseCasePlan(input any) (CasePlan, error) {
	plan, err := stationcases.ParseStepPlan(input)
	if err != nil {
		return CasePlan{}, err
	}
	if err := CasePlan(plan).validateUploads(); err != nil {
		return CasePlan{}, err
	}
	for i, step := range plan.Steps {
		if step.Kind != "flash" {
			continue
		}
		if !stationflash.IsPhysicalDisk(step.Storage) || step.Verify == "" {
			return CasePlan{}, fmt.Errorf("第 %d 步，刷写需要明确指定物理盘和校验方式", i+1)
		}
		if _, e := stationflash.Intent(planFlashFields(step)); e != nil {
			return CasePlan{}, fmt.Errorf("第 %d 步，请检查已准备的镜像编号和校验方式", i+1)
		}
	}
	return CasePlan(plan), nil
}

func planFlashFields(step CaseStep) Object {
	m := Object{"mode": "full", "artifact_id": step.Artifact, "target_storage": step.Storage, "verify": step.Verify, "reset_after": true}
	if step.Firmware != "" {
		m["firmware_artifact_id"] = step.Firmware
	}
	if step.SkipEC {
		m["skip_ec"] = true
	}
	return m
}

func (plan CasePlan) Review(a Attachment) string {
	b, _ := json.Marshal([]any{a.Key, a.Serial, a.Connection, plan})
	digest := sha256.Sum256(b)
	return hex.EncodeToString(digest[:])
}

func (plan CasePlan) WritesDisk() bool {
	return slices.ContainsFunc(plan.Steps, func(s CaseStep) bool { return s.Kind == "flash" })
}
