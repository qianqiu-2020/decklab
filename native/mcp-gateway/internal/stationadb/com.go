package stationadb

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"sync"
	"time"

	"decklab/mcp-gateway/internal/stationuart"
)

type comService struct {
	open  func(string) (stationuart.COMPort, error)
	mu    sync.RWMutex
	ports map[string]comAttachment
}

type comAttachment struct {
	port stationuart.COMPort
	ctx  context.Context
}

func (s *comService) capture(input *bufio.Reader, client net.Conn, req stationuart.CaptureRequest) error {
	port, err := s.open(req.Path)
	if errors.Is(err, stationuart.ErrCOMUnsupported) {
		return writeUARTFrame(client, frame{channel: comUnsupported})
	}
	if err != nil {
		return err
	}
	ctx, retire := context.WithCancel(context.Background())
	token := ""
	closePort := sync.OnceValue(func() error {
		s.mu.Lock()
		delete(s.ports, token)
		retire()
		s.mu.Unlock()
		return port.Close()
	})
	defer closePort()
	// CreateFile has reserved the single handle. The collector must now match
	// the live USB attachment before any settings are applied or I/O begins.
	if err := writeUARTFrame(client, frame{channel: readyChannel}); err != nil {
		return err
	}
	confirmation, err := readFrame(input)
	if err != nil {
		return nil
	}
	if confirmation.channel != readyChannel || len(confirmation.data) != 0 {
		return errors.New("工位未核实 Windows COM 设备身份")
	}
	if err := port.Configure(req); err != nil {
		if closeErr := closePort(); closeErr != nil {
			return closeErr
		}
		if errors.Is(err, stationuart.ErrCOMUnsupported) {
			return writeUARTFrame(client, frame{channel: comUnsupported})
		}
		return err
	}
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return err
	}
	token = hex.EncodeToString(secret[:])
	s.mu.Lock()
	s.ports[token] = comAttachment{port: port, ctx: ctx}
	s.mu.Unlock()
	if err := writeUARTFrame(client, frame{readyChannel, []byte(token)}); err != nil {
		return err
	}
	if err := client.SetReadDeadline(time.Time{}); err != nil {
		return err
	}
	stop := make(chan struct{})
	go func() {
		_, _ = input.ReadByte()
		close(stop)
		_ = closePort()
	}()
	readError := readCOM(client, port, stop)
	if err := closePort(); err != nil {
		return err
	}
	if readError != nil {
		if err := writeUARTFrame(client, frame{errorChannel, []byte(readError.Error())}); err != nil {
			return nil
		}
	}
	return writeUARTFrame(client, frame{channel: exitChannel})
}

func readCOM(client net.Conn, port stationuart.COMPort, stop <-chan struct{}) error {
	buffer := make([]byte, 65536)
	checked := time.Now()
	for {
		n, err := port.Read(buffer)
		if n > 0 {
			if err := writeUARTFrame(client, frame{stdoutChannel, buffer[:n]}); err != nil {
				return err
			}
			checked = time.Now()
		}
		select {
		case <-stop:
			return nil
		default:
		}
		if err != nil {
			return err
		}
		if time.Since(checked) >= 30*time.Second {
			if err := writeUARTFrame(client, frame{channel: uartHealth}); err != nil {
				return err
			}
			checked = time.Now()
		}
	}
}

func (s *comService) write(input io.Reader, client net.Conn, token string) error {
	s.mu.RLock()
	port := s.ports[token].port
	s.mu.RUnlock()
	if port == nil {
		return errors.New("Windows COM 连接已结束，拒绝写入")
	}
	if err := writeUARTFrame(client, frame{channel: readyChannel}); err != nil {
		return err
	}
	pending, err := readFrame(input)
	if err != nil || pending.channel != stdinChannel || len(pending.data) == 0 {
		return errors.New("Windows COM 写入数据无效")
	}
	n, err := port.Write(pending.data)
	if err != nil {
		return errors.New("Windows COM 写入失败，可能已发送部分内容")
	}
	var count [4]byte
	binary.LittleEndian.PutUint32(count[:], uint32(n))
	return writeUARTFrame(client, frame{comWritten, count[:]})
}

func (s *comService) writeGuarded(input io.Reader, client net.Conn, token string) error {
	s.mu.RLock()
	attachment := s.ports[token]
	s.mu.RUnlock()
	if attachment.port == nil || attachment.ctx.Err() != nil {
		return errors.New("Windows COM 连接已结束，拒绝写入")
	}
	port, ok := attachment.port.(stationuart.GuardedCOMPort)
	if !ok {
		return stationuart.ErrCOMUnsupported
	}
	return runGuardedCOMWrite(input, client, attachment.ctx, port)
}
