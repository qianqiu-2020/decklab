package stationadb

import (
	"context"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/ssh"
)

// SSHOptions is derived from the current board and its profile. No endpoint
// address or port is accepted from a command caller.
type SSHOptions struct {
	Address        string
	Port           int
	User, Password string
	LoginSource    string
	Signer         ssh.Signer `json:"-"`
	HostKeys       string     `json:"-"` // Pinned during enrollment, also used for the interactive PTY.
}

var (
	ErrSSHLogin   = errors.New("SSH 登录被拒绝，请核对本板的登录信息")
	ErrSSHConnect = errors.New("未能连接板卡的 SSH 服务")
	ErrSSHHost    = errors.New("无法建立经主机公钥验证的 SSH 连接")
)

func (o SSHOptions) request() sshRequest {
	return sshRequest{Address: o.Address, Port: o.Port, User: o.User, Password: o.Password}
}

func hostKeyRows(public string) [][]string {
	var keys [][]string
	for _, line := range strings.Split(public, "\n") {
		f := strings.Fields(line)
		if len(f) >= 2 && len(f[1]) <= 16384 && len(keys) < 64 {
			keys = append(keys, f[:2])
		}
	}
	return keys
}

// HostKeyPins discards probe output, host comments and unparseable lines.
// Only public host keys may be retained for future terminal connections.
func HostKeyPins(public string) string {
	var pins strings.Builder
	for _, row := range hostKeyRows(public) {
		line := strings.Join(row, " ") + "\n"
		key, _, options, rest, err := ssh.ParseAuthorizedKey([]byte(line))
		if err == nil && len(options) == 0 && len(rest) == 0 && key.Type() == row[0] {
			pins.Write(ssh.MarshalAuthorizedKey(key))
		}
	}
	return pins.String()
}

func (o SSHOptions) pinnedConfig(req sshRequest, public string) (*ssh.ClientConfig, error) {
	keys := hostKeyRows(public)
	if o.Signer == nil && o.LoginSource != "key" {
		return sshPinnedConfig(req, keys)
	}
	if o.Signer == nil || o.HostKeys == "" || o.Password != "" {
		return nil, ErrSSHHost
	}
	// Commands must match both the live USB/UART proof and an enrolled
	// server key. An image change needs explicit re-enrollment.
	pins := make(map[string]bool)
	for _, row := range hostKeyRows(o.HostKeys) {
		pins[strings.Join(row, " ")] = true
	}
	matched := keys[:0]
	for _, row := range keys {
		if pins[strings.Join(row, " ")] {
			matched = append(matched, row)
		}
	}
	cfg, err := sshPinnedConfig(req, matched)
	if err != nil {
		return nil, ErrSSHHost
	}
	cfg.Auth = []ssh.AuthMethod{ssh.PublicKeys(o.Signer)}
	return cfg, nil
}

// Host keys come from the selected serial or USB connection, not the
// destination address. Mismatched keys fail before authentication.
func PrepareSSH(ctx context.Context, o SSHOptions, public string) (Channel, error) {
	req := o.request()
	if !req.validLogin() {
		return nil, ErrSSHConnect
	}
	cfg, e := o.pinnedConfig(req, public)
	if e != nil {
		return nil, e
	}
	link, e := connectSSH(ctx, req, cfg)
	if e != nil {
		return nil, e
	}
	return link, nil
}

type sshChannel struct {
	*sshCommandConnection
	session *ssh.Session
	once    sync.Once
	used    atomic.Bool
	stopped chan struct{}
	park    func(*sshChannel)
	reused  bool
	exited  bool
}

func connectSSH(ctx context.Context, req sshRequest, cfg *ssh.ClientConfig) (*sshChannel, error) {
	address := net.JoinHostPort(req.Address, strconv.Itoa(req.Port))
	conn, e := (&net.Dialer{Timeout: setupTimeout}).DialContext(ctx, "tcp", address)
	if e != nil {
		return nil, ErrSSHConnect
	}
	c := &sshChannel{sshCommandConnection: &sshCommandConnection{remote: conn}, stopped: make(chan struct{})}
	ready := false
	defer func() {
		if !ready {
			c.Close()
		}
	}()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	if conn.SetDeadline(time.Now().Add(2*setupTimeout)) != nil {
		return nil, ErrSSHConnect
	}
	transport, channels, requests, e := ssh.NewClientConn(conn, address, cfg)
	if e != nil {
		if sshLoginDenied(e) {
			return nil, ErrSSHLogin
		}
		return nil, ErrSSHHost
	}
	c.client = ssh.NewClient(transport, channels, requests)
	if c.session, e = c.client.NewSession(); e != nil || conn.SetDeadline(time.Time{}) != nil || ctx.Err() != nil {
		return nil, ErrSSHConnect
	}
	ready = true
	go keepSSHAlive(c.client, c.remote, c.stopped)
	return c, nil
}
func (c *sshChannel) Engine() string { return "native-ssh-exec" }
func (c *sshChannel) Close() error {
	c.once.Do(func() {
		close(c.stopped)
		c.remote.Close()
		if c.client != nil {
			c.client.Close()
		}
	})
	return nil
}
func (c *sshChannel) Run(ctx context.Context, script string, input io.Reader, out, stderr io.Writer) (int, error) {
	if c.used.Swap(true) || ctx.Err() != nil {
		return -1, ErrDispatch
	}
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	c.session.Stdout, c.session.Stderr, c.session.Stdin = out, stderr, input
	code := 0
	if e := c.session.Run(script); e != nil {
		var status *ssh.ExitError
		if !errors.As(e, &status) {
			return -1, ErrDispatch
		}
		code = status.ExitStatus()
	}
	c.exited = stop() && ctx.Err() == nil && code >= 0 && code <= 255
	return code, nil
}
