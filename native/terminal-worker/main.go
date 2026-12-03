// Prototype for the existing DeckLab terminal worker's stdin/stdout protocol.
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
)

type geometry struct {
	Cols int `json:"cols"`
	Rows int `json:"rows"`
}

func (g geometry) valid() bool {
	return g.Cols >= 20 && g.Cols <= 500 && g.Rows >= 2 && g.Rows <= 200
}

type request struct {
	ID            int64    `json:"id"`
	SID           string   `json:"sid"`
	Action        string   `json:"action"`
	Kind          string   `json:"kind"`
	Data          []byte   `json:"data"`
	Off           int64    `json:"off"`
	Live          bool     `json:"live"`
	ReuseInput    bool     `json:"reuse_input"`
	Presentation  bool     `json:"presentation"`
	Output        string   `json:"output"`
	Discard       bool     `json:"discard"`
	RestorePrompt *bool    `json:"restore_prompt"`
	Snapshot      snapshot `json:"snapshot"`
	geometry
}

type snapshot struct {
	Geometry geometry `json:"geometry"`
	Off      int64    `json:"off"`
	Data     []byte   `json:"data"`
	Pending  []byte   `json:"pending"`
	Adapter  adapter  `json:"adapter_state"`
}

type response struct {
	ID     int64          `json:"id"`
	Result map[string]any `json:"result,omitempty"`
	Error  string         `json:"error,omitempty"`
}

// Each lane processes one screen in order while unrelated screens can parse
// concurrently. The input reader and output encoder are independent.
type lane struct {
	requests chan request
	ending   bool
}

type worker struct {
	mu      sync.Mutex
	lanes   map[string]*lane
	active  sync.WaitGroup
	replies chan response
}

func (w *worker) send(r request) {
	if r.Action == "create" && !r.geometry.valid() {
		w.replies <- response{ID: r.ID, Error: "invalid terminal geometry"}
		return
	}
	w.mu.Lock()
	current := w.lanes[r.SID]
	if current == nil && r.Action == "create" && r.SID != "" {
		current = &lane{requests: make(chan request, 64)}
		w.lanes[r.SID] = current
		w.active.Add(1)
		go w.run(current, r.SID)
	}
	switch {
	case current == nil || current.ending:
		w.mu.Unlock()
		w.replies <- response{ID: r.ID, Error: "terminal does not exist"}
	default:
		select {
		case current.requests <- r:
			current.ending = r.Action == "dispose"
			w.mu.Unlock()
		default:
			w.mu.Unlock()
			w.replies <- response{ID: r.ID, Error: "terminal request queue is full"}
		}
	}
}

func (w *worker) run(current *lane, sid string) {
	defer w.active.Done()
	var terminal *session
	defer func() {
		if terminal != nil {
			terminal.term.Dispose()
		}
	}()
	for r := range current.requests {
		answer := response{ID: r.ID}
		var err error
		switch {
		case r.Action == "create" && terminal == nil:
			terminal, err = newSession(r)
			if err == nil {
				answer.Result = terminal.info()
			}
		case r.Action == "create":
			err = errors.New("terminal already exists")
		case terminal == nil:
			err = errors.New("terminal does not exist")
		default:
			answer.Result, err = terminal.handle(r)
		}
		if r.Action == "dispose" || terminal == nil {
			w.mu.Lock()
			delete(w.lanes, sid)
			if answer.Result != nil {
				answer.Result["worker_idle"] = len(w.lanes) == 0
			}
			w.mu.Unlock()
		}
		if err != nil {
			answer.Error = err.Error()
		}
		w.replies <- answer
		if r.Action == "dispose" || terminal == nil {
			return
		}
	}
}

func serve(input io.Reader, output io.Writer) error {
	w := worker{lanes: make(map[string]*lane), replies: make(chan response, 64)}
	written := make(chan error, 1)
	go func() {
		encoder := json.NewEncoder(output)
		var broken error
		for reply := range w.replies {
			if broken == nil {
				broken = encoder.Encode(reply)
			}
		}
		written <- broken
	}()
	scanner := bufio.NewScanner(input)
	scanner.Buffer(make([]byte, 8192), 48*1024*1024)
	for scanner.Scan() {
		var r request
		if err := json.Unmarshal(scanner.Bytes(), &r); err != nil {
			w.replies <- response{ID: r.ID, Error: "invalid terminal request"}
			continue
		}
		w.send(r)
	}
	w.mu.Lock()
	for _, current := range w.lanes {
		close(current.requests)
	}
	w.mu.Unlock()
	w.active.Wait()
	close(w.replies)
	return errors.Join(scanner.Err(), <-written)
}

func main() {
	if err := serve(os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
