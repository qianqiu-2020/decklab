package stationsettings

import (
	"crypto/x509"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/hostnetwork"
	"decklab/mcp-gateway/internal/stationcases"
	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationdesktop"
	"decklab/mcp-gateway/internal/stationimage"
)

var (
	speedPort = regexp.MustCompile(`^[0-9]{1,3}(\.[0-9]{1,3})*$`)
	agentName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,79}$`)
	boardUSB  = regexp.MustCompile(`^[1-9][0-9]*-[1-9][0-9]*(\.[1-9][0-9]*)*$`)
	boardUART = regexp.MustCompile(`^/dev/ttyS[0-9]{1,3}$`)
	limits    = map[string][2]int{
		"BACKEND_PORT": {1, 65535}, "PORT": {1, 65535}, "HTTPS_PORT": {0, 65535}, "LOG_RETENTION_DAYS": {0, 36500},
		"DISK_MIN_FREE_MB": {0, 1048576}, "DISK_MIN_FREE_PERCENT": {0, 100}, "SCROLLBACK": {4096, 16 << 20},
		"SSH_LIMIT": {1, 128}, "SSH_IDLE": {60, 86400}, "SHARE_SECONDS": {60, 30 * 86400},
	}
)

func only(m Object, keys ...string) bool {
	if m == nil {
		return false
	}
	for k := range m {
		if !slices.Contains(keys, k) {
			return false
		}
	}
	return true
}
func shape(record Object, absolute bool) error {
	for k, v := range child(record, "environment") {
		if !slices.ContainsFunc(fields, func(f struct{ name, fallback string }) bool { return f.name == k }) {
			return invalid("存在未知配置项")
		}
		value, ok := v.(string)
		if !ok || len(value) > 16384 || strings.ContainsRune(value, 0) || k != "PROBE_COMMAND" && strings.ContainsAny(value, "\r\n") {
			return invalid("配置值无效：" + k)
		}
		if options := choices[k]; options != nil && !slices.Contains(options, value) {
			return invalid("选项无效：" + k)
		}
		if k == "FLASH_USB2_PORTS" && value != "" {
			for _, port := range strings.Split(value, ",") {
				if !speedPort.MatchString(strings.TrimSpace(port)) {
					return invalid("USB 路径请按设备列表中的数字填写，多个路径用逗号分隔")
				}
			}
		}
		if absolute && paths[k] && k != "BY_PATH" && value != "" && !filepath.IsAbs(value) {
			return invalid("路径必须为服务端绝对路径：" + k)
		}
	}
	for k, v := range child(record, "documents") {
		if _, ok := v.(Object); !ok || int64(len(stationconfig.Canonical(v))) > stationconfig.DocumentLimit(k) {
			return invalid("配置文档类型或大小无效")
		}
	}
	return nil
}

func checkListeners(env map[string]string) error {
	if _, e := hostnetwork.HTTPSOrigin(env["PUBLIC_ORIGIN"]); e != nil {
		return invalid("工位对外地址应为 HTTPS 域名或 IP，可带端口")
	}
	if list := strings.TrimSpace(env["HTTPS_LISTEN_ADDRESSES"]); list != "" {
		if env["BIND"] != "0.0.0.0" && env["BIND"] != "::" {
			return invalid("只有 HTTP 监听所有网卡时，才可单独指定 HTTPS 监听地址。")
		}
		seen := map[netip.Addr]bool{}
		for _, item := range strings.Split(list, ",") {
			ip, e := netip.ParseAddr(strings.TrimSpace(item))
			ip = ip.Unmap()
			if e != nil || ip.Zone() != "" || ip.IsUnspecified() || ip.IsMulticast() || ip.IsLinkLocalUnicast() || seen[ip] || len(seen) >= 16 {
				return invalid("HTTPS 监听地址应为最多 16 个互不重复的本机 IP，用英文逗号分隔。")
			}
			seen[ip] = true
		}
	}
	mode := env["HTTPS_CERT_MODE"]
	cert, key := env["HTTPS_CERT"] != "", env["HTTPS_KEY"] != ""
	if mode == "provided" && (!cert || !key) || mode == "auto" && cert != key {
		return invalid("请同时填写 HTTPS 证书和私钥文件路径")
	}
	if raw := env["BACKEND_URL"]; raw != "" {
		token := env["BACKEND_TOKEN"]
		if _, e := hostnetwork.HTTPSOrigin(raw); e != nil || !backendToken(token) {
			return invalid("后端 HTTPS 连接配置无效")
		}
		if path := env["BACKEND_CA"]; path != "" {
			data, e := os.ReadFile(path)
			if e != nil || !x509.NewCertPool().AppendCertsFromPEM(data) {
				return invalid("后端 HTTPS 证书配置无效")
			}
		}
	}
	return nil
}
func backendToken(token string) bool {
	return len(token) >= 32 && len(token) <= 4096 && !strings.ContainsFunc(token, func(r rune) bool { return r < 33 || r > 126 })
}

// AgentTokens is shared by the settings validator and authentication setup.
func AgentTokens(doc Object, password string) (map[string]string, error) {
	seen := map[string]bool{password: true}
	values := map[string]string{}
	for actor, raw := range doc {
		token, ok := raw.(string)
		if !ok || password == "" || actor == "web" || !agentName.MatchString(actor) || utf8.RuneCountInString(token) < 32 || seen[token] {
			return nil, invalid("Agent 令牌配置无效")
		}
		seen[token] = true
		values[actor] = token
	}
	return values, nil
}

func hardwareValid(doc Object) bool {
	if !only(doc, "boards", "home_assistant", "board_tests") {
		return false
	}
	tests := child(doc, "board_tests")
	if has(doc, "board_tests") && tests == nil {
		return false
	}
	ports := map[string]bool{}
	for serial := range tests {
		row := child(tests, serial)
		usb := str(row, "usb_port")
		cases, _ := row["cases"].([]any)
		if serial == "" || len(serial) > 100 || !only(row, "usb_port", "uart", "cases") || ports[usb] || !boardUSB.MatchString(usb) || !boardUART.MatchString(str(row, "uart")) || len(cases) == 0 {
			return false
		}
		ports[usb] = true
		seen := map[string]bool{}
		for _, item := range cases {
			name, _ := item.(string)
			if name != "reboot-aging" && name != "rtc-wake" || seen[name] {
				return false
			}
			seen[name] = true
		}
	}
	for _, v := range child(doc, "home_assistant") {
		m, _ := v.(Object)
		if strings.HasPrefix(str(m, "secret_token"), "decklab-local-ha-scope-v1-") {
			return false
		}
	}
	return true
}

func (s *Service) validate(snapshot *stationconfig.Snapshot) error {
	env := s.effective(snapshot)
	values := Object{}
	for k, v := range env {
		values[k] = v
	}
	doc := Object{"version": 1, "environment": values, "documents": snapshot.Documents}
	if e := shape(doc, true); e != nil {
		return e
	}
	if len(stationconfig.Canonical(doc)) > stationconfig.MaxSize {
		return invalid("配置超过 2 MiB")
	}
	for k, limit := range limits {
		n, e := strconv.ParseUint(env[k], 10, 32)
		if e != nil || n < uint64(limit[0]) || n > uint64(limit[1]) {
			return invalid("数值范围无效：" + k)
		}
	}
	for _, k := range []string{"BASE", "STATIC", "SOCKET", "HANDOFF", "BIND", "BY_PATH"} {
		if env[k] == "" {
			return invalid("服务路径和监听地址不能为空")
		}
	}
	if e := checkListeners(env); e != nil {
		return e
	}
	if origin, token := env["TEAM_CATALOGUE_URL"], env["TEAM_CATALOGUE_TOKEN"]; origin != "" || token != "" {
		if _, e := stationcases.NewPlatform(origin, token); e != nil {
			return invalid("团队用例平台地址或令牌无效")
		}
	}
	if _, e := stationimage.Sources(env["IMAGE_INTERNAL_BROWSE"], env["IMAGE_INTERNAL_DOWNLOAD"]); e != nil {
		return invalid("内部镜像地址无效")
	}
	if _, e := AgentTokens(child(snapshot.Documents, "agent_tokens"), env["AUTH_TOKEN"]); e != nil {
		return e
	}
	if d := child(snapshot.Documents, "desktop"); d != nil && stationdesktop.Validate(d) != nil {
		return invalid("远程桌面配置无效")
	}
	if d := child(snapshot.Documents, "hardware"); d != nil && !hardwareValid(d) {
		return invalid("板控配置无效")
	}
	if d := child(snapshot.Documents, "flash"); d != nil && !flashValid(d) {
		return invalid("刷机配置无效")
	}
	if s.ValidateProfiles == nil {
		return &Failure{Status: 503, Message: "配置校验服务未就绪"}
	}
	if e := s.ValidateProfiles(env, snapshot.Documents); e != nil {
		return invalid("串口、登录、设备接线或传输配置无效")
	}
	return nil
}
