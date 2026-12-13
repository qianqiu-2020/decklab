package stationadb

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/crypto/ssh"
)

type sshRequest struct {
	Address  string `json:"address"`
	Port     int    `json:"port"`
	User     string `json:"user"`
	Password string `json:"password"`
	Rows     int    `json:"rows"`
	Cols     int    `json:"cols"`
}

func validGrid(rows, cols int) bool {
	return rows >= 5 && rows <= 200 && cols >= 20 && cols <= 500
}

func (req sshRequest) valid() bool {
	return req.validLogin() && validGrid(req.Rows, req.Cols)
}

func (req sshRequest) validLogin() bool {
	address, err := netip.ParseAddr(req.Address)
	return err == nil && !address.IsUnspecified() && req.Port > 0 && req.Port <= 65535 &&
		req.User != "" && utf8.RuneCountInString(req.User) <= 128 &&
		!strings.HasPrefix(req.User, "-") && !strings.Contains(req.User, "@") &&
		strings.IndexFunc(req.User, func(c rune) bool { return unicode.IsSpace(c) || !unicode.IsPrint(c) }) < 0 &&
		utf8.RuneCountInString(req.Password) <= 4096 && !strings.ContainsAny(req.Password, "\x00\r\n")
}

func sshPasswordMethods(password string) []ssh.AuthMethod {
	answerUsed := false
	return []ssh.AuthMethod{
		ssh.Password(password),
		ssh.KeyboardInteractive(func(_, _ string, questions []string, echo []bool) ([]string, error) {
			if len(questions) == 0 {
				return nil, nil
			}
			if len(questions) != 1 || len(echo) != 1 || echo[0] || answerUsed {
				return nil, errors.New("SSH 服务器要求额外认证")
			}
			answerUsed = true
			return []string{password}, nil
		}),
	}
}

func sshLoginDenied(err error) bool {
	// x/crypto/ssh does not expose a client login rejection type. Match only
	// its locally generated final denial, never a server disconnect or EOF.
	denial := errors.Unwrap(err)
	return denial != nil && strings.HasPrefix(denial.Error(), "ssh: unable to authenticate, attempted methods [") &&
		strings.HasSuffix(denial.Error(), "], no supported methods remain")
}

func interactiveConfig(req sshRequest) *ssh.ClientConfig {
	return &ssh.ClientConfig{User: req.User, Auth: sshPasswordMethods(req.Password),
		HostKeyCallback: ssh.InsecureIgnoreHostKey()}
}
func serveSSH(input io.Reader, local net.Conn, req sshRequest) error {
	address := net.JoinHostPort(req.Address, strconv.Itoa(req.Port))
	remote, err := net.DialTimeout("tcp", address, setupTimeout)
	if err != nil {
		return errors.New("未能连接板卡的 SSH 服务")
	}
	defer remote.Close()
	if err := remote.SetDeadline(time.Now().Add(2 * setupTimeout)); err != nil {
		return err
	}
	// Interactive shells already accept replacement keys after reflashing.
	// Keep the authenticated connection through PTY setup. Identity-checked
	// command and file transfers keep their separate pinned host-key path.
	config := interactiveConfig(req)
	if err := local.SetReadDeadline(time.Now().Add(3 * setupTimeout)); err != nil {
		return err
	}
	connection, channels, requests, err := ssh.NewClientConn(remote, address, config)
	if err != nil {
		if sshLoginDenied(err) {
			return writeUARTFrame(local, frame{channel: sshAuthDenied})
		}
		return errors.New("SSH 连接或认证协商失败")
	}
	client := ssh.NewClient(connection, channels, requests)
	defer client.Close()
	if err := writeUARTFrame(local, frame{channel: readyChannel}); err != nil {
		return err
	}
	approval, err := readFrame(input)
	if err != nil {
		return nil
	}
	if approval.channel != readyChannel || len(approval.data) != 0 {
		return errors.New("工位未确认本次 SSH 连接")
	}
	if err := local.SetReadDeadline(time.Time{}); err != nil {
		return err
	}
	if err := remote.SetDeadline(time.Now().Add(setupTimeout)); err != nil {
		return err
	}
	return openSSHPTY(input, local, remote, client, req)
}

type sshOutput struct {
	channel byte
	local   net.Conn
	remote  net.Conn
	lock    *sync.Mutex
	bulk    bool
}

func (output sshOutput) Write(data []byte) (int, error) {
	output.lock.Lock()
	defer output.lock.Unlock()
	part := frame{channel: output.channel, data: data}
	var err error
	if output.bulk {
		err = part.write(output.local)
	} else {
		err = writeUARTFrame(output.local, part)
	}
	if err != nil {
		if output.bulk {
			// Wake the input relay so it closes this command channel. The
			// verified SSH connection can still be used for guarded cleanup.
			_ = output.local.Close()
		} else {
			_ = output.remote.Close()
		}
		return 0, err
	}
	return len(data), nil
}

func openSSHPTY(input io.Reader, local, remote net.Conn, client *ssh.Client, req sshRequest) error {
	session, err := client.NewSession()
	if err != nil {
		return errors.New("板卡未接受 SSH 会话")
	}
	defer session.Close()
	if err := session.RequestPty("xterm-256color", req.Rows, req.Cols, ssh.TerminalModes{}); err != nil {
		return errors.New("板卡未接受 SSH 终端")
	}
	stdin, err := session.StdinPipe()
	if err != nil {
		return err
	}
	var outputLock sync.Mutex
	// Shell starts the library output goroutines. Hold the writer lock
	// until the ready frame is sent, even when the prompt arrives first.
	err = func() error {
		outputLock.Lock()
		defer outputLock.Unlock()
		session.Stdout = sshOutput{stdoutChannel, local, remote, &outputLock, false}
		session.Stderr = sshOutput{stderrChannel, local, remote, &outputLock, false}
		if err := session.Shell(); err != nil {
			return errors.New("板卡未启动 SSH 交互 shell")
		}
		if err := remote.SetDeadline(time.Time{}); err != nil {
			return err
		}
		return writeUARTFrame(local, frame{channel: readyChannel})
	}()
	if err != nil {
		// Unblock a peer that sent output before shutdown.
		_ = remote.Close()
		return err
	}
	go relaySSHInput(input, stdin, session, remote)
	stopped := make(chan struct{})
	defer close(stopped)
	go keepSSHAlive(client, remote, stopped)
	err = session.Wait() // Wait joins both output writers before reporting EOF.
	var exit *ssh.ExitError
	var missing *ssh.ExitMissingError
	if err != nil && !errors.As(err, &exit) && !errors.As(err, &missing) {
		return errors.New("SSH 终端输出中断")
	}
	return writeUARTFrame(local, frame{channel: exitChannel})
}

func relaySSHInput(input io.Reader, stdin io.Writer, session *ssh.Session, remote net.Conn) {
	defer remote.Close()
	for {
		part, err := readFrame(input)
		if err != nil {
			return
		}
		// A withheld SSH window can block without a network syscall. Closing
		// the socket terminates the channel and any in-flight write.
		timer := time.AfterFunc(setupTimeout, func() { _ = remote.Close() })
		switch part.channel {
		case stdinChannel:
			_, err = stdin.Write(part.data)
		case resizeChannel:
			rows, cols := 0, 0
			if !resizePattern.Match(part.data) {
				err = errors.New("无效 SSH 终端尺寸")
			} else if _, err = fmt.Sscanf(string(part.data), "%dx%d,0x0\x00", &rows, &cols); err == nil {
				if validGrid(rows, cols) {
					err = session.WindowChange(rows, cols)
				} else {
					err = errors.New("无效 SSH 终端尺寸")
				}
			}
		default:
			err = errors.New("无效 SSH 输入类型")
		}
		timer.Stop()
		if err != nil {
			return
		}
	}
}

func keepSSHAlive(client *ssh.Client, remote net.Conn, stopped <-chan struct{}) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-stopped:
			return
		case <-ticker.C:
			timer := time.AfterFunc(90*time.Second, func() { _ = remote.Close() })
			_, _, err := client.SendRequest("keepalive@openssh.com", true, nil)
			timer.Stop()
			if err != nil {
				return
			}
		}
	}
}
