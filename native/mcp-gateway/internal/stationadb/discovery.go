package stationadb

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationexec"
	"decklab/mcp-gateway/internal/stationuart"
	"decklab/mcp-gateway/internal/stationusb"
)

// A failed identity check is not evidence that adbd is offline. Only the
// latter allows an explicit Web recovery to consider a serial restart.
var (
	ErrOffline       = errors.New("未找到与当前板卡匹配的在线 USB 调试连接，请检查数据线和板端 ADB 服务")
	ErrUnknown       = errors.New("无法核实在线 USB 调试连接的板号和启动编号，请重新检测")
	ErrChanged       = errors.New("USB 连接已变化，请重新检测")
	ErrDuplicate     = errors.New("多个 USB 调试连接报告同一板卡身份，请核对接线")
	ErrListing       = errors.New("控制机暂时无法读取 USB 调试连接")
	ErrUnauthorized  = errors.New("USB 调试未授权，请在板端授权控制机的 ADB 密钥")
	ErrUSBPermission = errors.New("控制机没有访问 ADB USB 设备的权限，请检查 USB 设备权限。")
	ErrMany          = errors.New("同一 USB 端口报告了多个在线 ADB 连接，请核对控制机的 adb devices -l。")
	bootPattern      = regexp.MustCompile(`^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
)

func ValidBoot(id string) bool { return bootPattern.MatchString(id) }

type Device struct {
	Port, Transport, Serial, BootID, Model, UID, Consoles string
	Generation                                            stationusb.Instance
	// Used solely to verify the selected EEPROM on the board. Never returned
	// to a Web caller or persisted in a receipt.
	onie string
}

func (d Device) SameBoot(other Device) bool {
	return d.Serial != "" && d.Serial == other.Serial && d.BootID == other.BootID && ValidBoot(d.BootID) && d.Port == other.Port && d.Generation == other.Generation
}

const readSerial = `serial=$(cat /sys/class/dmi/id/product_serial 2>/dev/null)
case "$(printf '%s' "$serial" | tr '[:upper:]' '[:lower:]')" in
    ''|'to be filled by o.e.m.'|'unknown'|'none') serial=$(tr -d '\000' 2>/dev/null </proc/device-tree/serial-number) ;;
esac
`

// Read at most the same 256 bytes as the serial console probe. Validate CRC
// on the station and compare the bytes again in the command shell.
const readONIE = `if [ -z "$serial" ]; then
 for ed in /sys/bus/nvmem/devices/*; do
  [ -r "$ed/nvmem" ] && [ -r "$ed/of_node/compatible" ] || continue
  case "$(tr -d '\0' < "$ed/of_node/compatible" 2>/dev/null)" in
   *24c*) printf 'onie=%s\n' "$(head -c 256 "$ed/nvmem" 2>/dev/null | od -An -v -tx1 | tr -d ' \n')" ;;
  esac
 done
fi
`

const identityCommand = readSerial + readONIE + `printf 'serial=%s\n' "$serial"
printf 'boot_id='; cat /proc/sys/kernel/random/boot_id
printf 'uid='; id -u
printf 'consoles='; cat /sys/class/tty/console/active
if [ -r /proc/device-tree/model ]; then printf 'model='; tr -d '\000' </proc/device-tree/model; printf '\n'; fi
`

func (d Device) IdentityScript() string {
	if d.onie == "" {
		return readSerial
	}
	return readSerial + `[ -z "$serial" ] || exit 125
[ "$(` + readONIE + `)" = ` + shellQuote(d.onie) + ` ] || exit 125
serial=` + shellQuote(d.Serial) + "\n"
}

func ParseIdentity(raw string) (Device, error) {
	fields := map[string]string{}
	onie := []string{}
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSuffix(line, "\r")
		name, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		switch name {
		case "onie":
			if len(value) > 512 || len(onie) > 48 {
				return Device{}, ErrUnknown
			}
			onie = append(onie, line)
		case "serial", "boot_id", "uid", "model", "consoles":
			if _, seen := fields[name]; seen {
				return Device{}, ErrUnknown
			}
			fields[name] = value
		}
	}
	d := Device{Serial: fields["serial"], BootID: fields["boot_id"], UID: fields["uid"], Model: fields["model"], Consoles: fields["consoles"]}
	if d.Serial == "" {
		for _, line := range onie {
			serial, ok := stationuart.ONIESerial(strings.TrimPrefix(line, "onie="))
			if !ok || serial == "" {
				continue
			}
			if d.Serial != "" && serial != d.Serial {
				return Device{}, ErrUnknown
			}
			d.Serial = serial
		}
		d.onie = strings.Join(onie, "\n")
	}
	if !stationuart.UsableSerial(d.Serial) || strings.TrimSpace(d.Serial) != d.Serial || !ValidBoot(d.BootID) {
		return Device{}, ErrUnknown
	}
	return d, nil
}

type Search struct {
	Serial     string
	Registered string
	Remembered string
	Strict     bool
	Fixed      bool
	// A consumer considering another channel must distinguish an empty
	// physical port from a different board on the expected cable.
	GuardPort bool
	// Prior successful observation belongs to this same serial connection.
	Previous *Device
	Stage    func(phase, port string) error
}
type Client struct {
	Usage           UsageProbe
	Prepare         func(context.Context, Device) (Channel, error)
	Listing         func(context.Context) (string, error)
	Identify        func(context.Context, string) (Device, error)
	ExtraUSB        func(context.Context) ([]string, error)
	Generation      func(string) stationusb.Instance
	Windows         bool
	requireInstance bool
	available       func() bool
}

// Ready is also checked after matching a submitted request against previous
// receipts. A removed tool must never invalidate those receipts.
func (c *Client) Ready() bool {
	return c != nil && (c.available == nil || c.available())
}

// Bundled checks the complete pair alongside the workstation. In particular a
// partially extracted macOS ZIP must not start an unrelated adb from PATH.
func Bundled(root string) bool {
	dir := filepath.Join(root, "platform-tools")
	if st, err := os.Lstat(dir); !filepath.IsAbs(root) || err != nil || !st.IsDir() {
		return false
	}
	for _, name := range []string{"adb", "fastboot"} {
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		st, err := os.Lstat(filepath.Join(dir, name))
		if err != nil || !st.Mode().IsRegular() || st.Size() == 0 || runtime.GOOS != "windows" && st.Mode()&0111 == 0 {
			return false
		}
	}
	return true
}

func Available() bool { return Executable() != "" }

func Executable() string {
	exe, _ := os.Executable()
	if runtime.GOOS == "darwin" {
		if runtime.GOARCH != "arm64" || !Bundled(filepath.Dir(exe)) {
			return ""
		}
		return filepath.Join(filepath.Dir(exe), "platform-tools", "adb")
	}
	file := "adb"
	if runtime.GOOS == "windows" {
		file += ".exe"
	}
	for dir, i := filepath.Dir(exe), 0; i < 3 && filepath.IsAbs(dir) && dir != filepath.Dir(dir); dir, i = filepath.Dir(dir), i+1 {
		candidate := filepath.Join(dir, "platform-tools", file)
		if st, e := os.Stat(candidate); e == nil && st.Mode().IsRegular() && (runtime.GOOS == "windows" || st.Mode()&0111 != 0) {
			return candidate
		}
	}
	name, _ := exec.LookPath(file)
	return name
}

type bounded struct{ buffer bytes.Buffer }

func (b *bounded) Write(p []byte) (int, error) {
	if b.buffer.Len()+len(p) > 1<<20 {
		return 0, ErrListing
	}
	return b.buffer.Write(p)
}

func Local() *Client {
	path := Executable()
	c := clientFor(path)
	if runtime.GOOS == "darwin" {
		c.available = func() bool { return path != "" && Executable() == path }
	}
	return c
}
func clientFor(path string) *Client {
	run := func(ctx context.Context, args ...string) (string, error) {
		if path == "" {
			return "", errors.New("控制机缺少 adb")
		}
		cmd := exec.CommandContext(ctx, path, args...)
		stationexec.NoWindow(cmd)
		// The local server owns the hardware. Never inherit a remote endpoint.
		cmd.Env = append(os.Environ(), "ADB_SERVER_SOCKET=tcp:5037")
		var out bounded
		cmd.Stdout = &out
		cmd.WaitDelay = time.Second
		if e := cmd.Run(); e != nil || ctx.Err() != nil || out.buffer.Len() > 1<<20 {
			return "", ErrListing
		}
		return out.buffer.String(), nil
	}
	c := &Client{
		Usage:   usageProbe(run),
		Prepare: func(ctx context.Context, d Device) (Channel, error) { return prepareADB(ctx, d, path, localDial) },
		Listing: func(ctx context.Context) (string, error) { return run(ctx, "devices", "-l") },
		Identify: func(ctx context.Context, id string) (Device, error) {
			if !validTransportID(id) {
				return Device{}, ErrUnknown
			}
			raw, e := run(ctx, "-t", id, "shell", identityCommand)
			if e != nil {
				return Device{}, ErrUnknown
			}
			return ParseIdentity(raw)
		},
		ExtraUSB: func(ctx context.Context) ([]string, error) {
			return listUSB(func() (net.Conn, error) {
				return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "tcp", "127.0.0.1:5037")
			})
		},
		Generation: func(port string) stationusb.Instance { id, _ := stationusb.Device(port); return id },
		Windows:    runtime.GOOS == "windows",
	}
	configurePlatform(c)
	return c
}

func (s Search) stage(phase, port string) error {
	if s.Stage != nil {
		return s.Stage(phase, port)
	}
	return nil
}

type listing struct {
	online map[string][]string
	other  bool
	state  map[string]string
}

func parseList(raw string) listing {
	rows := listing{online: map[string][]string{}, state: map[string]string{}}
	for _, line := range strings.Split(raw, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		id, port := "", ""
		for _, field := range f[2:] {
			if v, ok := strings.CutPrefix(field, "usb:"); ok && stationusb.ValidPath(v) {
				port = v
			}
			if v, ok := strings.CutPrefix(field, "transport_id:"); ok && validTransportID(v) {
				if id != "" {
					id = "invalid"
				} else {
					id = v
				}
			}
		}
		if port != "" {
			rows.state[port] = f[1]
		}
		if f[1] != "device" {
			continue
		}
		if port == "" {
			rows.other = true
			continue
		}
		rows.online[port] = append(rows.online[port], id)
	}
	return rows
}

func (c *Client) Verify(d Device) bool {
	if c.requireInstance && (!d.Generation.Known() || !stationusb.ValidPath(d.Port)) {
		return false
	}
	return !stationusb.ValidPath(d.Port) || d.Generation == c.Generation(d.Port)
}

func (c *Client) Find(parent context.Context, s Search) (Device, error) {
	if !stationuart.UsableSerial(s.Serial) {
		return Device{}, ErrUnknown
	}
	preferred := s.Registered
	if !s.Fixed && !c.Windows && stationusb.ValidPath(s.Remembered) {
		preferred = s.Remembered
	}
	if d := s.Previous; !s.Strict && d != nil && d.Serial == s.Serial && d.Port == s.Registered && d.Generation.Known() && c.Verify(*d) {
		preferred = s.Registered
	}
	if e := s.stage("listing-adb-usb", preferred); e != nil {
		return Device{}, e
	}
	listTimeout := 3 * time.Second
	if c.Windows {
		listTimeout = 10 * time.Second
	}
	probe, stop := context.WithTimeout(parent, listTimeout)
	raw, e := c.Listing(probe)
	if e == nil {
		e = probe.Err()
	}
	stop()
	if e != nil {
		return Device{}, ErrListing
	}
	rows := parseList(raw)
	ctx, cancel := context.WithTimeout(parent, 8*time.Second)
	defer cancel()
	win := c.Windows && (s.Registered == "" || strings.HasPrefix(s.Registered, "win-"))
	var keys []string
	for k := range rows.online {
		if !s.Fixed || s.Registered == "" || s.Registered == k {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	for _, key := range []string{s.Registered, preferred} {
		if i := slices.Index(keys, key); i > 0 {
			copy(keys[1:i+1], keys[:i])
			keys[0] = key
		}
	}
	if win {
		keys = nil
	}
	if len(keys) == 0 && !win {
		switch rows.state[preferred] {
		case "unauthorized":
			return Device{}, ErrUnauthorized
		case "no":
			return Device{}, ErrUSBPermission
		}
	}
	var found Device
	started, unknownHint, portConflict := false, false, false
	seen := map[string]bool{}
	instances := map[string]stationusb.Instance{}
	visit := func(port, id string) error {
		if e := ctx.Err(); e != nil {
			return ErrUnknown
		}
		if !validTransportID(id) || seen[id] {
			return ErrUnknown
		}
		seen[id] = true
		if !started {
			if e := s.stage("matching-adb-board", ""); e != nil {
				return e
			}
			started = true
		}
		generation := stationusb.Instance{}
		if stationusb.ValidPath(port) {
			generation = c.Generation(port)
			if (s.Strict || c.requireInstance) && !generation.Known() {
				return ErrUnknown
			}
			instances[port] = generation
		}
		child, stop := context.WithTimeout(ctx, 3*time.Second)
		d, e := c.Identify(child, id)
		if e == nil {
			e = child.Err()
		}
		stop()
		if ctx.Err() != nil {
			return ErrUnknown
		}
		if !stationuart.UsableSerial(d.Serial) || strings.TrimSpace(d.Serial) != d.Serial || !ValidBoot(d.BootID) || e != nil {
			if e != nil && !s.Strict && port == preferred && preferred != s.Registered && len(rows.online[s.Registered]) == 1 {
				unknownHint = true
				return nil
			}
			return ErrUnknown
		}
		if d.Serial != s.Serial {
			// During the final check of a specific physical connection a
			// different board is not an offline transport. A Windows logical
			// port is shared while enumerating candidates.
			if s.Fixed && s.Previous != nil && s.Previous.Port == port && s.Previous.Serial == s.Serial && stationusb.ValidPath(port) {
				return ErrChanged
			}
			if s.GuardPort && stationusb.ValidPath(port) && (port == preferred || port == s.Registered) {
				// Continue looking for a verified move to a new port. A
				// shared Windows logical identifier is never a cable.
				portConflict = true
			}
			if unknownHint {
				return ErrUnknown
			}
			return nil
		}
		if found.Serial != "" {
			return ErrDuplicate
		}
		d.Port, d.Generation, d.Transport = port, generation, id
		found = d
		return nil
	}
	finish := func() (Device, error) {
		if ctx.Err() != nil {
			return Device{}, ErrUnknown
		}
		if found.Serial == "" {
			if portConflict {
				return Device{}, ErrChanged
			}
			return Device{}, ErrOffline
		}
		if found.Port == "USB" {
			return Device{}, ErrUnknown
		}
		phase := "verified-adb-port"
		if s.Registered != "" && found.Port != s.Registered {
			phase = "verified-moved-adb-port"
		}
		if e := s.stage(phase, found.Port); e != nil {
			return Device{}, e
		}
		return found, nil
	}
	for _, port := range keys {
		ids := rows.online[port]
		if len(ids) != 1 {
			return Device{}, ErrMany
		}
		if e = visit(port, ids[0]); e != nil {
			return Device{}, e
		}
		if !s.Strict && found.Port == s.Registered && s.Registered != "" {
			if !c.Verify(found) {
				return Device{}, ErrChanged
			}
			return finish()
		}
	}
	if win || rows.other && (!s.Fixed || s.Registered == "") {
		port := "USB"
		if win {
			digest := sha256.Sum256([]byte(s.Serial))
			port = "win-" + hex.EncodeToString(digest[:16])
			if s.Registered != "" && port != s.Registered {
				return Device{}, ErrUnknown
			}
		}
		ids, e := c.ExtraUSB(ctx)
		if e != nil {
			if portConflict {
				return Device{}, ErrChanged
			}
			return Device{}, ErrListing
		}
		for _, id := range ids {
			if !seen[id] {
				if e = visit(port, id); e != nil {
					return Device{}, e
				}
			}
		}
	}
	if unknownHint && found.Serial == "" {
		return Device{}, ErrUnknown
	}
	for port, id := range instances {
		if c.Generation(port) != id {
			return Device{}, ErrChanged
		}
	}
	return finish()
}

// Read public keys together with board identity using the same shell.
// The caller checks the board number and boot before dialing a host.
const HostKeyProbe = identityCommand + "cat /etc/ssh/ssh_host_*_key.pub 2>/dev/null\n"
