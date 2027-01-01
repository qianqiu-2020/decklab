package stationcases

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The installed package supplies the mapping. Only the view below crosses the
// API. Room-only checks never acquire a board or host script by their name.
type layerBundle struct {
	Rounds map[string]int `json:"rounds"`
	Groups map[string]int `json:"groups"`
	Layers []struct {
		Key   string `json:"key"`
		Title string `json:"title"`
		Group int    `json:"group_id"`
		Board []struct {
			Check string           `json:"check"`
			Ref   ReleaseReference `json:"ref"`
		} `json:"board"`
		Daily   []string `json:"daily,omitempty"`
		Station []string `json:"station"`
	} `json:"layers"`
	BatchTitles []string `json:"batch_titles"`
	System      []struct {
		Title string           `json:"title"`
		Ref   ReleaseReference `json:"ref"`
	} `json:"system"`
}

type ReleaseLayer struct {
	Key     string   `json:"key"`
	Title   string   `json:"title"`
	Group   int      `json:"group_id,omitempty"`
	Checks  []string `json:"checks,omitempty"`
	Daily   []string `json:"daily,omitempty"`
	Station []string `json:"station,omitempty"`
}

// StationSelection is an inventory, not a statement that the current
// personal device, system, media, login or project has passed admission.
type StationSelection struct {
	Full   []ReleaseGroup `json:"full,omitempty"`
	Rounds map[string]int `json:"rounds"`
	Groups map[string]int `json:"groups"`
	Layers []ReleaseLayer `json:"layers"`
	Batch  []string       `json:"batch"`
	System []string       `json:"system"`
}

func (idx *ReleaseIndex) Selection() *StationSelection {
	if idx == nil {
		return nil
	}
	return idx.selection
}

func stationLabel(s string) bool {
	return strings.TrimSpace(s) != "" && utf8.RuneCountInString(s) <= 140 && !strings.Contains(s, "://") && !strings.ContainsFunc(s, func(r rune) bool { return !unicode.IsPrint(r) })
}

func (idx *ReleaseIndex) withLayers(b *layerBundle, ids, codes map[string]bool) bool {
	keys := []string{"delivery", "kernel", "io", "system", "media", "desktop", "power"}
	suites := map[string][]string{"system": {"system"}, "power": {"aging"}, "desktop": {"setup", "login", "desktop-basics", "desktop", "pinyin", "applications", "appearance", "sound", "camera", "video-site"}}
	if len(b.Layers) != len(keys) || len(b.BatchTitles) != 5 || len(b.System) != 2 {
		return false
	}
	// Lab rounds are informational. Never turn them into template steps.
	if len(b.Rounds) != 3 || b.Rounds["aging"] != 500 {
		return false
	}
	for _, key := range []string{"RBT-01", "PWR-02"} {
		if n := b.Rounds[key]; n < 1 || n >= b.Rounds["aging"] {
			return false
		}
	}
	const maxID = 999999999999999
	groups := map[int]bool{}
	claim := func(id int) bool {
		if id <= 0 || id > maxID || groups[id] {
			return false
		}
		groups[id] = true
		return true
	}
	if !claim(b.Groups["smoke"]) {
		return false
	}
	for _, suite := range suites {
		for _, name := range suite {
			if name != "video-site" && !claim(b.Groups[name]) {
				return false
			}
		}
	}
	if len(groups) != len(b.Groups) {
		return false
	}
	validate := func(pin ReleaseReference, target string) bool {
		key := strings.ToLower(pin.Code)
		if pin.Target != target || !releaseRefID.MatchString(pin.ID) || !releaseCode.MatchString(pin.Code) ||
			!releaseHash.MatchString(pin.SHA) || ids[pin.ID] || codes[key] {
			return false
		}
		ids[pin.ID], codes[key] = true, true
		return true
	}
	// Build a copy. A bad reference late in the last group must not
	// expose any of the previous groups or alter the original catalogue.
	checks := slices.Clone(idx.Checks)
	pending := map[string]int{}
	for i, c := range checks {
		if c.Mode == "board" {
			pending[c.ID] = i
		}
	}
	view := &StationSelection{Groups: b.Groups, Rounds: b.Rounds, Batch: []string{"SYS-08", "SYS-09", "SYS-11"}}
	short := map[string][]string{"kernel": {"SYS-08", "SYS-09", "SYS-11", "TX-" + idx.batch[6].ID, "TX-" + idx.batch[7].ID},
		"media": {"TX-" + idx.batch[3].ID, "TX-" + idx.batch[4].ID, "TX-" + idx.batch[5].ID}}
	// Preserve the desktop requirement even if an input accidentally moves a
	// package or service check into the generic system group. IDs here are
	// the OS catalogue's checks, independent of platform group numbers.
	desktop := []string{"PKG-05", "SVC-01", "SVC-02", "USR-02", "DSK-01", "DSK-02", "DSK-03", "APP-01", "APP-02"}
	for i, raw := range b.Layers {
		if raw.Key != keys[i] || !stationLabel(raw.Title) || !slices.Equal(raw.Station, suites[raw.Key]) || !slices.Equal(raw.Daily, short[raw.Key]) {
			return false
		}
		row := ReleaseLayer{Key: raw.Key, Title: raw.Title, Group: raw.Group, Daily: raw.Daily, Station: raw.Station}
		if raw.Key == "delivery" || raw.Key == "power" {
			if raw.Group != 0 || raw.Board != nil {
				return false
			}
		} else if !claim(raw.Group) || len(raw.Board) == 0 || len(raw.Board) > 16 {
			return false
		}
		for _, entry := range raw.Board {
			pos, ok := pending[entry.Check]
			if !ok || !validate(entry.Ref, "board") {
				return false
			}
			delete(pending, entry.Check)
			checks[pos].Both = &entry.Ref
			checks[pos].layer = raw.Key
			row.Checks = append(row.Checks, entry.Check)
		}
		if row.Key == "desktop" && !slices.Equal(row.Checks, desktop) {
			return false
		}
		view.Layers = append(view.Layers, row)
	}
	if len(pending) != 0 {
		return false
	}
	for i, title := range b.BatchTitles {
		if !stationLabel(title) {
			return false
		}
		id := "TX-" + idx.batch[i+3].ID
		view.Batch = append(view.Batch, id)
		// The extra five pins become available only within the validated batch.
		checks = append(checks, ReleaseCheck{ID: id, Title: title, Mode: "batch"})
	}
	for i, entry := range b.System {
		if !stationLabel(entry.Title) || !validate(entry.Ref, []string{"board", "pc"}[i]) {
			return false
		}
		id := "TX-" + entry.Ref.ID
		view.System = append(view.System, id)
		checks = append(checks, ReleaseCheck{ID: id, Title: entry.Title, Mode: "system", K3: &entry.Ref})
	}
	idx.Checks, idx.selection = checks, view
	return true
}

func BatchBoard(model string) bool {
	m := strings.ToLower(strings.Join(strings.Fields(model), " "))
	return ReleaseBoard(model, "K1") || m == "spacemit k3 pico-itx" || m == "spacemit k3 com260 ifx"
}

// ForSelection gives template construction the exact same ordered pins as
// ForBatch. Preview and start still independently verify the actual steps.
func (idx *ReleaseIndex) ForSelection(suite, layer, model string) (*ReleaseIndex, []string, error) {
	view := idx.Selection()
	if view == nil || !BatchBoard(model) {
		return nil, nil, ErrReleaseIndex
	}
	switch suite {
	case "board":
		for _, row := range view.Layers {
			if row.Key == layer && len(row.Checks) > 0 {
				return idx, slices.Clone(row.Checks), nil
			}
		}
	case "daily-batch":
		return idx.batchIndex(), slices.Clone(view.Batch), nil
	case "system":
		if BoardChip(model) == "K3" {
			return idx, slices.Clone(view.System), nil
		}
	}
	return nil, nil, ErrReleaseIndex
}

// A separate system supplement belongs to K3. Board scripts are reviewed
// only for the concrete board models, including a single edited plan step.
func (idx *ReleaseIndex) requiresBoard(check string) bool {
	if idx != nil {
		for _, row := range idx.Checks {
			if row.ID == check && (row.layer != "" || row.Mode == "system") {
				return true
			}
		}
	}
	return false
}

func (idx *ReleaseIndex) MatchesBoard(check, model string) bool {
	return !idx.requiresBoard(check) || BatchBoard(model)
}

func (idx *ReleaseIndex) DesktopBoard(check string) bool {
	if idx != nil {
		for _, row := range idx.Checks {
			if row.ID == check {
				return row.layer == "desktop"
			}
		}
	}
	return false
}
