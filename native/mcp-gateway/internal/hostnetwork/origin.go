package hostnetwork

import (
	"errors"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

var (
	ErrOrigin     = errors.New("DeckLab 访问配置或响应无效，请核对服务配置。")
	httpsOrigin   = regexp.MustCompile(`(?i)^https://(?:[a-z0-9.-]+|\[[0-9a-f:.]+\])(?::[0-9]+)?/?$`)
	labelPattern  = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	numericSuffix = regexp.MustCompile(`^(?:[0-9]+|0x[0-9a-f]*)$`)
)

func URLHost(host string) string {
	if strings.Contains(host, ":") {
		return "[" + host + "]"
	}
	return host
}

// HTTPSOrigin canonicalizes an optional administrator-provided station origin.
// Never derive a trusted origin from a forwarded client request.
func HTTPSOrigin(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	if !httpsOrigin.MatchString(raw) {
		return "", ErrOrigin
	}
	u, e := url.Parse(strings.ToLower(raw))
	if e != nil {
		return "", ErrOrigin
	}
	host := u.Hostname()
	if addr, e := netip.ParseAddr(host); e == nil {
		if addr.Is6() != strings.HasPrefix(u.Host, "[") {
			return "", ErrOrigin
		}
		host = addr.String()
	} else {
		labels := strings.Split(host, ".")
		if len(host) > 253 || numericSuffix.MatchString(labels[len(labels)-1]) {
			return "", ErrOrigin
		}
		for _, part := range labels {
			if !labelPattern.MatchString(part) {
				return "", ErrOrigin
			}
		}
	}
	name := "https://" + URLHost(host)
	if u.Port() != "" {
		port, e := strconv.ParseUint(u.Port(), 10, 16)
		if e != nil || port == 0 {
			return "", ErrOrigin
		}
		if port != 443 {
			name += ":" + strconv.Itoa(int(port))
		}
	}
	return name, nil
}
