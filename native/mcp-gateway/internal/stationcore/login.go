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
	bannerLine = regexp.MustCompile(`(?im)^(?:Welcome to )?(Debian|Bianbu|Ubuntu|Buildroot)(?: GNU/Linux)?(?: v?[0-9][^\r\n]*)?[ \t]*$`)
	// An exact distribution hostname is at most a last-resort login
	// clue. Never put it in the persistent banner or the device identity.
	loginHost = regexp.MustCompile(`(?i)^(debian|bianbu|ubuntu|buildroot)[ \t]+(?:login|用户名)[:：][ \t]*$`)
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
	// Ignore unterminated fragments (e.g. the first half of "Debian-host").
	end := strings.LastIndexAny(s, "\r\n")
	if end <= start {
		return
	}
	matches := bannerLine.FindAllStringSubmatch(stationshell.Clean([]byte(s[start:end])), -1)
	if len(matches) != 0 {
		m := matches[len(matches)-1]
		b.last.Store(&banner{strings.ToLower(m[1]), epoch()})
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
	return s.probeProfile(ctx, a.port.Key, p)
}
func (s *Station) probeProfile(ctx context.Context, port string, p profile) (profile, error) {
	saved, e := s.registry.Directory(ctx, stationtask.DirectoryRequest{Action: "probe-settings", Port: &port})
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
	p, family = s.resolveLoginProfile(v, p, family, written)
	return p, family, nil
}

func (s *Station) resolveLoginProfile(v view, p profile, family string, written float64) (profile, string) {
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
	if !stationshell.LoginOS(family) && (book == nil || book.logins[family] == nil) {
		family = ""
	}
	return book.login(p, family), family
}

func (j *job) consoleLogin(ctx context.Context, v view, p profile) (credentials, error) {
	login, family, err := j.s.loginProfile(ctx, v, p)
	if err != nil || j.kind != "identify" || p.probe != "linux" || p.consoleSource != "" {
		return login.console, err
	}
	// A one-shot choice applies only at a login prompt. It never overrides
	// a dedicated port/board login, updates SSH, or identifies the board.
	hint := text(j.r.data, "login_os")
	if hint != "" {
		if b := v.a.banners.last.Load(); b != nil && b.Family != hint {
			return credentials{}, problem(409, stationtask.SerialLoginConflict)
		}
	} else if family == "" {
		tail := stationshell.Clean(v.a.stream.read(ctx, 0, "tail", 2048, 0).Data)
		if host := loginHost.FindStringSubmatch(tail[strings.LastIndexByte(tail, '\n')+1:]); host != nil {
			hint = strings.ToLower(host[1])
		}
	}
	if hint != "" {
		return j.s.config.Profiles.login(p, hint).console, nil
	}
	return login.console, nil
}

func (j *job) console() (console, error) {
	v := j.target
	p, e := j.s.readProfile(j.ctx, v)
	if e != nil {
		return console{}, e
	}
	return j.consoleForProfile(p), nil
}

func (j *job) consoleForProfile(p profile) console {
	v := j.target
	// The OS banner may arrive while the job waits for the login prompt.
	// Resolve once at that prompt and use the same pair for the whole exchange.
	settings := consoleSettings{ending: p.ending, manual: p.probe == "manual", login: func(ctx context.Context) (credentials, error) {
		return j.consoleLogin(ctx, v, p)
	}}
	return console{ctx: j.ctx, a: v.a, settings: settings, turns: !j.s.config.simulated && serialTurns(v), guard: func(ctx context.Context) error {
		if j.afterFlash != nil {
			return j.checkRestore(ctx, "")
		}
		if j.automatic {
			if err := j.checkAuto(); err != nil {
				return err
			}
		}
		if j.id == "" && j.kind == "ssh-command" && j.admission.Proof != nil && j.admission.Proof.Channel == "ssh" {
			// This pre-admission probe holds the UART writer. Revalidate
			// SSH separately; its proof must never authorize serial input.
			if err := j.requireExecution(); err != nil {
				return err
			}
			probe := j.r
			probe.data, probe.temporary = nil, nil
			return j.s.checkUART(ctx, probe, j.target, true, "")
		}
		return j.s.checkUART(ctx, j.r, j.target, true, j.id)
	}}
}
