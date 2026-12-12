package hostsetup

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

type Environment map[string]string

// Parse a single shell-style word. Only simple assignments participate in
// the installed configuration. Never expand variables or evaluate commands.
func word(line string) (string, error) {
	var b strings.Builder
	var quote byte
	started, end := false, false
	for i := 0; i < len(line); i++ {
		ch := line[i]
		if quote == 0 {
			if ch == '#' {
				break
			}
			if ch == ' ' || ch == '\t' || ch == '\r' {
				end = started
				continue
			}
			if end {
				return "", nil
			}
			started = true
			if ch == '\'' || ch == '"' {
				quote = ch
				continue
			}
		} else if quote == ch {
			quote = 0
			continue
		}
		if ch == '\\' && quote != '\'' {
			i++
			if i >= len(line) {
				return "", errors.New("invalid configuration escape")
			}
			ch = line[i]
			if quote == '"' && ch != '"' && ch != '\\' {
				b.WriteByte('\\')
			}
		}
		b.WriteByte(ch)
	}
	if quote != 0 {
		return "", errors.New("incomplete configuration assignment")
	}
	return b.String(), nil
}

func ReadEnvironment(path string) (Environment, error) {
	raw, _, err := readFile(path, 65539, false)
	if err != nil {
		return nil, err
	}
	raw = bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf})
	if len(raw) > 65536 {
		return nil, errors.New("configuration exceeds size limit")
	}
	env := Environment{}
	for _, line := range strings.Split(string(raw), "\n") {
		v, e := word(line)
		if e != nil {
			return nil, e
		}
		name, value, ok := strings.Cut(v, "=")
		if ok && strings.HasPrefix(name, "DECKLAB_") {
			env[strings.TrimPrefix(name, "DECKLAB_")] = value
		}
	}
	return env, nil
}

func (env Environment) get(k, def string) string {
	if v, ok := env[k]; ok {
		return v
	}
	return def
}

type webConfig struct {
	bind          string
	port          int
	origin, token string
}

func (env Environment) web(defaultBind string) (webConfig, error) {
	base := env.get("BASE", dataRoot)
	raw, _, e := readFile(filepath.Join(base, "web-settings.json"), 2<<20, true)
	var record struct {
		Version     int         `json:"version"`
		Environment Environment `json:"environment"`
	}
	if e != nil && !errors.Is(e, os.ErrNotExist) {
		return webConfig{}, e
	}
	if e == nil && (json.Unmarshal(raw, &record) != nil || record.Version != 1 || record.Environment == nil) {
		return webConfig{}, errConfig
	}
	value := func(k, def string) string { return record.Environment.get(k, env.get(k, def)) }
	port, e := strconv.Atoi(value("PORT", "8898"))
	if e != nil || port < 1 || port > 65535 {
		return webConfig{}, errConfig
	}
	bind := value("BIND", defaultBind)
	if _, e = netip.ParseAddr(bind); e != nil && bind != "localhost" {
		return webConfig{}, errConfig
	}
	return webConfig{bind, port, value("PUBLIC_ORIGIN", ""), value("AUTH_TOKEN", "")}, nil
}

var (
	errConfig     = errors.New("DeckLab 访问配置或响应无效，请核对服务配置。")
	httpsOrigin   = regexp.MustCompile(`(?i)^https://(?:[a-z0-9.-]+|\[[0-9a-f:.]+\])(?::[0-9]+)?/?$`)
	labelPattern  = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	numericSuffix = regexp.MustCompile(`^(?:[0-9]+|0x[0-9a-f]*)$`)
)

func urlHost(host string) string {
	if strings.Contains(host, ":") {
		return "[" + host + "]"
	}
	return host
}
func origin(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	if !httpsOrigin.MatchString(raw) {
		return "", errConfig
	}
	u, e := url.Parse(strings.ToLower(raw))
	if e != nil {
		return "", errConfig
	}
	host := u.Hostname()
	if addr, e := netip.ParseAddr(host); e == nil {
		if addr.Is6() != strings.HasPrefix(u.Host, "[") {
			return "", errConfig
		}
		host = addr.String()
	} else {
		labels := strings.Split(host, ".")
		if len(host) > 253 || numericSuffix.MatchString(labels[len(labels)-1]) {
			return "", errConfig
		}
		for _, part := range labels {
			if !labelPattern.MatchString(part) {
				return "", errConfig
			}
		}
	}
	name := "https://" + urlHost(host)
	if u.Port() != "" {
		port, e := strconv.ParseUint(u.Port(), 10, 16)
		if e != nil || port == 0 {
			return "", errConfig
		}
		if port != 443 {
			name += ":" + strconv.Itoa(int(port))
		}
	}
	return name, nil
}
