package stationadb

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"strconv"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/ssh"
)

type sshCommandConnection struct {
	client *ssh.Client
	remote net.Conn
}

type sshCommandService struct {
	mu          sync.RWMutex
	connections map[string]*sshCommandConnection
}

func sshPinnedConfig(req sshRequest, rows [][]string) (*ssh.ClientConfig, error) {
	keys := make(map[string]bool)
	keyTypes := make(map[string]bool)
	for _, row := range rows {
		if len(row) != 2 {
			continue
		}
		raw, err := base64.StdEncoding.Strict().DecodeString(row[1])
		if err != nil {
			continue
		}
		key, err := ssh.ParsePublicKey(raw)
		if err == nil && key.Type() == row[0] {
			keys[string(key.Marshal())] = true
			keyTypes[key.Type()] = true
		}
	}
	var algorithms []string
	for _, algorithm := range ssh.SupportedAlgorithms().HostKeys {
		switch algorithm {
		case ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSASHA512:
			if keyTypes[ssh.KeyAlgoRSA] {
				algorithms = append(algorithms, algorithm)
			}
		case ssh.CertAlgoRSASHA256v01, ssh.CertAlgoRSASHA512v01:
			if keyTypes[ssh.CertAlgoRSAv01] {
				algorithms = append(algorithms, algorithm)
			}
		default:
			if keyTypes[algorithm] {
				algorithms = append(algorithms, algorithm)
			}
		}
	}
	if len(algorithms) == 0 {
		return nil, errors.New("未读到与本板身份匹配的 SSH 主机公钥")
	}
	return &ssh.ClientConfig{
		User: req.User, Auth: sshPasswordMethods(req.Password), HostKeyAlgorithms: algorithms,
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			if !keys[string(key.Marshal())] {
				return errors.New("SSH 主机公钥与板卡记录不符")
			}
			return nil
		},
	}, nil
}

func (service *sshCommandService) prepare(input io.Reader, local net.Conn, req sshRequest, keys [][]string) error {
	config, err := sshPinnedConfig(req, keys)
	if err != nil {
		return err
	}
	address := net.JoinHostPort(req.Address, strconv.Itoa(req.Port))
	remote, err := net.DialTimeout("tcp", address, setupTimeout)
	if err != nil {
		return errors.New("未能连接板卡的 SSH 服务")
	}
	defer remote.Close()
	if err := remote.SetDeadline(time.Now().Add(2 * setupTimeout)); err != nil {
		return err
	}
	if err := local.SetReadDeadline(time.Time{}); err != nil {
		return err
	}
	// This authenticated socket owns the connection without sending commands.
	// Closing it cancels authentication or releases every child SSH channel.
	released := make(chan struct{})
	go func() {
		var unused [1]byte
		_, _ = input.Read(unused[:])
		_ = remote.Close()
		close(released)
	}()
	connection, channels, requests, err := ssh.NewClientConn(remote, address, config)
	if err != nil {
		if sshLoginDenied(err) {
			return writeUARTFrame(local, frame{channel: sshAuthDenied})
		}
		return errors.New("无法建立经主机公钥验证的 SSH 连接")
	}
	client := ssh.NewClient(connection, channels, requests)
	defer client.Close()
	if err := remote.SetDeadline(time.Time{}); err != nil {
		return err
	}
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return err
	}
	token := hex.EncodeToString(secret[:])
	service.mu.Lock()
	service.connections[token] = &sshCommandConnection{client, remote}
	service.mu.Unlock()
	defer func() {
		service.mu.Lock()
		delete(service.connections, token)
		service.mu.Unlock()
	}()
	if err := writeUARTFrame(local, frame{readyChannel, []byte(token)}); err != nil {
		return err
	}
	disconnected := make(chan struct{})
	go func() {
		_ = client.Wait()
		close(disconnected)
	}()
	stopped := make(chan struct{})
	defer close(stopped)
	go keepSSHAlive(client, remote, stopped)
	select {
	case <-released:
	case <-disconnected:
	}
	return nil
}

func (service *sshCommandService) start(input io.Reader, local net.Conn, token string) error {
	service.mu.RLock()
	connection := service.connections[token]
	service.mu.RUnlock()
	if connection == nil {
		return errors.New("已核实的 SSH 连接已结束")
	}
	if err := local.SetReadDeadline(time.Now().Add(setupTimeout)); err != nil {
		return err
	}
	if err := writeUARTFrame(local, frame{channel: readyChannel}); err != nil {
		return err
	}
	start, err := readFrame(input)
	if err != nil {
		return nil
	}
	if start.channel != commandStart || len(start.data) == 0 || len(start.data) > commandLimit ||
		!utf8.Valid(start.data) || bytes.IndexByte(start.data, 0) >= 0 {
		return errors.New("SSH 命令启动参数无效")
	}
	if err := local.SetReadDeadline(time.Time{}); err != nil {
		return err
	}
	return connection.execute(input, local, string(start.data))
}

func (connection *sshCommandConnection) execute(input io.Reader, local net.Conn, command string) error {
	setup := time.AfterFunc(setupTimeout, func() { _ = connection.remote.Close() })
	defer setup.Stop()
	session, err := connection.client.NewSession()
	if err != nil {
		return errors.New("SSH transport disconnected before opening the command channel")
	}
	defer session.Close()
	stdin, err := session.StdinPipe()
	if err != nil {
		return err
	}
	var outputLock sync.Mutex
	err = func() error {
		outputLock.Lock()
		defer outputLock.Unlock()
		session.Stdout = sshOutput{stdoutChannel, local, connection.remote, &outputLock, true}
		session.Stderr = sshOutput{stderrChannel, local, connection.remote, &outputLock, true}
		if err := session.Start(command); err != nil {
			return errors.New("SSH 未确认启动命令")
		}
		setup.Stop()
		if err := writeUARTFrame(local, frame{channel: commandStarted}); err != nil {
			return err
		}
		// File consumers can apply backpressure between blocks. Closing the
		// local command socket interrupts a blocked output write.
		return local.SetWriteDeadline(time.Time{})
	}()
	if err != nil {
		return err
	}
	finished := make(chan struct{})
	markFinished := sync.OnceFunc(func() { close(finished) })
	defer markFinished()
	go connection.relayCommandInput(input, stdin, session, finished)
	err = session.Wait()
	markFinished()
	status := 0
	if err != nil {
		var exited *ssh.ExitError
		if !errors.As(err, &exited) || exited.ExitStatus() < 0 || exited.ExitStatus() > 255 {
			return errors.New("SSH transport disconnected before exit status")
		}
		status = exited.ExitStatus()
	}
	return writeUARTFrame(local, frame{exitChannel, []byte{byte(status)}})
}

func (connection *sshCommandConnection) relayCommandInput(input io.Reader, stdin io.WriteCloser,
	session *ssh.Session, finished <-chan struct{},
) {
	closeWhileActive := func() {
		select {
		case <-finished:
		default:
			_ = connection.remote.Close()
		}
	}
	closed, writable := false, true
	for {
		part, err := readFrame(input)
		if err != nil || closed || (part.channel != stdinChannel && (part.channel != closeStdin || len(part.data) != 0)) {
			break
		}
		closed = part.channel == closeStdin
		if writable {
			timer := time.AfterFunc(30*time.Second, closeWhileActive)
			if closed {
				err = stdin.Close()
			} else {
				_, err = stdin.Write(part.data)
			}
			timer.Stop()
			writable = err == nil
		}
	}
	select {
	case <-finished:
		return
	default:
	}
	// Prefer closing just the command channel so guarded transfer cleanup can
	// reuse the verified connection. A peer withholding close cannot leave it
	// around indefinitely. A failed connection is never reauthenticated here.
	timer := time.AfterFunc(setupTimeout, closeWhileActive)
	_ = session.Close()
	<-finished
	timer.Stop()
}
