//go:build decklab_registry_slice

// Package stationdemo models the board end of DeckLab's serial and SSH
// protocols. Commands and paths are data, never host programs or host files.
package stationdemo

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationshell"
	"decklab/mcp-gateway/internal/stationuart"
)

const kernel = "[    0.000000] Linux version 6.18.0-demo\n[    1.234000] mmc0: initialized\n"

type Board struct {
	Name, Serial, Address string
	mu                    sync.Mutex
	files                 map[string][]byte
	staged                map[string]*upload
}

func Boards() []*Board {
	var boards []*Board
	for i, name := range []string{"demo-k1", "demo-k3", "demo-offline"} {
		boards = append(boards, &Board{Name: name, Serial: fmt.Sprintf("DEMO-%03d", i+1), Address: fmt.Sprintf("192.0.2.%d", 10+i), files: map[string][]byte{"/root/log.txt": []byte(strings.Repeat(kernel, 512))}, staged: map[string]*upload{}})
	}
	return boards
}

func (b *Board) Prompt() string { return "root@" + b.Name + ":~# " }

// split recognizes quoting used by stationshell. There are no expansions,
// redirects, substitutions, pipes or shell operators.
func split(line string) ([]string, bool) {
	var words []string
	var buf strings.Builder
	quote := byte(0)
	active := false
	for i := 0; i < len(line); i++ {
		c := line[i]
		if quote != 0 && c == quote {
			quote = 0
			continue
		}
		if quote == 0 && (c == ' ' || c == '\t' || c == '\r' || c == '\n') {
			if active {
				words = append(words, buf.String())
				buf.Reset()
				active = false
			}
			continue
		}
		active = true
		if quote == 0 && (c == '\'' || c == '"') {
			quote = c
			continue
		}
		if quote != '\'' && c == '\\' {
			i++
			if i == len(line) {
				return nil, false
			}
			c = line[i]
		}
		buf.WriteByte(c)
	}
	if active {
		words = append(words, buf.String())
	}
	return words, quote == 0
}

var dimensions = regexp.MustCompile("^stty echoctl(?: -ixon -ixoff)? rows ([0-9]+) cols ([0-9]+)")

func (b *Board) command(line string) (string, int) {
	if line == stationshell.ReadOSID {
		return "demo\n", 0
	}
	if strings.HasPrefix(line, "if command -v infocmp ") {
		return "", 0
	}
	if m := dimensions.FindStringSubmatch(line); m != nil {
		return "\x1b[8;" + m[1] + ";" + m[2] + "t", 0
	}
	words, ok := split(line)
	if !ok {
		return "demo: incomplete quoting\n", 2
	}
	if len(words) == 0 {
		return "", 0
	}
	switch words[0] {
	case "uname":
		if len(words) == 2 && words[1] == "-a" {
			return "Linux " + b.Name + " 6.18.0-demo #1 SMP riscv64 GNU/Linux\n", 0
		}
	case "pwd":
		return "/root\n", 0
	case "echo":
		return strings.Join(words[1:], " ") + "\n", 0
	case "ls":
		b.mu.Lock()
		defer b.mu.Unlock()
		names := make([]string, 0, len(b.files))
		for path := range b.files {
			names = append(names, path)
		}
		slices.Sort(names)
		return strings.Join(names, "\n") + "\n", 0
	case "cat":
		b.mu.Lock()
		defer b.mu.Unlock()
		if len(words) == 2 {
			if data, ok := b.files[words[1]]; ok {
				return strings.ToValidUTF8(string(data), "�"), 0
			}
		}
		return "cat: file not found\n", 1
	case "dmesg":
		return kernel, 0
	case "reboot":
		return "\nU-Boot 2026.01 (DeckLab demo)\nLinux version 6.18.0-demo\nBoot completed\n", 0
	case "true":
		return "", 0
	case "false":
		return "", 1
	}
	return "DeckLab simulated shell. Commands: uname -a, pwd, echo, ls, cat, dmesg, reboot, true, false. Files live only in demo memory.\n", 127
}

type Terminal struct {
	board   *Board
	input   []rune
	cr      bool
	mu      sync.Mutex
	output  chan []byte
	pending []byte
	done    chan struct{}
	close   sync.Once
}

func (b *Board) Terminal(ssh bool) *Terminal {
	t := &Terminal{board: b, output: make(chan []byte, 32), done: make(chan struct{})}
	if ssh {
		t.output <- []byte("DeckLab simulated SSH session\r\n" + b.Prompt())
	}
	return t
}
func (t *Terminal) Close() error                               { t.close.Do(func() { close(t.done) }); return nil }
func (t *Terminal) Resize(int, int) error                      { return nil }
func (t *Terminal) Configure(stationuart.CaptureRequest) error { return nil }
func (t *Terminal) Receive() ([]byte, error) {
	select {
	case <-t.done:
		return nil, io.EOF
	case p := <-t.output:
		return p, nil
	}
}
func (t *Terminal) Read(p []byte) (int, error) {
	if len(t.pending) == 0 {
		select {
		case <-t.done:
			return 0, io.EOF
		case t.pending = <-t.output:
		case <-time.After(100 * time.Millisecond):
			return 0, nil
		}
	}
	n := copy(p, t.pending)
	t.pending = t.pending[n:]
	return n, nil
}
func (t *Terminal) Send(p []byte) error         { _, e := t.Write(p); return e }
func (t *Terminal) Write(p []byte) (int, error) { return t.write(context.Background(), p) }
func (t *Terminal) WriteGuarded(ctx context.Context, p []byte, guard func(context.Context, int) error) (int, error) {
	if guard == nil {
		return 0, stationuart.ErrWriteGuardsRequired
	}
	if e := guard(ctx, 0); e != nil {
		return 0, e
	}
	return t.write(ctx, p)
}

func (t *Terminal) write(ctx context.Context, p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	var buf strings.Builder
	prompt := t.board.Prompt()
	if reply, ok := t.board.frame(string(p)); ok {
		buf.WriteString(strings.ReplaceAll(reply, "\n", "\r\n") + prompt)
	} else {
		for _, ch := range string(p) {
			skip := ch == '\n' && t.cr
			t.cr = ch == '\r'
			if skip {
				continue
			}
			switch ch {
			case 8, 127:
				if len(t.input) > 0 {
					t.input = t.input[:len(t.input)-1]
					buf.WriteString("\b \b")
				}
			case 3:
				t.input = nil
				buf.WriteString("^C\r\n" + prompt)
			case '\n', '\r':
				line := string(t.input)
				t.input = nil
				out, _ := t.board.command(line)
				buf.WriteString("\r\n" + strings.ReplaceAll(out, "\n", "\r\n") + prompt)
			default:
				if ch >= ' ' && len(t.input) < 65536 {
					t.input = append(t.input, ch)
					buf.WriteRune(ch)
				}
			}
			if buf.Len() > 4<<20 {
				return 0, errors.New("demo output too large")
			}
		}
	}
	if buf.Len() == 0 {
		return len(p), nil
	}
	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	case <-t.done:
		return 0, io.EOF
	case t.output <- []byte(buf.String()):
		return len(p), nil
	case <-time.After(2 * time.Second):
		return 0, io.ErrShortWrite
	}
}

func (b *Board) execute(script string) string {
	switch script {
	case stationshell.Probe:
		return "OS_ID=demo\nHOST=" + b.Name + "\nSERIAL=" + b.Serial + "\nMODEL=Simulated development board\nIP=eth0 " + b.Address + "/24\nSSHD=active\n"
	case stationadb.HostKeyProbe:
		return "serial=" + b.Serial + "\nboot_id=00000000-0000-4000-8000-000000000001\n"
	}
	if strings.HasPrefix(script, "sh -c ") {
		w, valid := split(script)
		if valid && len(w) == 9 && w[6] == "__DECKLAB_SERIAL_RC_" {
			out, status := b.command(w[2])
			return fmt.Sprintf("%s\n__DECKLAB_SERIAL_RC_%s:%d\n", out, w[7], status)
		}
	}
	return b.transfer(script)
}
