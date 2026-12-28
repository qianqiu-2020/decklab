package stationdesktop

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image/png"
	"io"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"decklab/mcp-gateway/internal/stationexec"
)

const MaxMessage = 12 << 20
const workerTimeout = 25 * time.Second

var ErrWorker = errors.New("desktop worker did not confirm the operation")
var ErrMissing = errors.New("desktop component unavailable")

// A worker owns one RDP or VNC transport for its whole lifetime. Commands
// are serialized. Event delivery must not block receipt or shutdown traffic.
type Worker struct {
	cmd          *exec.Cmd
	stream       *wayVNCStream
	in           io.WriteCloser
	out          io.ReadCloser
	reply        chan Object
	events       chan Object
	done         chan struct{}
	once         sync.Once
	mu           sync.Mutex
	id           int
	helper       []string
	capabilities Object
}

func executable(path string) string {
	if path != "" {
		return path
	}
	if runtime.GOOS == "darwin" {
		self, err := os.Executable()
		if err != nil || runtime.GOARCH != "arm64" {
			return ""
		}
		return MacExecutable(filepath.Dir(self))
	}
	if p := os.Getenv("DECKLAB_DESKTOP_WORKER"); p != "" {
		return p
	}
	self, _ := os.Executable()
	name := "decklab-mcp-worker"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	for _, dir := range []string{filepath.Dir(self), filepath.Join(filepath.Dir(self), "desktop-worker"), filepath.Join(filepath.Dir(self), "mcp-runtime")} {
		p := filepath.Join(dir, name)
		if info, e := os.Stat(p); e == nil && info.Mode().IsRegular() {
			return p
		}
	}
	return ""
}

// Only the provider-specific fields cross the private pipe. In particular
// the console credential file and reservation identity stay in the collector.
func Open(ctx context.Context, path string, config Object) (*Worker, Object, error) {
	return open(ctx, path, config, nil)
}

func open(ctx context.Context, path string, config Object, stream *wayVNCStream) (*Worker, Object, error) {
	w := &Worker{stream: stream, done: make(chan struct{}), reply: make(chan Object, 1), events: make(chan Object, 4)}
	if config["provider"] == "helper" {
		args, _ := config["argv"].([]any)
		for _, v := range args {
			a, ok := v.(string)
			if !ok {
				return nil, nil, invalidConfig
			}
			w.helper = append(w.helper, a)
		}
		if len(w.helper) == 0 || !filepath.IsAbs(w.helper[0]) {
			return nil, nil, invalidConfig
		}
		if _, e := w.Call(ctx, Object{"action": "status"}); e != nil {
			return nil, nil, e
		}
		return w, nil, nil
	}
	path = executable(path)
	if !filepath.IsAbs(path) {
		return nil, nil, ErrMissing
	}
	w.cmd = exec.Command(path, "--desktop-worker")
	stationexec.NoWindow(w.cmd)
	w.cmd.Env = append(os.Environ(), "ADB_SERVER_SOCKET=tcp:5037")
	var err error
	if w.in, err = w.cmd.StdinPipe(); err != nil {
		return nil, nil, ErrWorker
	}
	if w.out, err = w.cmd.StdoutPipe(); err != nil {
		w.in.Close()
		return nil, nil, ErrWorker
	}
	params := Object{}
	if stream != nil {
		params["ssh_vnc_pipes"], err = stream.start(w.cmd)
	} else {
		err = w.cmd.Start()
	}
	if err != nil {
		w.in.Close()
		w.out.Close()
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil, ErrMissing
		}
		return nil, nil, ErrWorker
	}
	go func() {
		defer close(w.done)
		if stream != nil {
			stream.readWorker(w)
		} else {
			w.read()
		}
	}()
	for _, k := range []string{"provider", "engine", "secret_url", "width", "height", "text_input", "certificate_sha256", "certificate_policy", "transport", "usb_vnc_argv", "usb_rdp_endpoint", "usb_rdp_handover_argv"} {
		if has(config, k) {
			params[k] = config[k]
		}
	}
	// The worker also has a first-frame deadline. If our timer wins it
	// cannot send a diagnosis before we close the pipe. Capture the cause
	// before cleanup, without masking a native response or a cancellation.
	connect, cancel := context.WithTimeout(ctx, workerTimeout)
	result, e := w.exchange(connect, Object{"config": params})
	timedOut := connect.Err() == context.DeadlineExceeded
	cancel()
	w.capabilities, _ = result["capabilities"].(Object)
	if e != nil || w.capabilities == nil {
		w.Close()
		detail, _ := result["error_details"].(Object)
		if detail == nil {
			detail = Object{"stage": "connect", "code": "desktop-connection-failed", "provider": config["provider"]}
			if timedOut && result == nil {
				detail["code"] = "desktop-connection-timeout"
			}
		}
		if u, e := connectionURL(config); e == nil && u.Hostname() != "" {
			port := u.Port()
			if port == "" {
				port = "5900"
				if config["provider"] == "rdp" {
					port = "3389"
				}
			}
			detail["endpoint"] = net.JoinHostPort(u.Hostname(), port)
		}
		return nil, detail, ErrWorker
	}
	return w, nil, nil
}

func (w *Worker) read() {
	defer w.cmd.Wait()
	defer w.out.Close()
	defer w.in.Close()
	scan := bufio.NewScanner(w.out)
	scan.Buffer(make([]byte, 65536), MaxMessage)
	for scan.Scan() {
		var message Object
		d := json.NewDecoder(bytes.NewReader(scan.Bytes()))
		d.UseNumber()
		if d.Decode(&message) != nil || d.Decode(new(any)) != io.EOF {
			return
		}
		switch message["type"] {
		case "reply":
			select {
			case w.reply <- message:
			default:
				return
			}
		case "event":
			event, ok := message["event"].(Object)
			if !ok || event["type"] == "closed" {
				return
			}
			select {
			case w.events <- event:
			default:
				// Deltas after a discarded region are not drawable. Request a full
				// resynchronization from the native worker on the command channel.
				for len(w.events) > 0 {
					select {
					case <-w.events:
					default:
					}
				}
				w.events <- Object{"type": "resync"}
			}
		default:
			return
		}
	}
}

func (w *Worker) Capabilities() Object  { return w.capabilities }
func (w *Worker) Events() <-chan Object { return w.events }
func (w *Worker) Done() <-chan struct{} { return w.done }

func (w *Worker) Close() {
	w.once.Do(func() {
		if w.cmd == nil {
			close(w.done)
			return
		}
		w.in.Close()
		select {
		case <-w.done:
			return
		case <-time.After(1500 * time.Millisecond):
			_ = w.cmd.Process.Kill()
			_ = w.out.Close()
			<-w.done
		}
	})
}

func (w *Worker) Call(parent context.Context, command Object) (Object, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	ctx, cancel := context.WithTimeout(parent, workerTimeout)
	defer cancel()
	return w.exchange(ctx, command)
}

// Only open (before publication) and Call (holding mu) send requests.
func (w *Worker) exchange(ctx context.Context, command Object) (Object, error) {
	select {
	case <-ctx.Done():
		return nil, ErrWorker
	case <-w.done:
		return nil, ErrWorker
	default:
	}
	if w.stream != nil && !w.stream.allows(command) {
		return nil, ErrWorker
	}
	if w.cmd == nil {
		return w.runHelper(ctx, command)
	}
	w.id++
	data := maps.Clone(command)
	data["id"] = w.id
	// Closing a stalled pipe also terminates this session. A late reply can
	// never accidentally acknowledge the next request.
	stop := context.AfterFunc(ctx, func() { _ = w.cmd.Process.Kill() })
	defer stop()
	if json.NewEncoder(w.in).Encode(data) != nil {
		return nil, ErrWorker
	}
	var result Object
	select {
	case result = <-w.reply:
	case <-w.done:
		select {
		case result = <-w.reply:
		default:
			return nil, ErrWorker
		}
	case <-ctx.Done():
		return nil, ErrWorker
	}
	if integer(result["id"]) != w.id || result["ok"] != true {
		return result, ErrWorker
	}
	if stream := w.stream; stream != nil {
		if !stream.allows(command) {
			return nil, ErrWorker
		}
		// A cancelled session is being closed, not merely hidden. Only
		// attest to final release after the SSH command has exited cleanly.
		if command["action"] == "stop_live" && stream.lifetime.Err() != nil {
			w.Close()
			if !stream.cleanExit || ctx.Err() != nil {
				return nil, ErrWorker
			}
		}
	}
	return result, nil
}

type boundedOutput struct{ b bytes.Buffer }

func (o *boundedOutput) Write(b []byte) (int, error) {
	if len(b) > MaxMessage-o.b.Len() {
		return 0, ErrWorker
	}
	return o.b.Write(b)
}
func (w *Worker) runHelper(ctx context.Context, command Object) (Object, error) {
	var status Object
	if command["action"] == "screenshot" {
		var e error
		status, e = w.runHelper(ctx, Object{"action": "status"})
		if e != nil {
			return nil, e
		}
	}
	data, _ := json.Marshal(command)
	cmd := exec.CommandContext(ctx, w.helper[0], w.helper[1:]...)
	stationexec.NoWindow(cmd)
	out := new(boundedOutput)
	cmd.Stdin, cmd.Stdout = bytes.NewReader(data), out
	cmd.WaitDelay = time.Second
	var reply Object
	if cmd.Run() != nil || json.Unmarshal(out.b.Bytes(), &reply) != nil || reply["ok"] != true {
		return nil, ErrWorker
	}
	if status != nil {
		reply["generation"] = status["generation"]
		if status["generation"] == nil {
			p, _ := status["profile"].(Object)
			reply["generation"] = []any{p["boot_id"], p["WAYLAND_DISPLAY"], status["connector"]}
		}
	}
	return reply, nil
}

type Mode struct {
	Width, Height int
	Generation    string
}

func CheckPNG(data Object, region bool) (Mode, error) {
	encoded := str(data, "png_base64")
	if len(encoded) > base64.StdEncoding.EncodedLen(8<<20) {
		return Mode{}, ErrWorker
	}
	raw, e := base64.StdEncoding.DecodeString(encoded)
	if e != nil || len(raw) > 8<<20 {
		return Mode{}, ErrWorker
	}
	info, e := png.DecodeConfig(bytes.NewReader(raw))
	prefix := ""
	if region {
		prefix = "rect_"
	}
	if e != nil || info.Width < 1 || info.Height < 1 || info.Width > 8192 || info.Height > 8192 || info.Width*info.Height > 32<<20 ||
		has(data, prefix+"width") && integer(data[prefix+"width"]) != info.Width || has(data, prefix+"height") && integer(data[prefix+"height"]) != info.Height {
		return Mode{}, ErrWorker
	}
	generation, _ := json.Marshal(data["generation"])
	return Mode{info.Width, info.Height, string(generation)}, nil
}
