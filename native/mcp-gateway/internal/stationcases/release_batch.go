package stationcases

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
)

// A supplemental list is optional. Its first three references are anchors:
// an upgrade must not silently extend a different, locally edited catalogue.
func (idx *ReleaseIndex) attachBatch(doc object) {
	idx.batch = nil
	data, err := json.Marshal(doc)
	if err != nil {
		return
	}
	var bundle struct {
		Version int                `json:"version"`
		Pins    []ReleaseReference `json:"pins"`
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if d.Decode(&bundle) != nil || bundle.Version != 1 || len(bundle.Pins) != 8 {
		return
	}
	ids, codes := map[string]bool{}, map[string]bool{}
	base := map[string]*ReleaseReference{}
	for _, c := range idx.Checks {
		base[c.ID] = c.Both
		for _, r := range []*ReleaseReference{c.K1, c.K3, c.Both} {
			if r != nil {
				ids[r.ID], codes[strings.ToLower(r.Code)] = true, true
			}
		}
	}
	anchors := []string{"SYS-08", "SYS-09", "SYS-11"}
	group := map[string]bool{}
	for i, ref := range bundle.Pins {
		if ref.Target != "board" || !releaseRefID.MatchString(ref.ID) || !releaseCode.MatchString(ref.Code) || !releaseHash.MatchString(ref.SHA) {
			return
		}
		key := strings.ToLower(ref.Code)
		if group[key] {
			return
		}
		group[key] = true
		if i < len(anchors) {
			if anchor := base[anchors[i]]; anchor == nil || *anchor != ref {
				return
			}
			continue
		}
		if ids[ref.ID] || codes[key] {
			return
		}
		ids[ref.ID], codes[key] = true, true
	}
	idx.batch = bundle.Pins
}

func (idx *ReleaseIndex) HasBatch() bool { return idx != nil && len(idx.batch) == 8 }

// ForBatch returns a scoped copy only for the reviewed Debian group. It
// never changes template coverage, single dispatch or a later group.
func (idx *ReleaseIndex) ForBatch(p StepPlan, batch int, model string) (*ReleaseIndex, error) {
	if batch == 0 || !idx.HasBatch() {
		return idx, nil
	}
	if batch < 1 || batch > len(p.TeamBatches) {
		return nil, ErrReleaseIndex
	}
	group := p.TeamBatches[batch-1]
	extra := false
	for _, n := range group {
		if n < 1 || n > len(p.Steps) {
			return nil, ErrReleaseIndex
		}
		step := p.Steps[n-1]
		for _, ref := range idx.batch[3:] {
			if step.CaseID == ref.ID || strings.EqualFold(step.CaseCode, ref.Code) {
				extra = true
			}
		}
	}
	if !extra {
		return idx, nil
	}
	m := strings.ToLower(strings.Join(strings.Fields(model), " "))
	if len(group) != len(idx.batch) || DebianCheck(p.Steps, group[0]-1) < 0 ||
		!ReleaseBoard(model, "K1") && m != "spacemit k3 pico-itx" && m != "spacemit k3 com260 ifx" {
		return nil, ErrReleaseIndex
	}
	out := *idx
	out.Checks = slices.Clone(idx.Checks)
	for i, ref := range idx.batch {
		step := p.Steps[group[i]-1]
		if step.Kind != "titanx" || step.CaseID != ref.ID || step.CaseCode != ref.Code || step.BoardSHA != ref.SHA || step.Rounds != 1 || step.Project != "Debian" {
			return nil, ErrReleaseIndex
		}
		if i >= 3 {
			out.Checks = append(out.Checks, ReleaseCheck{ID: "TX-" + ref.ID, Mode: "titanx", Both: &idx.batch[i], batchOnly: true})
		}
	}
	return &out, nil
}

// Only the approved K1 aliases may differ between the probe and device tree.
func SameBatchModel(expected, actual string) bool {
	return ReleaseBoard(expected, "K1") && ReleaseBoard(actual, "K1") ||
		strings.EqualFold(strings.Join(strings.Fields(expected), " "), strings.Join(strings.Fields(actual), " "))
}
