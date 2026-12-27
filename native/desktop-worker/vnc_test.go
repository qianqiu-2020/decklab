package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"io"
	"net"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// A local synthetic RFB server. Read, record and acknowledge only inputs
// expected by these fixtures. It has no connection to a workstation.
func fakeVNC(peer net.Conn, got chan<- []byte) error {
	defer peer.Close()
	_ = peer.SetDeadline(time.Now().Add(8 * time.Second))
	r := bufio.NewReader(peer)
	if err := write(peer, []byte("RFB 003.008\n")); err != nil {
		return err
	}
	b, err := read(r, 12)
	if err != nil || string(b) != "RFB 003.008\n" {
		return errProtocol
	}
	if err := write(peer, []byte{1, 1}); err != nil {
		return err
	}
	if b, err = read(r, 1); err != nil || b[0] != 1 {
		return errProtocol
	}
	if err := write(peer, make([]byte, 4)); err != nil {
		return err
	}
	if b, err = read(r, 1); err != nil || b[0] != 1 {
		return errProtocol
	}
	head := make([]byte, 24)
	head[1], head[3] = 4, 3
	if err := write(peer, head); err != nil {
		return err
	}
	b, err = read(r, 40)
	if err != nil || b[0] != 0 || b[4] != 32 || b[14] != 0 || b[16] != 16 || b[20] != 2 || b[23] != 4 {
		return errProtocol
	}
	for {
		kind, err := r.ReadByte()
		if err != nil {
			return err
		}
		switch kind {
		case 3:
			request, err := read(r, 9)
			if err != nil {
				return err
			}
			if request[0] == 1 {
				continue
			}
			p := []byte{0, 0, 0, 1, 0, 0, 0, 0, 0, 4, 0, 3, 0, 0, 0, 0}
			p = append(p, bytes.Repeat([]byte{48, 144, 224, 0}, 12)...)
			if err = write(peer, append([]byte{3, 0, 0, 0, 0, 0, 0, 2, 'A', 0xe9}, p...)); err != nil {
				return err
			}
		case 4, 5, 6:
			n := map[byte]int{4: 7, 5: 5, 6: 7}[kind]
			b, err = read(r, n)
			if err != nil {
				return err
			}
			if kind == 6 {
				body, err := read(r, int(order.Uint32(b[3:])))
				if err != nil {
					return err
				}
				b = append(b, body...)
			}
			got <- append([]byte{kind}, b...)
		default:
			return fmt.Errorf("unexpected message type %d", kind)
		}
	}
}

func TestVNCWorkerProtocolAndInputs(t *testing.T) {
	in, commands := io.Pipe()
	answers, out := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- run(in, out); out.Close() }()
	checkVNCWorker(t, commands, answers)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func packagedWorker(t *testing.T, ctx context.Context) (*exec.Cmd, io.WriteCloser, io.ReadCloser) {
	t.Helper()
	path := os.Getenv("DECKLAB_TEST_DESKTOP_WORKER")
	if path == "" {
		t.Skip("set DECKLAB_TEST_DESKTOP_WORKER to a locally built desktop-worker")
	}
	cmd := exec.CommandContext(ctx, path, "--desktop-worker")
	commands, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	answers, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	return cmd, commands, answers
}

// Run the same RFB exchange through a packaged executable. This also checks
// stdin/stdout framing, process shutdown and loading the native dependencies.
func TestVNCPackagedWorker(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd, commands, answers := packagedWorker(t, ctx)
	defer func() {
		if err := cmd.Wait(); err != nil {
			t.Errorf("desktop worker exit: %v", err)
		}
	}()
	checkVNCWorker(t, commands, answers)
}

// A lost collector closes both pipes, even with a pending command.
func TestVNCLostCollector(t *testing.T) {
	for _, phase := range []string{"handshake", "key-down"} {
		t.Run(phase, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
			defer cancel()
			listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			deadline, _ := ctx.Deadline()
			_ = listener.SetDeadline(deadline)
			cmd, commands, answers := packagedWorker(t, ctx)
			enc, dec := json.NewEncoder(commands), json.NewDecoder(answers)
			if err := enc.Encode(object{"id": 1, "config": object{"provider": "vnc", "secret_url": "vnc+plain://" + listener.Addr().String()}}); err != nil {
				t.Fatal(err)
			}
			peer, err := listener.Accept()
			if err != nil {
				t.Fatal(err)
			}
			defer peer.Close()
			observed := make(chan []byte, 4)
			if phase == "key-down" {
				go func() { _ = fakeVNC(peer, observed); close(observed) }()
				await := func(id float64) {
					t.Helper()
					for {
						var msg object
						if err := dec.Decode(&msg); err != nil {
							t.Fatal(err)
						}
						if msg["type"] == "event" {
							continue
						}
						if msg["ok"] != true || msg["id"] != id {
							t.Fatal("missing worker reply")
						}
						return
					}
				}
				await(1)
				if err := enc.Encode(object{"id": 2, "action": "start_live"}); err != nil {
					t.Fatal(err)
				}
				await(2)
				if err := enc.Encode(object{"id": 3, "action": "live_input", "input": object{"type": "key", "keysym": 65, "down": true}}); err != nil {
					t.Fatal(err)
				}
				await(3)
			}
			answers.Close()
			commands.Close()
			err = cmd.Wait()
			if ctx.Err() != nil {
				t.Fatal("worker remained connected without collector")
			}
			if phase == "key-down" {
				if err != nil {
					t.Fatal(err)
				}
				for _, down := range []byte{1, 0} {
					if !bytes.Equal(<-observed, []byte{4, down, 0, 0, 0, 0, 0, 65}) {
						t.Fatal("missing key press or release")
					}
				}
			}
		})
	}
}

func checkVNCWorker(t *testing.T, commands io.WriteCloser, answers io.ReadCloser) {
	t.Helper()
	defer commands.Close()
	defer answers.Close()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	observed := make(chan []byte, 64)
	finished := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err == nil {
			err = fakeVNC(conn, observed)
		}
		finished <- err
	}()
	decode := json.NewDecoder(answers)
	id := 0
	var frames []object
	call := func(q object) object {
		t.Helper()
		id++
		q["id"] = id
		if err := json.NewEncoder(commands).Encode(q); err != nil {
			t.Fatal(err)
		}
		for {
			var r object
			if err := decode.Decode(&r); err != nil {
				t.Fatal(err)
			}
			if r["type"] == "event" {
				frames = append(frames, r["event"].(object))
				continue
			}
			if r["id"] != float64(id) || r["ok"] != true {
				t.Fatal("bad reply", r["id"], r["error"])
			}
			return r
		}
	}
	init := call(object{"config": object{"provider": "vnc", "secret_url": "vnc+plain://" + listener.Addr().String()}})
	if init["capabilities"].(object)["clipboard"].(object)["discrete_write"] != true {
		t.Fatal("clipboard capability lost")
	}
	pixel(t, call(object{"action": "screenshot"}), 4, 3, color.RGBA{48, 144, 224, 255})
	if got := call(object{"action": "clipboard_read"}); got["text"] != "Aé" || got["encoding"] != "latin-1" {
		t.Fatal("clipboard")
	}
	call(object{"action": "clipboard_write", "text": "Aé"})
	call(object{"action": "click", "x": 1, "y": 2, "button": "right"})
	call(object{"action": "key", "keys": []string{"Control_L", "v"}})
	call(object{"action": "secret", "text": "李"})
	if call(object{"action": "start_live"})["sequence_floor"] != float64(0) {
		t.Fatal("watermark")
	}
	for _, event := range []object{{"type": "pointer", "x": 3, "y": 2, "buttons": 1}, {"type": "wheel", "x": 3, "y": 2, "steps": -1}, {"type": "key", "keysym": 65, "down": true}} {
		call(object{"action": "live_input", "input": event})
	}
	call(object{"action": "resync_live"})
	for until := time.Now().Add(time.Second); len(frames) == 0 && time.Now().Before(until); {
		time.Sleep(time.Millisecond)
		call(object{"action": "clipboard_read"})
	}
	if len(frames) == 0 || frames[0]["reset"] != true {
		t.Fatal("missing live reset")
	}
	pixel(t, frames[0], 4, 3, color.RGBA{48, 144, 224, 255})
	if call(object{"action": "stop_live"})["release_confirmed"] != true {
		t.Fatal("lost release")
	}
	commands.Close()
	io.Copy(io.Discard, answers)
	if err := <-finished; err != nil && !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
	wanted := [][]byte{
		{6, 0, 0, 0, 0, 0, 0, 2, 'A', 0xe9}, {5, 0, 0, 1, 0, 2}, {5, 4, 0, 1, 0, 2}, {5, 0, 0, 1, 0, 2},
		{4, 1, 0, 0, 0, 0, 0xff, 0xe3}, {4, 1, 0, 0, 0, 0, 0, 'v'}, {4, 0, 0, 0, 0, 0, 0, 'v'}, {4, 0, 0, 0, 0, 0, 0xff, 0xe3},
		{4, 1, 0, 0, 1, 0, 0x67, 0x4e}, {4, 0, 0, 0, 1, 0, 0x67, 0x4e},
		{5, 1, 0, 3, 0, 2}, {5, 9, 0, 3, 0, 2}, {5, 1, 0, 3, 0, 2}, {4, 1, 0, 0, 0, 0, 0, 65},
		{4, 0, 0, 0, 0, 0, 0, 65}, {5, 0, 0, 3, 0, 2},
	}
	if len(observed) != len(wanted) {
		t.Fatalf("received %d inputs, want %d", len(observed), len(wanted))
	}
	for j, w := range wanted {
		if !slices.Equal(<-observed, w) {
			t.Fatalf("unexpected input %d", j)
		}
	}
}

func TestInvalidArgumentsFailBeforeInput(t *testing.T) {
	f := newFrames()
	paint(t, f, 2, 2, image.Rect(0, 0, 2, 2), 1, color.RGBA{})
	s := session{frames: f, transport: &vnc{}, live: true}
	for _, request := range []string{
		`{"action":"key","keys":["a","unknown-key"]}`,
		`{"action":"drag","x":0,"y":1,"button":"left","end_x":1,"end_y":2}`,
		`{"action":"live_input","input":{"type":"pointer","buttons":1,"x":0}}`,
		`{"action":"live_input","input":{"type":"wheel","steps":21,"x":0,"y":0}}`,
		`{"action":"live_input","input":{"type":"key","keysym":123}}`,
		`{"action":"clipboard_write","text":"中文"}`,
		`{"action":"secret","text":"\u0000"}`,
		`{"action":"text","text":` + strconv.Quote(strings.Repeat("A", 1025)) + "}",
	} {
		var c command
		if err := json.Unmarshal([]byte(request), &c); err != nil {
			t.Fatal(err)
		}
		if _, err := s.call(c); err == nil {
			t.Fatal("accepted invalid arguments")
		}
	}
}

type shortPeer struct {
	bytes.Buffer
	calls int
}

func (s *shortPeer) Close() error                { return nil }
func (s *shortPeer) Write(b []byte) (int, error) { s.calls++; return len(b) - 1, nil }

func TestFailedWritesAreNeverReplayedByCleanup(t *testing.T) {
	peer := new(shortPeer)
	v := vnc{conn: peer, held: make(map[uint32]bool)}
	if err := v.sendKey(key{value: 65}, true); err != io.ErrShortWrite {
		t.Fatal(err)
	}
	if v.release() == nil || peer.calls != 1 {
		t.Fatal("retried after an uncertain write")
	}
}

func TestPrivateConfigAndFaults(t *testing.T) {
	for _, line := range []string{
		`{"id":3,"config":{"provider":"vnc","secret_url":"bad://private-marker"}}`,
		`{"id":0,"config":{"provider":"vnc","secret_url":"bad://private-marker"}}`,
		`{"id":1,"action":"screenshot"}`,
		strings.Repeat("x", maxRequest+1),
	} {
		var out bytes.Buffer
		if err := run(strings.NewReader(line+"\n"), &out); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.String(), "private-marker") || !strings.Contains(out.String(), `"ok":false`) {
			t.Fatal("unsafe error response")
		}
	}
}

// A reply to the last framebuffer request can still be queued when the
// collector disconnects. Closing both halves at once resets such a socket
// on Linux. Hold back the reader until the peer sees the end of our input.
func TestVNCCloseWithPendingFrame(t *testing.T) {
	ln, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	deadline := time.Now().Add(4 * time.Second)
	_ = ln.SetDeadline(deadline)
	conn, err := net.DialTCP("tcp4", nil, ln.Addr().(*net.TCPAddr))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	peer, err := ln.AcceptTCP()
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	_ = peer.SetDeadline(deadline)
	_ = conn.SetReadDeadline(deadline)
	if err = write(peer, []byte{7, 8}); err != nil {
		t.Fatal(err)
	}
	if _, err = read(conn, 1); err != nil {
		t.Fatal(err)
	}
	v := &vnc{conn: conn, done: make(chan struct{}), held: map[uint32]bool{65: true}}
	closed := make(chan struct{})
	go func() {
		v.close()
		close(closed)
	}()
	got, inputErr := io.ReadAll(peer)
	last, frameErr := read(conn, 1)
	close(v.done)
	<-closed
	if inputErr != nil || !bytes.Equal(got, []byte{4, 0, 0, 0, 0, 0, 0, 65}) {
		t.Fatalf("release and EOF: %x, %v", got, inputErr)
	}
	if frameErr != nil || !bytes.Equal(last, []byte{8}) {
		t.Fatalf("response lost during release: %x, %v", last, frameErr)
	}
}
