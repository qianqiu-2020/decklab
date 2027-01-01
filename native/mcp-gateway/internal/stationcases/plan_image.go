package stationcases

import (
	"reflect"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// PlanImage is the public projection of a board's last system write.
// It contains no paths, URLs, commands or authorization from the writer.
type PlanImage struct {
	TaskID         string `json:"task_id"`
	Name           string `json:"name"`
	SHA256         string `json:"sha256"`
	FirmwareSHA256 string `json:"firmware_sha256,omitempty"`
	SystemDisk     string `json:"system_disk,omitempty"`
	VersionID      string `json:"version_id,omitempty"`
	BuildID        string `json:"build_id,omitempty"`
	ImageVersion   string `json:"image_version,omitempty"`
	Kernel         string `json:"kernel,omitempty"`
	CaseID         string `json:"case_id,omitempty"`
	Revision       int64  `json:"case_revision,omitempty"`
}

var imageTaskID = regexp.MustCompile(`^[a-f0-9]{24}$`)
var imageDisk = regexp.MustCompile(`^(mmc|scsi|nvme|usb):[0-3]$`)
var imageField = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:+~-]{0,100}$`)

func (v PlanImage) Valid() bool {
	if v.SystemDisk != "" && !imageDisk.MatchString(v.SystemDisk) || !imageTaskID.MatchString(v.TaskID) || !revisionHash.MatchString(v.SHA256) ||
		v.FirmwareSHA256 != "" && !revisionHash.MatchString(v.FirmwareSHA256) ||
		len(v.Name) > 512 || strings.TrimSpace(v.Name) == "" || strings.ContainsAny(v.Name, `/\?#`) || strings.ContainsFunc(v.Name, unicode.IsControl) {
		return false
	}
	for _, s := range []string{v.Kernel, v.VersionID, v.BuildID, v.ImageVersion} {
		if s != "" && !imageField.MatchString(s) {
			return false
		}
	}
	return v.CaseID == "" && v.Revision == 0 || v.FirmwareSHA256 != "" && IsShellReference(v.CaseID) && v.Revision > 0
}

func (v PlanImage) VerifyStep() *PlanStep {
	if v.CaseID == "" {
		return nil
	}
	return &PlanStep{Kind: "shell", CaseID: v.CaseID, Revision: v.Revision, Channels: []string{"adb"}, ImageTaskID: v.TaskID}
}

// Check the exact receipt and its optional saved verifier at both review
// and admission. A changed revision must not silently remove verification.
func (v *PlanImage) Matches(steps []PlanStep) bool {
	if v == nil || len(steps) == 0 || steps[0].ImageTaskID != v.TaskID || !steps[0].validImageRef(0, v.TaskID) {
		return false
	}
	expected := v.VerifyStep()
	if expected != nil && (len(steps) < 2 || !reflect.DeepEqual(steps[1], *expected)) {
		return false
	}
	for _, step := range steps[1:] {
		if step.ImageTaskID != "" && !reflect.DeepEqual(&step, expected) {
			return false
		}
	}
	return true
}

func (s PlanStep) validImageRef(index int, first string) bool {
	if s.ImageTaskID == "" {
		return true
	}
	if !imageTaskID.MatchString(s.ImageTaskID) || first != s.ImageTaskID || !slices.Equal(s.Channels, []string{"adb"}) {
		return false
	}
	if index == 0 {
		return s.Kind == "check" && slices.Equal(s.Systems, []string{"debian"})
	}
	return s.Kind == "shell" && len(s.Systems) == 0 && s.Retries == 0 && s.Wait == 0
}

// SetVersions keeps only unambiguous, directly observable values. A file
// name, module directory or second kernel is not proof of the running ABI.
// A conflicting OS in a written partition makes the binding ambiguous.
func (v *PlanImage) SetVersions(contents []map[string]any) bool {
	values := map[string]string{}
	collect := func(k string, val any) {
		s, _ := val.(string)
		if s == "" {
			return
		}
		if old, ok := values[k]; !imageField.MatchString(s) || ok && old != s {
			s = ""
		}
		values[k] = s
	}
	inspect := func(row map[string]any) bool {
		os, _ := row["os"].(map[string]any)
		if id, _ := os["id"].(string); id != "" {
			if !strings.EqualFold(id, "debian") {
				return false
			}
			for _, k := range []string{"version_id", "build_id", "image_version"} {
				collect(k, os[k])
			}
		}
		kernels, _ := row["kernels"].([]any)
		for _, raw := range kernels {
			k, _ := raw.(map[string]any)
			if k["source"] == "kernel-banner" {
				collect("kernel", k["release"])
			}
		}
		return true
	}
	for _, row := range contents {
		if !inspect(row) {
			return false
		}
		// Whole disk images have per-partition os-release and kernel data.
		parts, _ := row["partitions"].([]any)
		for _, part := range parts {
			p, _ := part.(map[string]any)
			if !inspect(p) {
				return false
			}
		}
	}
	v.Kernel, v.VersionID, v.BuildID, v.ImageVersion = values["kernel"], values["version_id"], values["build_id"], values["image_version"]
	return true
}
