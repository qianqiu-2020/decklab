package stationapi

import (
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

var agentBadURL = regexp.MustCompile(`[\x00-\x20\x7f\\]`)
var agentBadKey = regexp.MustCompile(`[^!-~]`)

func AgentEndpoint(value string) string {
	if len(value) > 2048 || agentBadURL.MatchString(value) {
		return ""
	}
	u, e := url.Parse(value)
	if e != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.HasSuffix(u.Host, ":") {
		return ""
	}
	if u.Port() != "" {
		port, e := strconv.Atoi(u.Port())
		if e != nil || port <= 0 || port > 65535 {
			return ""
		}
	}
	path := strings.TrimRight(u.EscapedPath(), "/")
	if !strings.HasSuffix(path, "/chat/completions") {
		path += "/chat/completions"
	}
	return "https://" + u.Host + path
}
func AgentKey(k string) bool { return len(k) > 0 && len(k) <= 4096 && !agentBadKey.MatchString(k) }
