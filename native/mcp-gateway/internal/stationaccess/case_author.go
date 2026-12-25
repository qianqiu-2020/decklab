package stationaccess

import "net/url"

// Case authorship is a separate permission, never a device role. In
// particular, a grant for every board does not include publishing cases.
const (
	CaseScope = "team-cases"
	CaseRole  = "author"
	CaseMCP   = CaseScope + ":" + CaseRole
	CaseTTL   = 3600
)

func CaseTool(name string) bool {
	switch name {
	case "list_team_test_cases", "get_team_test_case_authoring", "create_team_test_case":
		return true
	}
	return false
}

func CaseView(view string) bool {
	switch view {
	case "options", "case", "guide", "receipt":
		return true
	}
	return false
}

// Both the authenticated Web relay and the collector check the same allowlist.
// A script (including a host script), review, or device operation is never
// part of a definition grant.
func CaseRequest(q url.Values, data map[string]any) bool {
	if data != nil {
		return len(q) == 0 && data["action"] == "create"
	}
	for k, v := range q {
		if len(v) != 1 {
			return false
		}
		switch k {
		case "view", "name", "page", "project", "action", "request_id", "case_code":
		default:
			return false
		}
	}
	switch q.Get("view") {
	case "cases":
		return !q.Has("action") && !q.Has("request_id") && !q.Has("case_code")
	case "authoring":
		return CaseView(q.Get("action")) && !q.Has("name") && !q.Has("page") && !q.Has("project")
	}
	return false
}
