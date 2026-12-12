// Package stationterm drives the installed terminal parser. The subprocess
// has no access to the collector's UART handles or its registry connection.
package stationterm

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"path/filepath"
	"sync"
	"time"
)

type Object = map[string]any

var unavailable = errors.New("terminal worker unavailable")

type Engine struct {
	Path    string
	mu      sync.Mutex
	process *process
	stopped bool
	next    uint64
	idle    *time.Timer
}
type process struct {
	cmd      *exec.Cmd
	input    io.WriteCloser
	outgoing chan []byte
	done     chan struct{}
	stopped  chan struct{}
	pending  map[uint64]chan answer
}
type answer struct {
	ID     uint64 `json:"id"`
	Result Object `json:"result"`
	Error  string `json:"error"`
}

func (e *Engine) start() (*process, error) {
	if e.stopped || !filepath.IsAbs(e.Path) {
		return nil, unavailable
	}
	cmd := exec.Command(e.Path)
	hide(cmd)
	p := &process{cmd: cmd, pending: make(map[uint64]chan answer), outgoing: make(chan []byte, 128), done: make(chan struct{}), stopped: make(chan struct{})}
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	p.input = in
	out, err := cmd.StdoutPipe()
	if err != nil {
		in.Close()
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		in.Close()
		out.Close()
		return nil, err
	}
	e.process = p
	go e.writer(p)
	go e.reader(p, out)
	return p, nil
}
func (e *Engine) writer(p *process) {
	defer p.input.Close()
	for {
		select {
		case <-p.done:
			return
		case b := <-p.outgoing:
			if n, err := p.input.Write(b); err != nil || n != len(b) {
				e.stop(p)
				return
			}
		}
	}
}
func (e *Engine) reader(p *process, out io.Reader) {
	defer close(p.stopped)
	defer p.cmd.Wait()
	defer e.stop(p)
	scanner := bufio.NewScanner(out)
	scanner.Buffer(make([]byte, 65536), 64<<20)
	for scanner.Scan() {
		var response answer
		decoder := json.NewDecoder(bytes.NewReader(scanner.Bytes()))
		decoder.UseNumber()
		if decoder.Decode(&response) != nil || response.ID == 0 || decoder.Decode(new(any)) != io.EOF {
			return
		}
		e.mu.Lock()
		ch := p.pending[response.ID]
		delete(p.pending, response.ID)
		e.mu.Unlock()
		if ch == nil {
			return
		}
		ch <- response
	}
}
func (e *Engine) stop(p *process) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.process == p && p != nil {
		e.retire(p)
	}
}
func (e *Engine) retire(p *process) {
	e.process = nil
	close(p.done)
	_ = p.cmd.Process.Kill()
}
func (e *Engine) Close() {
	e.mu.Lock()
	e.stopped = true
	if e.idle != nil {
		e.idle.Stop()
	}
	p := e.process
	if p != nil {
		e.retire(p)
	}
	e.mu.Unlock()
	if p != nil {
		<-p.stopped
	}
}

func (e *Engine) call(sid, action string, fields Object) (Object, error) {
	e.mu.Lock()
	if e.idle != nil {
		e.idle.Stop()
		e.idle = nil
	}
	p := e.process
	if p == nil {
		if action != "create" {
			e.mu.Unlock()
			return nil, unavailable
		}
		var err error
		p, err = e.start()
		if err != nil {
			e.mu.Unlock()
			return nil, unavailable
		}
	}
	e.next++
	id := e.next
	response := make(chan answer, 1)
	p.pending[id] = response
	e.mu.Unlock()
	if fields == nil {
		fields = Object{}
	}
	fields["id"], fields["action"], fields["sid"] = id, action, sid
	data, err := json.Marshal(fields)
	if err != nil {
		e.mu.Lock()
		delete(p.pending, id)
		e.mu.Unlock()
		return nil, err
	}
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	select {
	case p.outgoing <- append(data, '\n'):
	case <-p.done:
		return nil, unavailable
	case <-timer.C:
		e.stop(p)
		return nil, unavailable
	}
	select {
	case r := <-response:
		if r.Error != "" || r.Result == nil {
			return nil, errors.New("terminal worker rejected operation")
		}
		if action == "dispose" && r.Result["worker_idle"] == true {
			e.mu.Lock()
			if p == e.process && id == e.next {
				e.idle = time.AfterFunc(10*time.Second, func() {
					e.mu.Lock()
					defer e.mu.Unlock()
					if p == e.process && id == e.next {
						e.retire(p)
					}
				})
			}
			e.mu.Unlock()
		}
		return r.Result, nil
	case <-p.done:
		return nil, unavailable
	case <-timer.C:
		e.stop(p)
		return nil, unavailable
	}
}
