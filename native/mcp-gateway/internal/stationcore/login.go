//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"sync/atomic"

	"decklab/mcp-gateway/internal/stationshell"
	"decklab/mcp-gateway/internal/stationtask"
)

// The reader publishes an immutable observation. A verified reader handoff
// can retain it, but never the prompt, terminal input or login credentials.
type banner struct {
	Family   string  `json:"family"`
	Observed float64 `json:"observed"`
}
type banners struct {
	last atomic.Pointer[banner]
	tail string
}

var (
	resetLine  = regexp.MustCompile(`(?:^|[\r\n])(?:\[[^\r\n]{1,40}\]\s*)?Linux version \d|(?:^|[\r\n])\[\s*0\.000000\] |\x00sys:\s*0x[0-9a-f]+|(?:^|[\r\n])U-Boot(?: SPL)? \d{4}\.\d{2}`)
	bannerLine = regexp.MustCompile(`(?im)^(?:Welcome to )?(?:(Debian) GNU/Linux [0-9][^\r\n]*|(Bianbu|Ubuntu) [0-9][^\r\n]*|(Buildroot)(?: [0-9][^\r\n]*)?[ \t]*$)`)
)

func (b *banners) observe(data []byte) {
	s := b.tail + string(data)
	old := len(b.tail)
	b.tail = s[max(0, len(s)-256):]
	start := strings.LastIndexAny(s[:old], "\r\n") + 1
	for _, v := range resetLine.FindAllStringIndex(s, -1) {
		if v[1] > old {
			b.last.Store(nil)
			start = max(start, v[1])
		}
	}
	if strings.IndexAny(s[old:], "\r\n") < 0 {
		return
	}
	matches := bannerLine.FindAllStringSubmatch(stationshell.Clean([]byte(s[start:])), -1)
	if len(matches) != 0 {
		m := matches[len(matches)-1]
		b.last.Store(&banner{strings.ToLower(m[1] + m[2] + m[3]), epoch()})
	}
}
func (s *Station) localProfile(serial, port string) profile {
	if s.config.Profiles != nil {
		return s.config.Profiles.resolve(serial, port)
	}
	line, ok := s.config.Ports[port]
	if !ok {
		line = s.config.Default
	}
	return defaultProfile(line)
}
func (s *Station) readProfile(ctx context.Context, v view) (profile, error) {
	a := v.a
	p := s.localProfile(v.serial(), a.port.Key)
	if v.byPort() {
		p.probe, p.command, p.automatic = "manual", "", false
		return p, nil
	}
	saved, e := s.registry.Directory(ctx, stationtask.DirectoryRequest{Action: "probe-settings", Port: &a.port.Key})
	if e != nil {
		return p, e
	}
	if len(saved.Probe) > 0 {
		var prefs struct{ Mode, Command string }
		if json.Unmarshal(saved.Probe, &prefs) != nil || !validProbe(prefs.Mode, prefs.Command) {
			return p, problem(503, "invalid probe settings")
		}
		p.probe, p.command = prefs.Mode, prefs.Command
		p.automatic = p.automatic && p.probe == "linux"
	}
	return p, nil
}

func (s *Station) loginProfile(ctx context.Context, v view, p profile) (profile, string, error) {
	family := ""
	written := 0.0
	if serial := v.serial(); serial != "" {
		saved, e := s.registry.Directory(ctx, stationtask.DirectoryRequest{Action: "latest-flash-os", Serial: &serial})
		if e != nil {
			return p, "", e
		}
		family, written = saved.FlashOS.Family, saved.FlashOS.Updated
	}
	var recent *banner
	if v.a != nil {
		recent = v.a.banners.last.Load()
	}
	if recent != nil && recent.Observed >= written {
		family = recent.Family
	} else if v.b != nil {
		ts, ok := v.b.info["ts"].(float64)
		if ok && ts >= written && text(v.b.info, "os_id") != "" {
			family = text(v.b.info, "os_id")
		}
	}
	family = strings.ToLower(strings.Trim(strings.TrimSpace(family), "'\""))
	book := s.config.Profiles
	if family != "bianbu" && family != "debian" && family != "buildroot" && family != "ubuntu" && (book == nil || book.logins[family] == nil) {
		family = ""
	}
	return book.login(p, family), family, nil
}
func (j *job) console() (console, error) {
	v := j.target
	p, e := j.s.readProfile(j.ctx, v)
	if e != nil {
		return console{}, e
	}
	// The OS banner may arrive while the job waits for the login prompt.
	// Resolve once at that prompt and use the same pair for the whole exchange.
	settings := consoleSettings{ending: p.ending, manual: p.probe == "manual", login: func(ctx context.Context) (credentials, error) {
		login, _, err := j.s.loginProfile(ctx, v, p)
		return login.console, err
	}}
	return console{ctx: j.ctx, a: v.a, settings: settings, guard: func(ctx context.Context) error {
		if j.afterFlash != nil {
			return j.checkRestore(ctx, "")
		}
		if j.automatic {
			if err := j.checkAuto(); err != nil {
				return err
			}
		}
		return j.s.checkUART(ctx, j.r, j.target, true, j.id)
	}}, nil
}
