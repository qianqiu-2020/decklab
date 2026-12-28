package stationsettings

import (
	"net/netip"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/hostnetwork"
	"decklab/mcp-gateway/internal/stationboard"
	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationdesktop"
	"decklab/mcp-gateway/internal/stationimage"
)

var (
	speedPort = regexp.MustCompile(`^[0-9]{1,3}(\.[0-9]{1,3})*$`)
	comPort   = regexp.MustCompile(`(?i)^COM[1-9][0-9]{0,7}$`)
	unixPort  = regexp.MustCompile(`^/dev/(tty[A-Za-z0-9._-]+|cu\.[A-Za-z0-9_.+-]+|serial/by-path/[A-Za-z0-9_][A-Za-z0-9_.:+-]*)$`)
	agentName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,79}$`)
	boardUSB  = regexp.MustCompile(`^[1-9][0-9]*-[1-9][0-9]*(\.[1-9][0-9]*)*$`)
	boardUART = regexp.MustCompile(`^/dev/ttyS[0-9]{1,3}$`)
	limits    = map[string][2]int{
		"PORT": {1, 65535}, "HTTPS_PORT": {0, 65535}, "LOG_RETENTION_DAYS": {0, 36500},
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

// Earlier single-host installations could persist these defaults when the
// settings page was saved. Keep the stored revision intact. effective and
// patch still expose and accept only current fields. A configured remote
// endpoint must never silently become a local station.
var retiredDefaults = map[string]string{
	"BACKEND_BIND": "127.0.0.1", "BACKEND_PORT": "8899", "BACKEND_URL": "", "BACKEND_TOKEN": "",
	"BACKEND_CA": "", "BACKEND_CERT": "", "BACKEND_KEY": "", "MCP_PYTHON": "",
}

// SerialExclusions parses exact device names, never patterns. Both the
// settings preview and the collector use this parser before opening ports.
func SerialExclusions(value string) ([]string, error) {
	if strings.TrimSpace(value) == "" {
		return nil, nil
	}
	var ports []string
	for _, part := range strings.Split(strings.ReplaceAll(value, "，", ","), ",") {
		port := strings.TrimSpace(part)
		switch {
		case comPort.MatchString(port):
			port = strings.ToUpper(port)
		case !unixPort.MatchString(port) || len(filepath.Base(port)) > 255:
			return nil, invalid("请填写完整串口名，如 COM3、/dev/ttyUSB0 或 /dev/cu.usbserial-1，多个端口用逗号分隔")
		}
		if !slices.Contains(ports, port) {
			ports = append(ports, port)
		}
	}
	return ports, nil
}

func shape(record Object, absolute bool) error {
	for k, v := range child(record, "environment") {
		if previous, ok := retiredDefaults[k]; ok && v == previous {
			continue
		}
		// Retain earlier saved credentials in place without exposing,
		// importing or using them for new connections.
		retired := k == "TEAM_CATALOGUE_URL" || k == "TEAM_CATALOGUE_TOKEN"
		if !retired && !slices.ContainsFunc(fields, func(f struct{ name, fallback string }) bool { return f.name == k }) {
			return invalid("存在未知配置项")
		}
		value, ok := v.(string)
		if !ok || len(value) > 16384 || strings.ContainsRune(value, 0) || k != "PROBE_COMMAND" && strings.ContainsAny(value, "\r\n") {
			return invalid("配置值无效：" + k)
		}
		if options := choices[k]; options != nil && !slices.Contains(options, value) {
			return invalid("选项无效：" + k)
		}
		if k == "SERIAL_EXCLUDE_PORTS" {
			if _, err := SerialExclusions(value); err != nil {
				return err
			}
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
	return nil
}

// ValidAdminPassword is shared by first setup and offline password reset.
// Existing credentials remain usable until explicitly replaced.
func ValidAdminPassword(value string) bool {
	n := utf8.RuneCountInString(value)
	return utf8.ValidString(value) && n >= 12 && n <= 256 && strings.TrimSpace(value) != "" &&
		strings.IndexFunc(value, func(r rune) bool { return r < 32 }) < 0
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
	if !only(doc, "boards", "home_assistant", "board_tests", "serial_drivers") {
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
	if s.MacPaths != nil {
		if e := s.MacPaths.Validate(env); e != nil {
			return e
		}
	}
	if e := checkListeners(env); e != nil {
		return e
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
	if d := child(snapshot.Documents, "hardware"); d != nil {
		if !hardwareValid(d) {
			return invalid("板控配置无效")
		}
		excluded, err := SerialExclusions(env["SERIAL_EXCLUDE_PORTS"])
		if err != nil {
			return err
		}
		if err := stationboard.CheckSerialDrivers(d, excluded...); err != nil {
			return invalid(err.Error())
		}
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
