package stationapi

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationcases"
)

func TestCompleteTemplateOptions(t *testing.T) {
	for _, chip := range []string{"K1", "K3"} {
		for _, suite := range []string{"daily", "version"} {
			m := Object{"id": "debian-release", "chip": chip, "suite": suite}
			if o, e := parseReleaseOptions(m); e != nil || !o.full() || o.rounds != 1 {
				t.Fatal(o, e)
			}
			m["auto_image"] = true
			if o, e := parseReleaseOptions(m); e != nil || !o.full() || !o.autoImage || o.rounds != 1 {
				t.Fatal(o, e)
			}
			for k, v := range (Object{"checks": []any{"SYS-08"}, "layer": "kernel", "rounds": json.Number("3"), "desktop_transport": "usb"}) {
				m[k] = v
				if _, e := parseReleaseOptions(m); e == nil {
					t.Fatal("unsolicited parameter", suite, k)
				}
				delete(m, k)
			}
		}
	}
}

func TestCompleteDailyTemplateRequiresSixIntactBatches(t *testing.T) {
	p := CasePlan{Name: "sample", Steps: []CaseStep{debianGate()}}
	var groups []stationcases.ReleaseGroup
	var selected []any
	for i, size := range []int{8, 7, 8, 10, 4, 9} {
		g := stationcases.ReleaseGroup{Suite: "board", Group: 101 + i, Layer: []string{"kernel", "kernel", "io", "system", "media", "desktop"}[i]}
		if i == 0 {
			g.Suite = "daily-batch"
		}
		var batch []int
		for range size {
			n := len(p.Steps) + 1
			code := fmt.Sprintf("EXAMPLE_%d", n)
			id := fmt.Sprintf("TX-%d", 100+n)
			s := CaseStep{Kind: "titanx", Project: "Debian", CaseID: strings.TrimPrefix(id, "TX-"), CaseCode: code, BoardSHA: strings.Repeat("b", 64), Rounds: 1}
			p.Steps = append(p.Steps, s)
			batch = append(batch, n)
			r := Object{"id": id, "step": json.Number(fmt.Sprint(n)), "project": "Debian"}
			if g.Layer == "desktop" {
				r["required_desktop"] = "gnome"
			}
			selected = append(selected, r)
			g.Checks = append(g.Checks, id)
		}
		groups = append(groups, g)
		p.TeamBatches = append(p.TeamBatches, batch)
	}
	view := stationcases.StationSelection{Full: groups, Layers: make([]stationcases.ReleaseLayer, 7), Batch: groups[0].Checks, Groups: map[string]int{"smoke": groups[0].Group}}
	for i, g := range groups[1:] {
		view.Layers[i+1] = stationcases.ReleaseLayer{Key: g.Layer, Group: g.Group, Checks: g.Checks}
	}
	cat := Object{"debian_release_full": true, "release_selection": view}
	cov := Object{"groups": groups, "selected": selected, "verify_case": false}
	for _, chip := range []string{"K1", "K3"} {
		o := releaseOptions{chip: chip, suite: "daily"}
		if _, err := ParseCasePlan(p); err != nil || !o.validFullPlan(p, cov, cat) {
			t.Fatalf("valid daily %s: %v", chip, err)
		}
		image := stationcases.PlanImage{TaskID: strings.Repeat("9", 24), Name: "daily.img", SHA256: strings.Repeat("e", 64)}
		linked, err := ParseCasePlan(p)
		if err != nil {
			t.Fatal(err)
		}
		linked.Steps[0].ImageTaskID = image.TaskID
		linked, err = ParseCasePlan(linked)
		if err != nil {
			t.Fatal(err)
		}
		auto := releaseOptions{chip: chip, suite: "daily", autoImage: true}
		cov["image"] = image
		if !auto.bindTemplateImage(&linked, cov) || !auto.validFullPlan(linked, cov, cat) {
			t.Fatal("automatic binding changed complete daily", chip)
		}
		delete(cov, "image")
		last := &p.Steps[len(p.Steps)-1]
		last.Rounds = 500
		if o.validFullPlan(p, cov, cat) {
			t.Fatal("extra rounds")
		}
		last.Rounds = 1
		p.TeamBatches[5][8]--
		if o.validFullPlan(p, cov, cat) {
			t.Fatal("shifted last member")
		}
		p.TeamBatches[5][8]++
		cov["groups"] = groups[:5]
		if o.validFullPlan(p, cov, cat) {
			t.Fatal("truncated inventory")
		}
		cov["groups"] = groups
		if o.validFullPlan(p, cov, Object{"release_selection": view}) {
			t.Fatal("unadvertised capability")
		}
	}
}
