// Command decklab-mcp-worker runs a single desktop transport. Configuration,
// including credentials, is read from the inherited private pipe only.
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
)

type object = map[string]any

type config struct {
	Provider  string    `json:"provider"`
	Engine    string    `json:"engine"`
	URL       string    `json:"secret_url"`
	Width     *int      `json:"width"`
	Height    *int      `json:"height"`
	TextInput string    `json:"text_input"`
	Pin       string    `json:"certificate_sha256"`
	Policy    string    `json:"certificate_policy"`
	Transport string    `json:"transport"`
	USBVNC    []string  `json:"usb_vnc_argv"`
	SSHVNC    []uintptr `json:"ssh_vnc_pipes"`
	USBRDP    string    `json:"usb_rdp_endpoint"`
	Handover  []string  `json:"usb_rdp_handover_argv"`
}

type input struct {
	Type           string `json:"type"`
	X, Y           *int
	EndX           *int `json:"end_x"`
	EndY           *int `json:"end_y"`
	Button         string
	Buttons, Steps *int
	Code           string
	Keys           []string
	Keysym         uint32
	Down           *bool
	Text           *string
}

type command struct {
	ID     int64
	Config *config
	Action string
	Input  *input
	input
}

var errConfig = errors.New("invalid server-side desktop configuration")
var errAuth = errors.New("desktop authentication failed")
var errInput = errors.New("invalid desktop input")
var errRuntime = errors.New("desktop runtime unavailable")

type key struct {
	value   uint32
	unicode bool
}

// One transport belongs to one authenticated connection. Only the command
// loop issues input. The separate reader may update frames and clipboard.
type transport interface {
	snapshot() error
	subscribe(bool) error
	pointer(x, y, buttons, wheel int) error
	namedKey(name string) (key, error)
	liveKey(code string, keysym uint32) (key, error)
	sendKey(key, bool) error
	text(text string, secret bool) error
	readClipboard() (string, bool, error)
	writeClipboard(string) error
	release() error
	close()
}

type session struct {
	transport
	frames   *frames
	encoding string
	live     bool
	buttons  int
}

func (s *session) capabilities(discrete bool) object {
	clipboard := object{"read": true, "write": true, "encoding": s.encoding}
	if discrete {
		clipboard["discrete_write"] = true
	}
	return object{"live": true, "pointer": true, "key": true, "text": true, "clipboard": clipboard}
}

func (s *session) open(c config) error {
	if c.SSHVNC != nil && c.Provider != "vnc" {
		return errConfig
	}
	var err error
	switch c.Provider {
	case "vnc":
		s.encoding = "latin-1"
		s.transport, err = openVNC(c, s.frames)
	case "rdp":
		s.encoding = "utf-8"
		s.transport, err = openRDP(c, s.frames)
	default:
		return errConfig
	}
	return err
}

func (s *session) call(c command) (object, error) {
	if s.frames.bounds().Empty() {
		return nil, errClosed
	}
	reply := object{}
	switch c.Action {
	case "screenshot":
		if !s.live {
			if err := s.snapshot(); err != nil {
				return nil, err
			}
		}
		return s.frames.screenshot()
	case "start_live":
		floor, err := s.frames.live(true)
		if err != nil {
			return nil, err
		}
		if err = s.subscribe(true); err != nil {
			return nil, err
		}
		s.live = true
		return object{"capabilities": s.capabilities(false), "sequence_floor": floor}, nil
	case "resync_live":
		s.frames.resync()
	case "stop_live", "release_all":
		if c.Action == "stop_live" {
			s.live = false
			_, _ = s.frames.live(false)
			if err := s.subscribe(false); err != nil {
				return nil, err
			}
		}
		if err := s.releaseInput(); err != nil {
			return nil, err
		}
		reply["release_confirmed"] = true
	case "clipboard_read":
		text, available, err := s.readClipboard()
		if err != nil {
			return nil, err
		}
		reply["encoding"], reply["available"] = s.encoding, available
		if available {
			if !validClipboard(text) {
				return nil, errInput
			}
			reply["text"] = text
		}
	case "clipboard_write":
		if c.Text == nil || !validClipboard(*c.Text) {
			return nil, errInput
		}
		return reply, s.writeClipboard(*c.Text)
	case "live_input":
		if !s.live || c.Input == nil {
			return nil, errInput
		}
		return reply, s.liveInput(*c.Input)
	default:
		return reply, s.discrete(c.Action, c.input)
	}
	return reply, nil
}

func failure(c *config, err error) object {
	// Native libraries, URL errors and server-supplied failure strings can
	// contain credentials. Expose a static reason and machine-readable stage.
	d := object{"code": "desktop-connection-failed", "reason": "desktop connection failed", "stage": "connect", "exception": "ConnectionError"}
	if c != nil && (c.Provider == "rdp" || c.Provider == "vnc") {
		d["provider"] = c.Provider
		if c.Provider == "rdp" {
			d["engine"] = "freerdp"
		} else {
			d["engine"] = "vnc"
		}
	}
	var dns *net.DNSError
	var timeout net.Error
	var native *nativeError
	switch {
	case errors.Is(err, errConfig):
		d["code"], d["reason"], d["stage"] = "desktop-configuration-failed", errConfig.Error(), "configuration"
	case errors.Is(err, errAuth):
		d["code"], d["reason"], d["stage"] = "desktop-authentication-failed", errAuth.Error(), "authentication"
	case errors.Is(err, errRuntime):
		d["code"], d["reason"], d["stage"] = "desktop-runtime-failed", errRuntime.Error(), "runtime"
	case errors.As(err, &dns):
		d["code"], d["reason"], d["stage"] = "desktop-dns-failed", "desktop address resolution failed", "dns"
	case errors.Is(err, syscall.ECONNREFUSED):
		d["code"], d["reason"], d["stage"] = "desktop-connection-refused", "desktop connection refused", "tcp"
	case errors.As(err, &timeout) && timeout.Timeout():
		d["code"], d["reason"] = "desktop-connection-timeout", "desktop connection timed out"
	case errors.As(err, &native):
		native.describe(d)
	}
	return d
}

const maxRequest = 512 << 10

func run(in io.Reader, out io.Writer) error {
	s := session{frames: newFrames()}
	var mu sync.Mutex
	enc := json.NewEncoder(out)
	emit := func(v object) error {
		mu.Lock()
		defer mu.Unlock()
		return enc.Encode(v)
	}
	done := make(chan struct{})
	started := false
	defer func() {
		// Release live input while the native transport can still send UP.
		// Closing RDP first interrupts the connection.
		if s.live {
			_ = s.releaseInput()
		}
		s.frames.close()
		if s.transport != nil {
			s.close()
		}
		if started {
			<-done
		}
	}()
	reader := bufio.NewReaderSize(in, maxRequest+1)
	for {
		line, err := reader.ReadSlice('\n')
		if err == io.EOF && len(line) == 0 {
			return nil
		}
		var c command
		var reply object
		first := s.transport == nil
		switch {
		case err != nil || len(line) > maxRequest || !utf8.Valid(line) || json.Unmarshal(line, &c) != nil || c.ID < 1:
			err = errInput
		case first && c.Config == nil, !first && c.Config != nil:
			err = errConfig
		case first:
			err = s.open(*c.Config)
			reply = object{"capabilities": s.capabilities(true)}
		default:
			reply, err = s.call(c)
		}
		if err != nil {
			message := object{"type": "reply", "id": c.ID, "ok": false, "error": "native desktop request failed"}
			if first {
				message["error_details"] = failure(c.Config, err)
			}
			return emit(message)
		}
		reply["type"], reply["id"], reply["ok"] = "reply", c.ID, true
		if err := emit(reply); err != nil {
			return err
		}
		if first {
			started = true
			go func() {
				defer close(done)
				s.frames.stream(func(event object) error { return emit(object{"type": "event", "event": event}) })
			}()
		}
	}
}

func main() {
	if len(os.Args) != 2 || os.Args[1] != "--desktop-worker" && !(runtime.GOOS == "windows" && os.Args[1] == "desktop-worker") {
		fmt.Fprintln(os.Stderr, "expected --desktop-worker")
		os.Exit(2)
	}
	// An event written to a vanished collector must not interrupt key release.
	if runtime.GOOS != "windows" {
		signal.Ignore(syscall.SIGPIPE)
	}
	// Commands are serialized. Keep watching the private pipe while a
	// handshake, native call or snapshot is blocked. Give normal cleanup
	// the same grace period as the collector's Worker.Close.
	r, w := io.Pipe()
	go func() {
		_, err := io.Copy(w, os.Stdin)
		_ = w.CloseWithError(err)
		time.Sleep(1500 * time.Millisecond)
		os.Exit(1)
	}()
	if run(r, os.Stdout) != nil {
		os.Exit(1)
	}
}
