// Package stationdesktop implements the workstation's private desktop protocol.
// A board binding is trusted station configuration. No caller can supply a
// worker executable, helper command, USB transport ID or connection URL.
package stationdesktop

import (
	"encoding/json"
	"errors"
	"math"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

type Object = map[string]any

func str(o Object, k string) string        { v, _ := o[k].(string); return v }
func has(o Object, k string) bool          { _, ok := o[k]; return ok }
func one(v string, allowed ...string) bool { return slices.Contains(allowed, v) }
func only(o Object, allowed ...string) bool {
	for k := range o {
		if !one(k, allowed...) {
			return false
		}
	}
	return true
}
func numeric(v any) float64 {
	switch n := v.(type) {
	case json.Number:
		if f, e := n.Float64(); e == nil {
			return f
		}
	case float64:
		return n
	case int:
		return float64(n)
	}
	return math.NaN()
}
func integer(v any) int {
	n := numeric(v)
	if n != float64(int(n)) {
		return -1
	}
	if j, ok := v.(json.Number); ok {
		if _, e := j.Int64(); e != nil {
			return -1
		}
	}
	return int(n)
}

var fingerprint = regexp.MustCompile("^[A-Fa-f0-9]{64}$")
var invalidConfig = errors.New("invalid desktop configuration")

// Validate checks a complete desktop settings document, including reservations.
// Error messages never include URLs, helper arguments or credential locations.
func Validate(doc Object) error {
	if doc == nil || !only(doc, "boards") {
		return invalidConfig
	}
	if !has(doc, "boards") {
		return nil
	}
	boards, ok := doc["boards"].(Object)
	if !ok {
		return invalidConfig
	}
	for serial, raw := range boards {
		c, ok := raw.(Object)
		if !ok || serial == "" || utf8.RuneCountInString(serial) > 100 || !only(c, "provider", "argv", "allow_agent", "display", "display_kind", "scale", "reservation", "secret_url", "width", "height", "text_input", "engine", "certificate_sha256", "certificate_policy", "transport") {
			return invalidConfig
		}
		p, engine := str(c, "provider"), str(c, "engine")
		if !one(p, "helper", "rdp", "vnc") || !one(str(c, "display_kind"), "unknown", "physical", "virtual") || str(c, "display") == "" || utf8.RuneCountInString(str(c, "display")) > 128 {
			return invalidConfig
		}
		if _, ok := c["allow_agent"].(bool); !ok && has(c, "allow_agent") {
			return invalidConfig
		}
		if has(c, "engine") && (p != "rdp" || !one(engine, "aardwolf", "freerdp")) || has(c, "text_input") && (p != "rdp" || !one(str(c, "text_input"), "unicode", "clipboard")) ||
			has(c, "certificate_sha256") && (engine != "freerdp" || !fingerprint.MatchString(str(c, "certificate_sha256"))) ||
			has(c, "certificate_policy") && (engine != "freerdp" || c["certificate_policy"] != "accept" || has(c, "certificate_sha256")) {
			return invalidConfig
		}
		if scale := numeric(c["scale"]); has(c, "scale") && !(scale >= .25 && scale <= 8) {
			return invalidConfig
		}
		for _, k := range []string{"width", "height"} {
			if n := integer(c[k]); has(c, k) && (n < 64 || n > 4096) {
				return invalidConfig
			}
		}
		switch {
		case p == "helper":
			args, _ := c["argv"].([]any)
			if len(args) == 0 || len(args) > 32 {
				return invalidConfig
			}
			for i, v := range args {
				a, ok := v.(string)
				if !ok || strings.ContainsRune(a, 0) || utf8.RuneCountInString(a) > 4096 || i == 0 && !filepath.IsAbs(a) {
					return invalidConfig
				}
			}
		case Automatic(c):
			if has(c, "secret_url") {
				return invalidConfig
			}
		default:
			if has(c, "transport") || !strings.HasPrefix(str(c, "secret_url"), p+"+") {
				return invalidConfig
			}
		}
		if c["reservation"] != nil {
			r, _ := c["reservation"].(Object)
			if len(r) != 6 || !filepath.IsAbs(str(r, "credential_file")) {
				return invalidConfig
			}
			for _, k := range []string{"origin", "device_id", "requester", "task", "lease_id"} {
				if str(r, k) == "" {
					return invalidConfig
				}
			}
			u, e := url.Parse(str(r, "origin"))
			if e != nil || !one(u.Scheme, "http", "https") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
				return invalidConfig
			}
		}
	}
	return nil
}

// AgentAllowed is a per-board opt-out, independent of the caller's grant.
// An absent desktop binding uses verified USB when a session is requested.
func AgentAllowed(c Object) bool {
	return !has(c, "allow_agent") || c["allow_agent"] == true
}

// Both bindings discover the current protocol. The collector requires an
// explicit, authorized request before "auto" can use anything beyond USB.
func Automatic(c Object) bool { return c["transport"] == "usb" || c["transport"] == "auto" }

// Older credentials can contain a literal Windows domain separator. Use
// the desktop worker's interpretation for the saved form and diagnostics.
func connectionURL(c Object) (*url.URL, error) {
	raw := str(c, "secret_url")
	if c["provider"] == "rdp" {
		raw = strings.ReplaceAll(raw, "\\", "%5C")
	}
	return url.Parse(raw)
}

func credentials(c Object) (Object, string) {
	p := str(c, "provider")
	if p != "rdp" && p != "vnc" {
		return Object{}, ""
	}
	fields := Object{"provider": p}
	if Automatic(c) {
		fields["transport"] = c["transport"]
		return fields, ""
	}
	u, e := connectionURL(c)
	if e != nil || u.Hostname() == "" {
		return Object{}, ""
	}
	user, pw := u.User.Username(), ""
	pw, _ = u.User.Password()
	port, engine, policy := 5900, "", ""
	if p == "rdp" {
		port, engine, policy = 3389, str(c, "engine"), str(c, "certificate_policy")
		if engine == "" {
			engine = "aardwolf"
		}
		if policy == "" {
			policy = "system"
			if has(c, "certificate_sha256") {
				policy = "pin"
			}
		}
	} else {
		if pw == "" {
			pw = user
		}
		user = ""
	}
	if u.Port() != "" {
		port, e = strconv.Atoi(u.Port())
		if e != nil || port < 1 || port > 65535 {
			return Object{}, ""
		}
	}
	fields["host"], fields["port"] = strings.ToLower(u.Hostname()), port
	fields["username"], fields["password_saved"] = user, pw != ""
	fields["engine"], fields["certificate_policy"], fields["certificate_sha256"] = engine, policy, str(c, "certificate_sha256")
	return fields, pw
}
func Fields(c Object) Object {
	f, _ := credentials(c)
	if c != nil {
		f["allow_agent"] = AgentAllowed(c)
	}
	return f
}
