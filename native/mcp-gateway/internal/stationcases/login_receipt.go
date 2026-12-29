package stationcases

import (
	"encoding/json"
	"fmt"
)

// MatchingVisualRelease compares the public receipt with the original
// claim. JSON replays can contain decoded numbers or in-memory integers.
func MatchingVisualRelease(serial string, claim, release object) bool {
	generation := func(v any) int64 {
		switch n := v.(type) {
		case int:
			return int64(n)
		case int64:
			return n
		case json.Number:
			return number(n)
		case float64:
			if float64(int64(n)) == n {
				return int64(n)
			}
		}
		return 0
	}
	g := generation(claim["generation"])
	return serial != "" && release["serial"] == serial && str(claim["id"]) != "" && release["id"] == claim["id"] &&
		g > 0 && generation(release["generation"]) == g
}

// VerifiedLoginResults checks the durable record before both the parent's
// next step and the worker's next login. The sign-in for a desktop case is
// a separate local step. A team verdict alone proves neither of them.
func VerifiedLoginResults(run object, caseID, profile, boot string) bool {
	rule := K1LoginRule(profile)
	b := LoginBinding{Profile: profile}
	nested := func(m object, key string) object { v, _ := m[key].(object); return v }
	usb := func(m object) bool {
		c := nested(m, "desktop_connection")
		return c["provider"] == "rdp" && c["transport"] == "usb" && c["boot_id"] == boot
	}
	env := nested(nested(run, "environment"), "observed")
	login := nested(run, "login")
	if !MatchingVisualRelease(str(nested(run, "board")["serial"]), nested(run, "lease"), nested(run, "released_lease")) {
		return false
	}
	if rule.Suite == "" || boot == "" || run["stage"] != b.Stage() || run["chip"] != "K1" || run["project"] != "K3" ||
		run["case_id"] != caseID || run["release_check"] != profile || run["desktop_transport"] != "usb" || !usb(run) ||
		env["chip"] != "K1" || env["debian"] != true || env["gnome"] != true ||
		login["executor"] != "GNOME" || login["boot_id"] != boot || login["desktop_cleanup_confirmed"] != true {
		return false
	}
	handoff := nested(login, "desktop_handoff")
	if rule.Action == "reject-password" {
		if login["desktop_handoff"] != nil {
			return false
		}
	} else if handoff["boot_id"] != boot || str(handoff["session"]) == "" {
		return false
	}
	def := nested(run, "team_case")
	steps, err := visualObjects(def["steps"])
	sha := str(run["visual_sha256"])
	pre := str(def["prerequisite"])
	if err != nil || sha == "" || def["visual_sha256"] != sha || caseID != "TX-"+fmt.Sprint(def["id"]) ||
		sha != VisualDigest(str(def["code"]), str(def["name"]), pre, steps) {
		return false
	}
	if rule.Suite == "pinyin" {
		if len(steps) != 10 || caseID != PinyinCheck || sha != pinyinReference.SHA {
			return false
		}
	} else if len(steps) != 1 || VisualProfile(pre) != profile {
		return false
	}
	count := len(steps)
	if rule.Suite != "login" {
		count++
	}
	cases, ce := visualObjects(run["cases"])
	results, re := visualObjects(run["results"])
	if ce != nil || re != nil || len(cases) != count || len(results) != count {
		return false
	}
	turns := make(map[string]bool)
	for i, c := range cases {
		r := results[i]
		turn := str(r["turn_id"])
		if c["custom"] == true || c["id"] != r["id"] || r["verdict"] != "PASS" || r["input_unconfirmed"] == true ||
			turn == "" || turns[turn] || str(nested(r, "screenshot")["id"]) == "" || !usb(r) {
			return false
		}
		turns[turn] = true
		if i == 0 {
			id := signIn
			if rule.Suite == "login" {
				id = caseID + "-1"
			}
			if c["session"] != "login" || c["login_action"] != rule.Action || c["id"] != id {
				return false
			}
			continue
		}
		if c["id"] != fmt.Sprintf("%s-%d", caseID, i) || c["session"] != "desktop" {
			return false
		}
		name := requiredMedia(profile)
		if str(c["fixture"]) != name || name == "" && run["media"] != nil {
			return false
		}
		if name != "" {
			media := nested(run, "media")
			expected := str(nested(media, "expected_sha256")[name])
			if media["state"] != "prepared" || media["boot_id"] != boot || str(media["session"]) == "" ||
				media["session"] != nested(login, "desktop_handoff")["session"] || !releaseHash.MatchString(expected) ||
				nested(media, "observed_sha256")[name] != expected || nested(media, "errors")[name] != nil ||
				name == "release-tone.ogg" && media["music_indexed"] != true {
				return false
			}
		}
	}
	return true
}

// A missing fixture in a truncated receipt is not a non-media case.
func requiredMedia(profile string) string {
	switch profile {
	case "GUI-18":
		return "release-image.png"
	case "GUI-19":
		return "release-document.pdf"
	case "GUI-20":
		return "release-video.mp4"
	case "GUI-21":
		return "release-tone.ogg"
	}
	return ""
}

// PinyinReceipts only counts the ten ordered business results. The local
// dedicated login uses a different executor and never counts as a keystroke.
func PinyinReceipts(run object) bool {
	// The callers verify the reviewed code and digest. All ten result IDs
	// must use the exact case number on that same run, including old runs.
	caseID := str(run["case_id"])
	if caseID != PinyinCheck && caseID != "TX-"+debianPinyin.ID {
		return false
	}
	cases, ce := visualObjects(run["cases"])
	results, re := visualObjects(run["results"])
	if ce != nil || re != nil || len(results) != len(cases) {
		return false
	}
	if run["stage"] == "team-login-desktop" {
		if len(cases) != 11 || cases[0]["session"] != "login" || cases[0]["login_action"] != "sign-in" ||
			cases[0]["id"] != signIn || cases[0]["id"] != results[0]["id"] || results[0]["verdict"] != "PASS" {
			return false
		}
		cases, results = cases[1:], results[1:]
	}
	if run["stage"] != "team-login-desktop" && run["stage"] != "team-desktop" || len(cases) != 10 {
		return false
	}
	for i, c := range cases {
		r := results[i]
		if c["id"] != fmt.Sprintf("%s-%d", caseID, i+1) || c["session"] != "desktop" || r["id"] != c["id"] ||
			r["verdict"] != "PASS" || r["input_unconfirmed"] == true || r["pinyin_input_confirmed"] != true {
			return false
		}
	}
	return true
}
