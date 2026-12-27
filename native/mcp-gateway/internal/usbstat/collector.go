//go:build darwin || linux

package usbstat

import (
	"encoding/binary"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"syscall"
	"time"

	"decklab/mcp-gateway/internal/stationusb"
	"golang.org/x/sys/unix"
)

// Only the collector's active one-second topology sample owns counters.
// Keep sockets for running executors so that sampling can start mid-flash.
var meters = struct {
	sync.Mutex
	peers  map[*peer]bool
	active *Window
}{peers: make(map[*peer]bool)}

type Window struct {
	id      uint64
	tree    *stationusb.MacTree
	samples map[*peer]*sample
}

// A sequence gap in one worker must not hide a concurrent, unrelated flash.
type sample struct {
	sequence   uint32
	incomplete bool
	bytes      map[string]stationusb.MacByteCounts
}

type peer struct {
	fd, child int
}

func (p *peer) selectWindow(id uint64) {
	var data [8]byte
	// A worker can spend many windows hashing an image with no USB
	// traffic. Replace any unread command instead of queuing stale windows.
	_, _, _ = unix.Recvfrom(p.child, data[:], unix.MSG_DONTWAIT)
	binary.LittleEndian.PutUint64(data[:], id)
	_ = unix.Send(p.fd, data[:], unix.MSG_DONTWAIT)
}

// Attach appends a private socket after any existing task lock. Only the
// executor receives the descriptor number, never a path supplied by a client.
func Attach(cmd *exec.Cmd) func() {
	syscall.ForkLock.RLock()
	fd, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_DGRAM, 0)
	if err == nil {
		unix.CloseOnExec(fd[0])
		unix.CloseOnExec(fd[1])
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		return func() {}
	}
	if unix.SetNonblock(fd[0], true) != nil {
		unix.Close(fd[0])
		unix.Close(fd[1])
		return func() {}
	}
	parent := os.NewFile(uintptr(fd[0]), "USB counters")
	child := os.NewFile(uintptr(fd[1]), "USB sample")
	cmd.Env = append(cmd.Env, descriptor+"="+strconv.Itoa(3+len(cmd.ExtraFiles)))
	cmd.ExtraFiles = append(cmd.ExtraFiles, child)
	p := &peer{fd: fd[0], child: fd[1]}
	meters.Lock()
	meters.peers[p] = true
	if w := meters.active; w != nil {
		p.selectWindow(w.id)
	}
	meters.Unlock()
	go p.listen(parent)
	return func() {
		meters.Lock()
		delete(meters.peers, p)
		meters.Unlock()
		parent.Close()
		child.Close()
	}
}

func (p *peer) listen(f *os.File) {
	var data [48]byte
	for {
		n, err := f.Read(data[:])
		if err != nil {
			return
		}
		var r report
		if size, err := binary.Decode(data[:n], binary.LittleEndian, &r); err != nil || size != n {
			continue
		}
		meters.Lock()
		if w := meters.active; w != nil && w.id == r.Window && meters.peers[p] {
			s := w.samples[p]
			if s == nil {
				s = &sample{bytes: make(map[string]stationusb.MacByteCounts)}
				w.samples[p] = s
			}
			s.sequence++
			if s.sequence != r.Sequence {
				s.incomplete = true
			}
			s.add(w.tree, r)
		}
		meters.Unlock()
	}
}

func (s *sample) add(tree *stationusb.MacTree, r report) {
	if r.Session == 0 || r.Path[1] == 0 || r.Read > 1 || r.Bytes == 0 {
		return
	}
	path := strconv.Itoa(int(r.Path[0])+1) + "-" + strconv.Itoa(int(r.Path[1]))
	for _, p := range r.Path[2:] {
		if p == 0 {
			break
		}
		path += "." + strconv.Itoa(int(p))
	}
	g := tree.Instances[path]
	if !g.Known() || tree.Sessions[path] != r.Session || g.Address != uint64(r.Address) || g.Vendor != uint64(r.Vendor) || g.Product != uint64(r.Product) {
		return
	}
	c := s.bytes[path]
	if r.Read == 1 {
		c.Read += uint64(r.Bytes)
	} else {
		c.Written += uint64(r.Bytes)
	}
	s.bytes[path] = c
}

// Start follows successful acquisition of the station's USB sampling slot.
func Start(tree *stationusb.MacTree) *Window {
	meters.Lock()
	defer meters.Unlock()
	if meters.active != nil {
		return nil
	}
	// An expiry also stops senders if the collector disappears mid-sample.
	w := &Window{
		id:      uint64(time.Now().Add(5 * time.Second).UnixNano()),
		tree:    tree,
		samples: make(map[*peer]*sample),
	}
	meters.active = w
	for p := range meters.peers {
		p.selectWindow(w.id)
	}
	return w
}

func (w *Window) Close() {
	meters.Lock()
	defer meters.Unlock()
	if w != nil && meters.active == w {
		meters.active = nil
		for p := range meters.peers {
			p.selectWindow(0)
		}
	}
}

// Bytes is read only after Close. A reconnect may reuse the port and address.
func (w *Window) Bytes(path string, last *stationusb.MacTree) (stationusb.MacByteCounts, bool) {
	var total stationusb.MacByteCounts
	if w == nil || w.tree.Sessions[path] != last.Sessions[path] || w.tree.Instances[path] != last.Instances[path] {
		return total, false
	}
	for _, s := range w.samples {
		if c, ok := s.bytes[path]; ok {
			if s.incomplete {
				return stationusb.MacByteCounts{}, false
			}
			total.Read += c.Read
			total.Written += c.Written
		}
	}
	return total, total.Read != 0 || total.Written != 0
}
