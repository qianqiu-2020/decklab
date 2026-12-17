package stationaccess

import (
	"net/url"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// A debugger is a time-limited case grant. It has no terminal, review,
// general task submission or station administration capabilities.
const (
	CaseDebugRole = "debugger"
	CaseDebugMCP  = CaseScope + ":" + CaseDebugRole
)

type CaseDebug struct {
	Serial         string `json:"serial"`
	CaseCode       string `json:"case_code,omitempty"`
	PCScriptSHA256 string `json:"pc_script_sha256,omitempty"`
}

var debugCode = regexp.MustCompile("^[A-Za-z0-9_-]{1,100}$")
var debugDigest = regexp.MustCompile("^[a-f0-9]{64}$")

func ValidCaseSerial(serial string) bool {
	return serial != "" && utf8.ValidString(serial) && strings.TrimSpace(serial) == serial &&
		utf8.RuneCountInString(serial) <= 128 && !strings.ContainsFunc(serial, unicode.IsControl)
}

func (d CaseDebug) Valid() bool {
	return ValidCaseSerial(d.Serial) &&
		(d.CaseCode == "" || debugCode.MatchString(d.CaseCode)) &&
		(d.PCScriptSHA256 == "" || d.CaseCode != "" && debugDigest.MatchString(d.PCScriptSHA256))
}

func (d *CaseDebug) AllowsPC(code, digest string) bool {
	return d != nil && code != "" && d.CaseCode == code && digest != "" && digest == d.PCScriptSHA256
}

func CaseDebugTool(name string) bool {
	switch name {
	case "list_devices", "get_task", "get_team_test_case", "get_team_test_round", "run_team_test_case",
		"update_team_test_case", "submit_team_test_case_script":
		return true
	}
	return CaseTool(name)
}

func CaseDebugView(view string) bool {
	switch view {
	case "devices", "script", "verification":
		return true
	}
	return CaseView(view)
}

// Check at the Web boundary and again at the collector. Authoring is not a
// device operation. The board used for verification is resolved separately
// from an exact personal slot and serial, never through automatic scheduling.
func (d CaseDebug) Allows(path string, q url.Values, data map[string]any) bool {
	if !d.Valid() {
		return false
	}
	for _, v := range q {
		if len(v) != 1 {
			return false
		}
	}
	if data != nil {
		if len(q) != 0 {
			return false
		}
		switch path {
		case "task-start":
			return data["kind"] == "board-test" && data["source"] == "titanx" && data["serial"] == d.Serial &&
				data["key"] != nil && data["key"] != "" && data["connection_id"] != nil && data["connection_id"] != "" &&
				data["retry"] == nil && data["execution_lease"] == nil && (data["script_sha256"] == nil ||
				d.PCScriptSHA256 != "" && data["script_sha256"] == d.PCScriptSHA256)
		case "team-test-cases":
			switch data["action"] {
			case "create", "update":
				return true
			case "submit_script":
				return data["board_sn"] == d.Serial && (data["target"] == "board" ||
					data["target"] == "pc" && d.PCScriptSHA256 != "" && data["case_code"] == d.CaseCode)
			}
		}
		return false
	}
	if path != "team-test-cases" {
		return false
	}
	switch q.Get("view") {
	case "authoring":
		return CaseDebugView(q.Get("action")) && (!q.Has("source") || q.Get("source") == "personal")
	case "cases":
		if !q.Has("key") {
			return CaseRequest(q, nil)
		}
		fallthrough
	case "detail", "round":
		return q.Get("serial") == d.Serial && q.Get("key") != "" && q.Get("connection_id") != ""
	}
	return false
}
