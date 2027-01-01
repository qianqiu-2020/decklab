package stationcases

import (
	"bytes"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ReleaseIndex contains pinned references and coverage, never a command, URL,
// account, disk, or authorization. It ships alongside the reviewed visual
// definitions so a station without release inputs remains usable as before.
type ReleaseIndex struct {
	// Optional bundled pins, never read from user-supplied plan JSON.
	selection    *StationSelection
	batch        []ReleaseReference
	setup        []visualPin
	login        map[string]visualPin
	desktop      map[string]visualPin
	debianGroups map[string]bool
	ID           string         `json:"id"`
	Version      int            `json:"version"`
	Checks       []ReleaseCheck `json:"checks"`
}

type ReleaseCheck struct {
	layer        string
	batchOnly    bool
	ID           string            `json:"id"`
	Title        string            `json:"title"`
	InputProof   string            `json:"input_proof,omitempty"`
	DesktopProbe string            `json:"desktop_probe,omitempty"`
	Mode         string            `json:"mode"`
	K1           *ReleaseReference `json:"k1,omitempty"`
	K3           *ReleaseReference `json:"k3,omitempty"`
	Both         *ReleaseReference `json:"both,omitempty"`
}

type ReleaseReference struct {
	ID     string `json:"id"`
	Code   string `json:"code"`
	SHA    string `json:"sha256"`
	Target string `json:"target"`
}

func (r ReleaseCheck) Reference(chip string) *ReleaseReference {
	if chip == "K1" && r.K1 != nil {
		return r.K1
	}
	if chip == "K3" && r.K3 != nil {
		return r.K3
	}
	return r.Both
}

var (
	releaseCheckID  = regexp.MustCompile(`^[A-Z]{2,8}-[0-9]{2,3}$`)
	releaseCode     = regexp.MustCompile(`^[A-Za-z0-9_-]{1,100}$`)
	releaseRefID    = regexp.MustCompile(`^[1-9][0-9]{0,14}$`)
	releaseHash     = regexp.MustCompile(`^[a-f0-9]{64}$`)
	ErrReleaseIndex = errors.New("请核对工位安装的 Debian 发版用例索引和图形用例目录")
)

// Require unambiguous pins and stages. A mismatched input must disable
// templating, without preventing ordinary local or graphical case runs.
func ParseReleaseIndex(raw any, profiles []object) (*ReleaseIndex, error) {
	data, err := json.Marshal(raw)
	var index ReleaseIndex
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err != nil || d.Decode(&index) != nil || index.ID != "debian-release" || index.Version != 1 || len(index.Checks) > 256 {
		return nil, ErrReleaseIndex
	}
	gui := map[string]object{}
	for _, p := range profiles {
		if p["custom"] != true {
			id := str(p["id"])
			if id == "" || gui[id] != nil {
				return nil, ErrReleaseIndex
			}
			gui[id] = p
		}
	}
	checks, ids, codes := map[string]ReleaseCheck{}, map[string]bool{}, map[string]bool{}
	extended := 0
	for _, c := range index.Checks {
		if !releaseCheckID.MatchString(c.ID) || checks[c.ID].ID != "" || strings.TrimSpace(c.Title) == "" || utf8.RuneCountInString(c.Title) > 140 || strings.Contains(c.Title, "://") || strings.ContainsFunc(c.Title, func(r rune) bool { return !unicode.IsPrint(r) }) || !slices.Contains([]string{"host", "board", "serial", "flash", "reboot", "decklab", "manual", "titanx", "login", "setup", "desktop"}, c.Mode) || c.Both != nil && (c.K1 != nil || c.K3 != nil) {
			return nil, ErrReleaseIndex
		}
		checks[c.ID] = c
		graphical := strings.HasPrefix(c.ID, "GUI-")
		if !c.validDesktop(gui[c.ID]) {
			return nil, ErrReleaseIndex
		}
		if c.DesktopSuite() != "" {
			extended++
		}
		if c.InputProof != "" && (!graphical || c.Mode != "desktop" || (c.Both != nil && !basicDesktop(c.ID)) || c.K1 != nil || c.K3 != nil ||
			gui[c.ID]["desktop"] != "interact" || c.InputProof != "open-window" && c.InputProof != "edit-document") {
			return nil, ErrReleaseIndex
		}
		if graphical {
			p := gui[c.ID]
			delete(gui, c.ID)
			if c.ID == "GUI-07" && c.InputProof != "open-window" || c.ID == "GUI-14" && c.InputProof != "edit-document" {
				return nil, ErrReleaseIndex
			}
			if p == nil || p["title"] != c.Title || p["camera_test_card"] == true && c.Mode != "manual" || p["camera_test_card"] != true && p["session"] != c.Mode {
				return nil, ErrReleaseIndex
			}
		} else if c.Mode == "login" || c.Mode == "setup" || c.Mode == "desktop" {
			return nil, ErrReleaseIndex
		}
		for _, v := range []*ReleaseReference{c.K1, c.K3, c.Both} {
			if v == nil {
				continue
			}
			if !releaseRefID.MatchString(v.ID) || !releaseCode.MatchString(v.Code) || !releaseHash.MatchString(v.SHA) || ids[v.ID] || codes[v.Code] || !(graphical && v.Target == "desktop" || c.Mode == "titanx" && v.Target == "board" || c.Mode == "reboot" && v.Target == "pc") {
				return nil, ErrReleaseIndex
			}
			ids[v.ID], codes[v.Code] = true, true
		}
	}
	if len(gui) != 0 || extended != 0 && extended != len(probeNames)+3 {
		return nil, ErrReleaseIndex
	}
	for _, id := range []string{"SYS-08", "SYS-09", "SYS-11", "RBT-01", "PWR-02"} {
		c := checks[id]
		if strings.HasPrefix(id, "SYS-") && (c.Mode != "titanx" || c.Both == nil) || id == "RBT-01" && (c.Mode != "reboot" || c.K1 == nil || c.K3 == nil) || id == "PWR-02" && (c.Mode != "reboot" || c.Both == nil) {
			return nil, ErrReleaseIndex
		}
	}
	return &index, nil
}
