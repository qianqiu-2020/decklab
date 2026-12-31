package stationlink

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/stationusb"
	"decklab/mcp-gateway/internal/strictjson"
)

const maxFrame = 16 << 10

var (
	ErrDriver   = errors.New("channel driver unavailable or invalid reply")
	ErrIdentity = errors.New("channel resource or connection changed")
	ErrCleanup  = errors.New("channel driver cleanup unconfirmed")
)

// Session owns one driver process and a single in-order request stream.
// Never reuse this stream after an interrupted or unconfirmed exchange.
type Session struct {
	spec      Spec
	identity  Identity
	id        string
	in, out   *os.File
	reader    *bufio.Reader
	next      int
	gate      chan struct{}
	waited    chan struct{}
	stop      func() bool
	closing   atomic.Bool
	stopOnce  sync.Once
	closeOnce sync.Once
	cleanup   error
}

func (s Spec) start(ctx context.Context) (*Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(s.argv) == 0 || s.program == nil {
		return nil, ErrDriver
	}
	// Require a fresh Load after a local upgrade. Never silently substitute
	// another executable between discovery and opening the resource.
	current := trustedProgram(s.argv[0])
	if current == nil || !os.SameFile(s.program, current) || current.Size() != s.program.Size() || !current.ModTime().Equal(s.program.ModTime()) {
		return nil, ErrDriver
	}
	stdin, in, err := os.Pipe()
	if err != nil {
		return nil, ErrDriver
	}
	defer stdin.Close()
	out, stdout, err := os.Pipe()
	if err != nil {
		in.Close()
		return nil, ErrDriver
	}
	defer stdout.Close()
	cmd := exec.Command(s.argv[0], s.argv[1:]...)
	cmd.Dir, cmd.Stdin, cmd.Stdout = filepath.Dir(s.argv[0]), stdin, stdout
	// Never inherit workstation credentials, loader options or a user PATH.
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	if runtime.GOOS == "windows" {
		cmd.Env = []string{}
		for _, key := range []string{"SystemRoot", "WINDIR", "TEMP", "TMP"} {
			if v, ok := os.LookupEnv(key); ok {
				cmd.Env = append(cmd.Env, key+"="+v)
			}
		}
	}
	stop, err := stationflash.StartBoardHelper(cmd)
	if err != nil {
		in.Close()
		out.Close()
		return nil, ErrDriver
	}
	w := &Session{spec: s, in: in, out: out, reader: bufio.NewReaderSize(out, maxFrame),
		gate: make(chan struct{}, 1), waited: make(chan struct{}), stop: stop}
	go func() {
		_ = cmd.Wait()
		close(w.waited)
	}()
	return w, nil
}

// Done signals process exit. Owners still call Close to confirm that all
// descendants have stopped before returning the resource to the collector.
func (w *Session) Done() <-chan struct{} { return w.waited }

func (w *Session) shutdown() error {
	w.closing.Store(true)
	w.stopOnce.Do(func() {
		// Kill the process group before closing a potentially blocked pipe.
		clean := w.stop()
		w.in.Close()
		w.out.Close()
		select {
		case <-w.waited:
		case <-time.After(time.Second):
			clean = false
		}
		if !clean {
			w.cleanup = ErrCleanup
		}
	})
	return w.cleanup
}

// Close is safe during a blocked Call. Only an idle driver gets a graceful
// close request. Cleanup of the process group is required in both cases.
func (w *Session) Close() error {
	w.closeOnce.Do(func() {
		if !w.closing.Swap(true) && w.id != "" {
			select {
			case w.gate <- struct{}{}:
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				_, _ = w.exchange(ctx, "link.close", object{"session_id": w.id})
				cancel()
				<-w.gate
			default:
			}
		}
	})
	return w.shutdown()
}

func (w *Session) exchange(ctx context.Context, method string, params object) (object, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	w.next++
	message, err := json.Marshal(object{"jsonrpc": "2.0", "id": w.next, "method": method, "params": params})
	if err != nil || len(message)+1 > maxFrame {
		return nil, ErrParams
	}
	// The driver may stop reading stdin. The deadline must cover Writes as
	// well as Reads, and a late response must never satisfy the next Call.
	cancelIO := context.AfterFunc(ctx, func() { _ = w.shutdown() })
	defer cancelIO()
	message = append(message, '\n')
	if n, err := w.in.Write(message); err != nil || n != len(message) {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, ErrDriver
	}
	line, err := w.reader.ReadSlice('\n')
	if !cancelIO() || ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil || !utf8.Valid(line) {
		return nil, ErrDriver
	}
	v, err := strictjson.Decode(line)
	reply, _ := v.(object)
	res, ok := reply["result"].(object)
	if err != nil || !ok || len(reply) != 3 || reply["jsonrpc"] != "2.0" || reply["id"] != json.Number(strconv.Itoa(w.next)) {
		return nil, ErrDriver
	}
	return res, nil
}

func (s Spec) identity(v any) (Identity, error) {
	m, _ := v.(object)
	id := Identity{Resource: text(m["resource"]), Generation: text(m["generation"]), Serial: text(m["serial"]), USBPath: text(m["usb_path"])}
	if !only(m, "resource", "generation", "serial", "usb_path") || id.Resource != s.Resource ||
		!opaque.MatchString(id.Generation) || !public(id.Generation, 128) || m["serial"] != nil && id.Serial != m["serial"] ||
		m["usb_path"] != nil && !stationusb.ValidPath(id.USBPath) {
		return Identity{}, ErrIdentity
	}
	switch s.Binding {
	case "manual":
		if s.PortMode {
			id.Serial = ""
			break
		}
		if s.Serial != "" && (!validSerial(s.Serial) || id.Serial != "" && id.Serial != s.Serial) {
			return Identity{}, ErrIdentity
		}
		// The collector decides when to bind a manual channel. A driver
		// reporting a serial must never silently create a manual association.
		id.Serial = s.Serial
	case "auto":
		if !validSerial(id.Serial) {
			return Identity{}, ErrIdentity
		}
	case "standalone":
		if id.Serial != "" {
			return Identity{}, ErrIdentity
		}
	default:
		return Identity{}, ErrIdentity
	}
	return id, nil
}

func (w *Session) describe(ctx context.Context) (Identity, error) {
	m, err := w.exchange(ctx, "link.describe", object{"version": 1})
	if err != nil {
		return Identity{}, err
	}
	actions, ok := m["actions"].([]any)
	if !only(m, "version", "type", "protocol", "actions", "identity") || m["version"] != json.Number("1") ||
		m["type"] != w.spec.Type || m["protocol"] != w.spec.Protocol || !ok || len(actions) != len(w.spec.Actions) {
		return Identity{}, ErrDriver
	}
	available := make(map[string]bool)
	for _, a := range w.spec.Actions {
		available[a.ID] = true
	}
	for _, item := range actions {
		id := text(item)
		if !available[id] {
			return Identity{}, ErrDriver
		}
		delete(available, id)
	}
	return w.spec.identity(m["identity"])
}

// Discover makes one non-mutating observation. The driver must be able to
// describe the attachment without opening a control session.
func (s Spec) Discover(parent context.Context) (Identity, error) {
	ctx, cancel := context.WithTimeout(parent, s.timeout)
	defer cancel()
	w, err := s.start(ctx)
	if err != nil {
		return Identity{}, err
	}
	id, err := w.describe(ctx)
	if cleanup := w.shutdown(); cleanup != nil {
		return Identity{}, cleanup
	}
	return id, err
}

// Open rechecks discovery and opens the exact attachment in one process.
// The context covers setup only. The caller owns the returned session.
func (s Spec) Open(parent context.Context, id Identity, sessionID string) (*Session, error) {
	if !opaque.MatchString(sessionID) {
		return nil, ErrParams
	}
	if id.Resource != s.Resource || !opaque.MatchString(id.Generation) ||
		s.PortMode && (s.Binding != "manual" || id.Serial != "") ||
		s.Binding == "manual" && !s.PortMode && (s.Serial == "" || s.Serial != id.Serial) {
		return nil, ErrIdentity
	}
	ctx, cancel := context.WithTimeout(parent, s.timeout)
	defer cancel()
	w, err := s.start(ctx)
	if err != nil {
		return nil, err
	}
	actual, err := w.describe(ctx)
	if err == nil && actual != id {
		err = ErrIdentity
	}
	if err == nil {
		var res object
		res, err = w.exchange(ctx, "link.open", object{"identity": id, "session_id": sessionID})
		if err == nil {
			actual, err = s.identity(res["identity"])
			if len(res) != 1 || actual != id {
				err = ErrIdentity
			}
		}
	}
	if err != nil {
		if cleanup := w.shutdown(); cleanup != nil {
			return nil, cleanup
		}
		return nil, err
	}
	w.id, w.identity = sessionID, id
	return w, nil
}

// Serialize identity checks and actions. Expiry while waiting for a turn
// does not interrupt another request already in progress.
func (w *Session) run(parent context.Context, exchange func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(parent, w.spec.timeout)
	defer cancel()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-w.waited:
		return ErrDriver
	case w.gate <- struct{}{}:
		defer func() { <-w.gate }()
	}
	if w.closing.Load() {
		return ErrDriver
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	err := exchange(ctx)
	if err != nil {
		if cleanup := w.shutdown(); cleanup != nil {
			return cleanup
		}
	}
	return err
}

// Verify rechecks the current attachment over the already open handle.
func (w *Session) Verify(parent context.Context) error {
	return w.run(parent, func(ctx context.Context) error {
		actual, err := w.describe(ctx)
		if err == nil && actual != w.identity {
			return ErrIdentity
		}
		return err
	})
}

// Call never retries a dispatched action. The collector journals requests
// and checks permissions and the resource reservation before entering Call.
func (w *Session) Call(parent context.Context, requestID, action string, params map[string]any) (map[string]any, error) {
	if !requestKey.MatchString(requestID) || w.spec.Validate(action, params) != nil {
		return nil, ErrParams
	}
	if params == nil {
		params = object{}
	}
	var out object
	err := w.run(parent, func(ctx context.Context) error {
		reply, err := w.exchange(ctx, "link.call", object{"session_id": w.id, "identity": w.identity,
			"request_id": requestID, "action": action, "params": params})
		if err != nil {
			return err
		}
		if actual, err := w.spec.identity(reply["identity"]); err != nil || actual != w.identity {
			return ErrIdentity
		}
		result, ok := reply["output"].(object)
		if !ok || len(reply) != 2 || !safeOutput(result) {
			return ErrDriver
		}
		out = result
		return nil
	})
	return out, err
}

// Driver diagnostics and raw protocol dumps are never forwarded. Return a
// small flat set of public typed values, suitable for task receipts.
func safeOutput(out object) bool {
	if len(out) > 32 {
		return false
	}
	for k, v := range out {
		if !name.MatchString(k) || !public(k, 48) || privateField.MatchString(k) {
			return false
		}
		switch x := v.(type) {
		case bool:
		case json.Number:
			f, err := x.Float64()
			if err != nil || f < -maxInteger || f > maxInteger || len(x) > 32 {
				return false
			}
		case string:
			if !public(x, 128) {
				return false
			}
		default:
			return false
		}
	}
	return true
}
