package stationrelease

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Note is display-only. No version, link or digest from the history can
// participate in resolving a package or authorizing installation.
type Note struct {
	Version string `json:"version"`
	Date    string `json:"date,omitempty"`
	Notes   string `json:"notes"`
}

const MaxChangelog = 512 << 10

func parts(v string) [3]int {
	var p [3]int
	for i, part := range strings.Split(v, ".") {
		p[i], _ = strconv.Atoi(part)
	}
	return p
}

func Newer(candidate, installed string) bool {
	if !ValidVersion(candidate) || !ValidVersion(installed) {
		return false
	}
	a, b := parts(candidate), parts(installed)
	return slices.Compare(a[:], b[:]) > 0
}

// A patch immediately following the installed version has no intervening notes.
func Adjacent(from, to string) bool {
	if !ValidVersion(from) || !ValidVersion(to) {
		return false
	}
	a, b := parts(from), parts(to)
	return a[0] == b[0] && a[1] == b[1] && b[2] == a[2]+1
}

var (
	heading   = regexp.MustCompile(`(?m)^## (.+)$`)
	dated     = regexp.MustCompile(`^\[([0-9.]+)\] - (\d{4}-\d\d-\d\d)$`)
	reference = regexp.MustCompile(`(?m)^\[[^\]\n]+\]:[ \t]+https?://`)
)

// Changelog returns dated sections in (from, to]. Use release headings,
// not the assumption that every intervening patch number was published.
func Changelog(raw, from, to string) ([]Note, bool) {
	if !Newer(to, from) || len(raw) > MaxChangelog || !utf8.ValidString(raw) {
		return nil, false
	}
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	if i := reference.FindStringIndex(raw); i != nil {
		raw = raw[:i[0]]
	}
	sections := heading.FindAllStringSubmatchIndex(raw, -1)
	var notes []Note
	seen := make(map[string]bool)
	ok := true
	for i, at := range sections {
		h := raw[at[2]:at[3]]
		if h == "[Unreleased]" {
			continue
		}
		m := dated.FindStringSubmatch(h)
		if m == nil || !ValidVersion(m[1]) {
			ok = false
			continue
		}
		v := m[1]
		if Newer(from, v) || Newer(v, to) {
			continue
		}
		end := len(raw)
		if i+1 < len(sections) {
			end = sections[i+1][0]
		}
		body := strings.TrimSpace(raw[at[1]:end])
		if _, err := time.Parse(time.DateOnly, m[2]); err != nil || seen[v] || body == "" {
			ok = false
			continue
		}
		seen[v] = true
		if Newer(v, from) {
			notes = append(notes, Note{v, m[2], body})
		}
	}
	slices.SortFunc(notes, func(a, b Note) int {
		x, y := parts(a.Version), parts(b.Version)
		return slices.Compare(y[:], x[:])
	})
	return notes, ok && seen[from] && seen[to]
}

func (r *Release) changelog(ctx context.Context) string {
	if r.Internal() {
		data, err := r.manifest(ctx, r.base+"/v"+r.Version+"/changelog.json")
		if err != nil || data["version"] != r.Version || data["schema"] != json.Number("1") {
			return ""
		}
		text, _ := data["changelog"].(string)
		return text
	}
	// Pin to the checked tag. Do not use download URLs from the document.
	data, err := r.manifest(ctx, strings.TrimSuffix(githubTags, "releases/tags/v")+"contents/CHANGELOG.md?ref=v"+r.Version)
	if err != nil || data["type"] != "file" || data["path"] != "CHANGELOG.md" || data["encoding"] != "base64" {
		return ""
	}
	body, _ := data["content"].(string)
	raw, err := base64.StdEncoding.DecodeString(body)
	if err != nil {
		return ""
	}
	return string(raw)
}

// History is opt-in. Background checks and installation never wait on notes.
func (r *Release) History(ctx context.Context, from string) ([]Note, bool) {
	if !Newer(r.Version, from) {
		return nil, false
	}
	notes := []Note{{Version: r.Version, Notes: r.Notes}}
	if Adjacent(from, r.Version) && r.Notes != "" {
		return notes, true
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	history, complete := Changelog(r.changelog(ctx), from, r.Version)
	if len(history) > 0 && history[0].Version == r.Version {
		return history, complete
	}
	// Older internal channels publish only immutable per-release manifests.
	// Bound work even when the channel is broken or the version gap is huge.
	a, b := parts(from), parts(r.Version)
	if !r.Internal() || a[0] != b[0] || a[1] != b[1] {
		return notes, false
	}
	ok := r.Notes != ""
	total := len(r.Notes)
	for patch := b[2] - 1; patch > a[2]; patch-- {
		if ctx.Err() != nil || b[2]-patch > 16 {
			return notes, false
		}
		v := fmt.Sprintf("%d.%d.%d", a[0], a[1], patch)
		m, err := r.manifest(ctx, r.base+"/v"+v+"/release.json")
		body, _ := m["notes"].(string)
		body = strings.TrimSpace(body)
		if err != nil || m["schema"] != json.Number("1") || m["edition"] != "internal" || m["version"] != v || body == "" || utf8.RuneCountInString(body) > 24000 {
			ok = false
			continue
		}
		total += len(body)
		if total > MaxChangelog {
			return notes, false
		}
		notes = append(notes, Note{Version: v, Notes: body})
	}
	return notes, ok
}
