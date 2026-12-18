package stationdesktop

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

var ErrChanged = errors.New("桌面连接或检测结果已改变，请重新检测")
var ErrBusy = errors.New("正在检测远程桌面，请稍候")
var hostLabel = regexp.MustCompile("^[A-Za-z0-9]([A-Za-z0-9.-]{0,61}[A-Za-z0-9])?$")
var banner = regexp.MustCompile("^RFB [0-9]{3}\\.[0-9]{3}\\n$")

func Hosts(info Object) []string {
	rows, _ := info["ips"].([]any)
	if ips, ok := info["ips"].([]string); ok {
		for _, v := range ips {
			rows = append(rows, v)
		}
	}
	hosts := []string{}
	for _, v := range rows {
		line, _ := v.(string)
		f := strings.Fields(line)
		if len(f) != 2 || f[0] == "lo" || strings.HasPrefix(f[0], "docker") || strings.HasPrefix(f[0], "veth") || strings.HasPrefix(f[0], "br-") {
			continue
		}
		ip, e := netip.ParseAddr(f[1])
		if e != nil {
			p, err := netip.ParsePrefix(f[1])
			if err != nil {
				continue
			}
			ip = p.Addr()
		}
		if !ip.IsGlobalUnicast() || ip.Zone() != "" || slices.Contains(hosts, ip.String()) {
			continue
		}
		hosts = append(hosts, ip.String())
		if len(hosts) == 4 {
			break
		}
	}
	return hosts
}

func checkedHost(v string) string {
	if len(v) > 253 || strings.Contains(v, "%") {
		return ""
	}
	if addr, e := netip.ParseAddr(v); e == nil {
		if addr.IsMulticast() || addr.IsUnspecified() {
			return ""
		}
		return addr.String()
	}
	for _, label := range strings.Split(v, ".") {
		if !hostLabel.MatchString(label) {
			return ""
		}
	}
	return strings.ToLower(v)
}

type endpoint struct {
	provider, host string
	port           int
}

func selected(d Object) (endpoint, error) {
	ep := endpoint{str(d, "provider"), checkedHost(str(d, "host")), integer(d["port"])}
	if !one(ep.provider, "rdp", "vnc") || ep.host == "" || ep.port < 1 || ep.port > 65535 {
		return ep, errors.New("请选择 VNC／RDP 并填写有效地址和端口")
	}
	return ep, nil
}

// Discovery only negotiates the protocol. It does not send credentials or
// authenticate an observed certificate. A new pin requires explicit consent.
func probe(ctx context.Context, ep endpoint) Object {
	dial := net.Dialer{Timeout: time.Second}
	conn, e := dial.DialContext(ctx, "tcp", net.JoinHostPort(ep.host, strconv.Itoa(ep.port)))
	if e != nil {
		return nil
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	conn.SetDeadline(time.Now().Add(time.Second))
	var id [12]byte
	rand.Read(id[:])
	row := Object{"provider": ep.provider, "host": ep.host, "port": ep.port, "id": hex.EncodeToString(id[:])}
	if ep.provider == "vnc" {
		var buf [12]byte
		if _, e := io.ReadFull(conn, buf[:]); e != nil || !banner.Match(buf[:]) {
			return nil
		}
		row["protocol_version"] = strings.TrimSpace(string(buf[:]))
		return row
	}
	request, _ := hex.DecodeString("030000130ee00000000000010008000b000000")
	if _, e = conn.Write(request); e != nil {
		return nil
	}
	var header [4]byte
	if _, e = io.ReadFull(conn, header[:]); e != nil {
		return nil
	}
	size := int(binary.BigEndian.Uint16(header[2:]))
	if header[0] != 3 || header[1] != 0 || size < 11 || size > 512 {
		return nil
	}
	b := make([]byte, size-4)
	if _, e = io.ReadFull(conn, b); e != nil || b[1] != 0xd0 {
		return nil
	}
	n := len(b)
	if n < 15 || b[n-8] != 2 || binary.LittleEndian.Uint16(b[n-6:]) != 8 || !slices.Contains([]uint32{1, 2, 8}, binary.LittleEndian.Uint32(b[n-4:])) {
		row["error"] = "RDP 服务未提供可用的 TLS 协商，不能建立证书校验连接"
		return row
	}
	tlsConn := tls.Client(conn, &tls.Config{ServerName: ep.host, InsecureSkipVerify: true}) // observation only
	if tlsConn.HandshakeContext(ctx) != nil || len(tlsConn.ConnectionState().PeerCertificates) == 0 {
		row["error"] = "已发现 RDP 服务，但未能完成 TLS 证书检测"
		return row
	}
	sum := sha256.Sum256(tlsConn.ConnectionState().PeerCertificates[0].Raw)
	row["certificate_sha256"], row["certificate_trusted"] = hex.EncodeToString(sum[:]), false
	return row
}

type observation struct {
	connection string
	known      []string
	manual     bool
	created    time.Time
	result     Object
}
type Discovery struct {
	mu     sync.Mutex
	recent map[string]observation
}

func (d *Discovery) Scan(ctx context.Context, serial, connection string, known []string, m Object) (Object, error) {
	if !d.mu.TryLock() {
		return nil, ErrBusy
	}
	defer d.mu.Unlock()
	manual := has(m, "host") || has(m, "provider") || has(m, "port")
	hosts := known
	var jobs []endpoint
	if manual {
		ep, e := selected(m)
		if e != nil {
			return nil, e
		}
		hosts = []string{ep.host}
		if ep.provider == "rdp" && (ep.port == 3389 || ep.port == 3390) {
			jobs = []endpoint{{"rdp", ep.host, 3389}, {"rdp", ep.host, 3390}}
		} else {
			jobs = []endpoint{ep}
		}
	} else {
		if prev, ok := d.recent[serial]; ok && !prev.manual && prev.connection == connection && slices.Equal(prev.known, known) && time.Since(prev.created) < 20*time.Second {
			return prev.result, nil
		}
		for _, h := range hosts {
			jobs = append(jobs, endpoint{"rdp", h, 3389}, endpoint{"rdp", h, 3390}, endpoint{"vnc", h, 5900}, endpoint{"vnc", h, 5901}, endpoint{"vnc", h, 5902})
		}
	}
	found := make([]Object, len(jobs))
	slots := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for i, ep := range jobs {
		slots <- struct{}{}
		wg.Go(func() { defer func() { <-slots }(); found[i] = probe(ctx, ep) })
	}
	wg.Wait()
	if ctx.Err() != nil {
		return nil, ErrChanged
	}
	candidates := []Object{}
	ok := false
	for _, row := range found {
		if row != nil {
			candidates = append(candidates, row)
			ok = ok || !has(row, "error")
		}
	}
	reason := ""
	switch {
	case len(hosts) == 0:
		reason = "尚无可探测的设备 IP；可先识别设备或手工填写地址"
	case len(candidates) == 0:
		reason = "未发现 VNC／RDP 服务，可填写地址手工连接"
	case !ok:
		reason = "已发现服务，但当前握手未满足连接要求"
	}
	result := Object{"candidates": candidates, "hosts": hosts, "reason": reason, "observed_at": float64(time.Now().UnixNano()) / 1e9}
	if d.recent == nil {
		d.recent = map[string]observation{}
	}
	if len(d.recent) >= 128 {
		for k := range d.recent {
			delete(d.recent, k)
			break
		}
	}
	d.recent[serial] = observation{connection, known, manual, time.Now(), result}
	return result, nil
}

func (d *Discovery) matches(serial, connection string, known []string, ep endpoint, id, pin string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	o, ok := d.recent[serial]
	if !ok || o.connection != connection || !slices.Equal(known, o.known) || time.Since(o.created) > 180*time.Second {
		return false
	}
	rows, _ := o.result["candidates"].([]Object)
	for _, row := range rows {
		if row["id"] == id && row["provider"] == ep.provider && row["host"] == ep.host && row["port"] == ep.port && !has(row, "error") && (pin == "" || row["certificate_sha256"] == pin) {
			return true
		}
	}
	return false
}

func secretURL(provider, host string, port int, user, password string) string {
	scheme := "rdp+ntlm-password"
	if provider == "vnc" {
		scheme = "vnc+plain"
	}
	u := url.URL{Scheme: scheme, User: url.UserPassword(user, password), Host: net.JoinHostPort(host, strconv.Itoa(port))}
	return u.String()
}

func (d *Discovery) Configure(serial, connection string, known []string, old, m Object) (Object, error) {
	if !only(m, "key", "serial", "connection_id", "actor", "client_id", "revision", "provider", "host", "port", "username", "password", "reuse_password", "certificate_sha256", "trust_certificate", "certificate_policy", "allow_agent", "candidate_id", "transport", "execution_lease") {
		return nil, errors.New("未知的桌面连接设置")
	}
	p := str(m, "provider")
	if !one(p, "vnc", "rdp") || has(m, "transport") && !one(str(m, "transport"), "network", "usb") {
		return nil, invalidConfig
	}
	for _, k := range []string{"reuse_password", "trust_certificate", "allow_agent"} {
		if _, ok := m[k].(bool); !ok && has(m, k) {
			return nil, invalidConfig
		}
	}
	allow, supplied := m["allow_agent"].(bool)
	if !supplied {
		allow = AgentAllowed(old)
	}
	c := Object{"display": "desktop", "display_kind": "unknown", "provider": p, "allow_agent": allow}
	for _, k := range []string{"display", "display_kind", "width", "height", "scale", "reservation"} {
		if has(old, k) {
			c[k] = old[k]
		}
	}
	if m["transport"] == "usb" {
		for _, k := range []string{"host", "port", "username", "password", "reuse_password", "candidate_id", "certificate_sha256", "trust_certificate", "certificate_policy"} {
			if has(m, k) {
				return nil, errors.New("USB 桌面自动读取板端入口，无需网络地址和凭据")
			}
		}
		c["transport"], c["display_kind"] = "usb", "unknown"
		if p == "vnc" {
			c["display_kind"] = "physical"
		}
		return c, nil
	}
	ep, e := selected(m)
	if e != nil {
		return nil, e
	}
	for _, k := range []string{"username", "password", "candidate_id", "certificate_sha256", "certificate_policy"} {
		if _, ok := m[k].(string); !ok && has(m, k) && !(k == "password" && m[k] == nil) {
			return nil, invalidConfig
		}
	}
	user, pw := str(m, "username"), str(m, "password")
	if utf8.RuneCountInString(user) > 128 || strings.ContainsAny(user, "\x00\r\n") || (p == "rdp") != (user != "") || utf8.RuneCountInString(pw) > 4096 || strings.ContainsRune(pw, 0) {
		return nil, errors.New("桌面用户名或密码无效")
	}
	pin, policy := strings.ToLower(str(m, "certificate_sha256")), str(m, "certificate_policy")
	if !has(m, "certificate_policy") && p == "rdp" {
		policy = "accept"
		if pin != "" {
			policy = "pin"
		}
	}
	if pin != "" && !fingerprint.MatchString(pin) || (pin != "") != (policy == "pin") || p == "rdp" && !one(policy, "accept", "pin", "system") || p == "vnc" && policy != "" {
		return nil, errors.New("RDP 证书校验选项无效")
	}
	if id := str(m, "candidate_id"); id != "" && !d.matches(serial, connection, known, ep, id, pin) {
		return nil, ErrChanged
	}
	prev, priorPassword := credentials(old)
	same := prev["provider"] == p && prev["host"] == ep.host && prev["port"] == ep.port
	if m["password"] == nil && m["reuse_password"] == true {
		if !same || prev["username"] != user {
			return nil, errors.Join(ErrChanged, errors.New("连接目标或用户名已改变，请重新填写密码"))
		}
		pw = priorPassword
	}
	if pin != "" && (!same || !strings.EqualFold(pin, str(old, "certificate_sha256"))) && m["trust_certificate"] != true {
		return nil, errors.Join(ErrChanged, errors.New("请核对并确认首次观察到的 RDP 证书指纹"))
	}
	c["secret_url"] = secretURL(p, ep.host, ep.port, user, pw)
	if p == "rdp" {
		c["engine"], c["text_input"] = "freerdp", "clipboard"
		if old["provider"] == "rdp" {
			c["text_input"] = "unicode"
			if has(old, "text_input") {
				c["text_input"] = old["text_input"]
			}
		}
		if pin != "" {
			c["certificate_sha256"] = pin
		} else if policy == "accept" {
			c["certificate_policy"] = policy
		}
	}
	return c, nil
}
